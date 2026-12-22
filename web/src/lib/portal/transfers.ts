// 传输队列：上传与下载任务、并发控制、进度、断线后自动续传。队列属于 PortalClient，
// 离开 Files 视图也继续进行。React 通过 useSyncExternalStore 订阅 snapshot。
import type { TransferFinished } from "@portal/proto/fs";
import { ErrorCode } from "@portal/proto/common";
import { sha256 } from "@noble/hashes/sha2.js";
import type { PortalClient } from "./client";
import { RequestError } from "./client";
import { FsClient, FsError, fsClient, parentPath } from "./files";
import type { SaveTarget } from "./save";

export type TransferStatus =
  | "queued"
  | "running"
  // 中断后等待重试（续传）。
  | "waiting"
  | "done"
  | "failed"
  | "cancelled";

export interface Transfer {
  id: number;
  kind: "upload" | "download";
  name: string;
  // Host 上的路径。
  path: string;
  // 总字节数；目录打包的 zip 为 null（未知）。
  size: number | null;
  bytes: number;
  status: TransferStatus;
  // failed 时的原因。
  error?: ErrorCode;
}

interface Job {
  t: Transfer;
  cancelled: boolean;
  // 连续没有进展的失败次数。
  failures: number;
  retryAt: number;
  dc: RTCDataChannel | null;
  transferId: string;
  // 这次运行开始时 Host 那边已有的字节数：之后超过它才算有进展。
  base?: number;
  // 运行中取消时打断等待（由 runDownload 设置）。
  interrupt?: () => void;
}

interface UploadJob extends Job {
  kind: "upload";
  file: File;
  overwrite: boolean;
  hash: Promise<Uint8Array> | null;
}

interface DownloadJob extends Job {
  kind: "download";
  target: SaveTarget;
  archive: boolean;
  // 已提交到写入目标的字节数，续传从这里开始。不能用 t.bytes：它是进度，写入或提交失败时那部分并没有落盘。
  committed: number;
  // 首次打开得到的大小与修改时间，续传时交给 Host 核对。
  expected: { size: bigint; modified: bigint } | null;
  opened: boolean;
}

type AnyJob = UploadJob | DownloadJob;

const CONCURRENCY = 3;
const MAX_FAILURES = 5;
const RETRY_DELAY_MS = 1000;
// 发送缓冲的上下水位。
const HIGH_WATER = 4 << 20;
export const LOW_WATER = 1 << 20;
const READ_BLOCK = 1 << 20;
const HASH_BLOCK = 4 << 20;

export class Transfers {
  private jobs: AnyJob[] = [];
  private snapshot: Transfer[] = [];
  private listeners = new Set<() => void>();
  private completeListeners = new Set<(path: string) => void>();
  private finishedWaiters = new Map<string, (f: TransferFinished) => void>();
  private nextId = 1;
  private notifyTimer: ReturnType<typeof setTimeout> | undefined;
  private retryTimer: ReturnType<typeof setTimeout> | undefined;

  constructor(readonly fs: FsClient) {
    fs.onFinished((f) => this.finishedWaiters.get(f.transferId)?.(f));
    fs.onUsable(() => this.pump());
    // 离开 Portal（含后退离开页面）：进行中的传输取消，写入目标中止（不留下写了一半的文件）。
    fs.client.onDispose(() => {
      for (const j of this.jobs) this.cancel(j.t.id);
    });
  }

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  };

  getSnapshot = (): Transfer[] => this.snapshot;

  // 上传完成（参数为 Host 上的路径），界面据此刷新目录。
  onComplete(listener: (path: string) => void): () => void {
    this.completeListeners.add(listener);
    return () => this.completeListeners.delete(listener);
  }

  // 状态变化立即通知，进度变化合并到 100 毫秒一次。
  private changed(immediate = true) {
    if (!immediate) {
      this.notifyTimer ??= setTimeout(() => this.changed(), 100);
      return;
    }
    clearTimeout(this.notifyTimer);
    this.notifyTimer = undefined;
    this.snapshot = this.jobs.map((j) => ({ ...j.t }));
    for (const l of this.listeners) l();
  }

  private add<J extends AnyJob>(
    job: Omit<J, "t" | keyof Job> & {
      t: Omit<Transfer, "id" | "status" | "bytes">;
    },
  ) {
    const j = {
      cancelled: false,
      failures: 0,
      retryAt: 0,
      dc: null,
      transferId: "",
      ...job,
      t: { ...job.t, id: this.nextId++, status: "queued", bytes: 0 },
    } as unknown as J;
    this.jobs.push(j);
    return j;
  }

  upload(files: { file: File; path: string }[], overwrite = false): void {
    for (const { file, path } of files) {
      this.add<UploadJob>({
        kind: "upload",
        file,
        overwrite,
        hash: null,
        t: { kind: "upload", name: file.name, path, size: file.size },
      });
    }
    this.changed();
    this.pump();
  }

  download(
    items: {
      path: string;
      name: string;
      archive: boolean;
      target: SaveTarget;
    }[],
  ): void {
    for (const { path, name, archive, target } of items) {
      this.add<DownloadJob>({
        kind: "download",
        target,
        archive,
        committed: 0,
        expected: null,
        opened: false,
        t: { kind: "download", name, path, size: null },
      });
    }
    this.changed();
    this.pump();
  }

  cancel(id: number): void {
    const j = this.jobs.find((x) => x.t.id === id);
    if (!j || !isActive(j.t.status)) return;
    const running = j.t.status === "running";
    j.cancelled = true;
    if (j.transferId) this.fs.cancel(j.transferId);
    closeChannel(j.dc);
    // 正在收数据的下载由 runDownload 等在途写入结束后再中止目标，免得 abort 与 write 同时进行。
    // 还没开始收数据时没有在途写入，直接中止（abort 可重复调用，打开之后 runDownload 会再中止一次）。
    if (j.kind === "download") {
      if (running && j.interrupt) j.interrupt();
      else void discard(j.target);
    }
    j.t.status = "cancelled";
    this.changed();
    this.pump();
  }

  // 失败的任务重新开始；上传因目标已存在失败时改为覆盖。
  retry(id: number, overwrite = false): void {
    const j = this.jobs.find((x) => x.t.id === id);
    if (!j || j.t.status !== "failed") return;
    if (j.kind === "upload" && overwrite) j.overwrite = true;
    if (j.kind === "upload") j.hash = null;
    // 写入目标已中止：不能续传的目标、目录 zip（Host 不接受 offset）和已变化的文件都从头下载。
    if (
      j.kind === "download" &&
      (!j.target.resumable || j.archive || j.t.error === ErrorCode.FILE_CHANGED)
    ) {
      j.t.bytes = 0;
      j.committed = 0;
      j.t.size = null;
      j.expected = null;
      j.opened = false;
    }
    j.failures = 0;
    j.t.status = "queued";
    j.t.error = undefined;
    this.changed();
    this.pump();
  }

  // 移除已结束的任务。
  clear(): void {
    this.jobs = this.jobs.filter((j) => isActive(j.t.status));
    this.changed();
  }

  private pump() {
    clearTimeout(this.retryTimer);
    this.retryTimer = undefined;
    if (!this.fs.isUsable()) return;
    const now = Date.now();
    let running = this.jobs.filter((j) => j.t.status === "running").length;
    let nextRetry = Infinity;
    for (const j of this.jobs) {
      if (running >= CONCURRENCY) break;
      if (j.t.status === "waiting" && j.retryAt > now) {
        nextRetry = Math.min(nextRetry, j.retryAt);
        continue;
      }
      if (j.t.status !== "queued" && j.t.status !== "waiting") continue;
      running++;
      void this.run(j);
    }
    if (nextRetry < Infinity) {
      this.retryTimer = setTimeout(() => this.pump(), nextRetry - now);
    }
  }

  private async run(j: AnyJob) {
    j.t.status = "running";
    this.changed();
    const before = j.t.bytes;
    j.base = undefined;
    try {
      if (j.kind === "upload") await this.runUpload(j);
      else await this.runDownload(j);
      if (j.cancelled) return;
      j.t.status = "done";
      if (j.kind === "upload") {
        for (const l of this.completeListeners) l(j.t.path);
      }
    } catch (e) {
      if (j.cancelled) return;
      closeChannel(j.dc);
      if (j.t.bytes > (j.base ?? before)) j.failures = 0;
      j.failures++;
      if (this.retryable(j, e) && j.failures <= MAX_FAILURES) {
        j.t.status = "waiting";
        j.retryAt = Date.now() + RETRY_DELAY_MS;
      } else {
        j.t.status = "failed";
        j.t.error = e instanceof FsError ? e.code : ErrorCode.INTERNAL;
        // 不再续传：让 Host 丢弃已收到的部分，不占着上传名额与磁盘。
        if (j.kind === "upload" && j.transferId) this.fs.cancel(j.transferId);
        j.transferId = "";
        if (j.kind === "download") await j.target.abort();
      }
    } finally {
      j.dc = null;
      this.changed();
      this.pump();
    }
  }

  private retryable(j: AnyJob, e: unknown): boolean {
    const interrupted =
      e instanceof RequestError ||
      (e instanceof FsError && e.code === ErrorCode.CANCELLED);
    if (j.kind === "upload") return interrupted;
    // 下载只有写入目标可以续传时才重试；文件已变化则从头开始。
    if (!j.target.resumable || j.archive) return false;
    if (e instanceof FsError && e.code === ErrorCode.FILE_CHANGED) {
      j.expected = null;
      j.t.bytes = 0;
      j.committed = 0;
      j.t.size = null;
      return true;
    }
    return interrupted;
  }

  private progress(j: Job, bytes: number) {
    j.t.bytes = bytes;
    this.changed(false);
  }

  // ===== 上传 =====

  private async runUpload(j: UploadJob) {
    const hash = (j.hash ??= hashFile(j.file, () => j.cancelled));
    // 读不出来时不留着失败的结果：下次运行重新算。
    hash.catch(() => {
      if (j.hash === hash) j.hash = null;
    });
    let opened;
    try {
      opened = await this.fs.uploadOpen({
        path: j.t.path,
        size: BigInt(j.file.size),
        overwrite: j.overwrite,
        resumeTransferId: j.transferId || undefined,
      });
    } catch (e) {
      // Host 那边的传输已作废（校验失败、超时）：重新开始。
      if (
        j.transferId &&
        e instanceof FsError &&
        e.code === ErrorCode.NOT_FOUND
      ) {
        j.transferId = "";
        j.t.bytes = 0;
        throw new RequestError("disconnected");
      }
      throw e;
    }
    j.transferId = opened.transferId;
    // 等 Host 打开期间已取消：那时还没有 transferId，补发取消。
    if (j.cancelled) return this.fs.cancel(j.transferId);
    let pos = Number(opened.offset);
    j.base = pos;
    this.progress(j, pos);
    // Host 写入出错（磁盘满等）时推送带错误的 TransferFinished 再关通道：报这个错误，不当断线重试。
    let hostError: FsError | null = null;
    const id = j.transferId;
    this.finishedWaiters.set(id, (f) => {
      if (!f.error) return;
      hostError = new FsError(f.error.code, f.error.message);
      closeChannel(j.dc);
    });
    try {
      if (pos < j.file.size) {
        const dc = await this.fs.openTransfer(id);
        j.dc = dc;
        if (j.cancelled) return closeChannel(dc);
        const max = this.fs.maxMessageSize();
        dc.bufferedAmountLowThreshold = LOW_WATER;
        while (pos < j.file.size) {
          const block = new Uint8Array(
            await j.file.slice(pos, pos + READ_BLOCK).arrayBuffer(),
          );
          // 本地文件在上传期间变短了：读不到数据，不能原地空转。
          if (!block.length) {
            j.hash = null;
            throw new FsError(ErrorCode.IO, "file changed while uploading");
          }
          for (let o = 0; o < block.length; o += max) {
            if (j.cancelled) return;
            await drain(dc);
            send(dc, block.subarray(o, o + max));
          }
          pos += block.length;
          this.progress(j, pos);
        }
      }
      let sum: Uint8Array;
      try {
        sum = await hash;
      } catch {
        throw new FsError(ErrorCode.IO, "cannot read file");
      }
      if (j.cancelled) return;
      try {
        await this.fs.uploadCommit(id, sum);
      } catch (e) {
        // 校验失败或目标冲突：Host 已删除 .portal-part 并作废该传输。
        if (e instanceof FsError && e.code !== ErrorCode.CANCELLED)
          j.transferId = "";
        throw e;
      }
      this.progress(j, j.file.size);
    } catch (e) {
      throw (hostError as FsError | null) ?? e;
    } finally {
      this.finishedWaiters.delete(id);
    }
  }

  // ===== 下载 =====

  private async runDownload(j: DownloadJob) {
    const offset = j.committed;
    j.t.bytes = offset;
    // 从头下载：不沿用上次的大小与版本。
    if (offset === 0) j.expected = null;
    const opened = await this.fs.downloadOpen({
      path: j.t.path,
      offset: BigInt(offset),
      expectedSize: offset > 0 ? j.expected?.size : undefined,
      expectedModifiedAtUnixMs: offset > 0 ? j.expected?.modified : undefined,
    });
    if (j.cancelled) {
      this.fs.cancel(opened.transferId);
      await discard(j.target);
      return;
    }
    j.transferId = opened.transferId;
    j.base = offset;
    j.archive = opened.archive;
    if (!j.expected) {
      j.expected = { size: opened.size, modified: opened.modifiedAtUnixMs };
      j.t.size = opened.archive ? null : Number(opened.size);
    }
    this.changed();
    let finished: TransferFinished | null = null;
    let onFinished: (() => void) | null = null;
    this.finishedWaiters.set(opened.transferId, (f) => {
      finished = f;
      onFinished?.();
    });
    // 断线后不再接收新数据块；已排队的写入要先落盘，再提交，进度才与文件内容一致。
    let stopped = false;
    let writing = Promise.resolve();
    // 已经在提交：失败后不能再 close 一次当作成功。
    let closing = false;
    try {
      try {
        await j.target.open(offset, j.t.size);
      } catch (e) {
        // 接不上已写入的部分（本地文件被删或改短了）：再试时从头下载。
        j.committed = 0;
        j.t.bytes = 0;
        throw e;
      }
      j.opened = true;
      if (j.cancelled) throw new FsError(ErrorCode.CANCELLED);
      const dc = await this.fs.openTransfer(opened.transferId);
      j.dc = dc;
      if (j.cancelled) {
        closeChannel(dc);
        throw new FsError(ErrorCode.CANCELLED);
      }
      let received = 0;
      let failed: unknown = null;
      await new Promise<void>((resolve, reject) => {
        j.interrupt = () => reject(new FsError(ErrorCode.CANCELLED));
        let closeTimer: ReturnType<typeof setTimeout> | undefined;
        const check = () => {
          const f = finished as TransferFinished | null;
          if (!f) return;
          // Host 报错时不必等数据收齐（它可能已经中途关了通道）。
          if (f.error) {
            clearTimeout(closeTimer);
            reject(new FsError(f.error.code, f.error.message));
            return;
          }
          if (received < Number(f.bytes)) return;
          clearTimeout(closeTimer);
          resolve();
        };
        onFinished = check;
        dc.addEventListener("message", (e) => {
          if (stopped || !(e.data instanceof ArrayBuffer)) return;
          const b = new Uint8Array(e.data);
          received += b.length;
          writing = writing.then(async () => {
            if (failed || j.cancelled) return;
            try {
              await j.target.write(b);
              this.progress(j, j.t.bytes + b.length);
            } catch (err) {
              failed = err;
              reject(new FsError(ErrorCode.IO, String(err)));
            }
          });
          check();
        });
        // TransferFinished 走 fs 通道，可能晚于 file 通道关闭到达：稍等再判断。
        dc.addEventListener("close", () => {
          closeTimer = setTimeout(
            () => reject(new RequestError("disconnected")),
            3000,
          );
          check();
        });
        check();
      });
      await writing;
      if (failed) throw new FsError(ErrorCode.IO, String(failed));
      if (j.cancelled) throw new FsError(ErrorCode.CANCELLED);
      closing = true;
      await j.target.close();
    } catch (e) {
      stopped = true;
      await writing.catch(() => {});
      if (j.cancelled) {
        // 取消：不留下写了一半的文件。
        await discard(j.target).catch(() => {});
      } else if (j.opened && j.target.resumable) {
        // 已写入的部分先提交，续传时从这里接着写。提交失败时这次写入的全部作废，退回上次提交的位置。
        try {
          if (closing) throw e;
          await j.target.close();
          j.committed = j.t.bytes;
        } catch {
          j.t.bytes = j.committed;
        }
      }
      throw e;
    } finally {
      j.interrupt = undefined;
      this.finishedWaiters.delete(opened.transferId);
    }
  }
}

// discard 在用户取消时中止写入目标，不留下写了一半的文件。
function discard(t: SaveTarget): Promise<void> {
  return t.discard ? t.discard() : t.abort();
}

function isActive(s: TransferStatus): boolean {
  return s === "queued" || s === "running" || s === "waiting";
}

export function closeChannel(dc: RTCDataChannel | null) {
  try {
    dc?.close();
  } catch {
    // 已关闭。
  }
}

export function send(dc: RTCDataChannel, b: Uint8Array) {
  try {
    dc.send(b as Uint8Array<ArrayBuffer>);
  } catch {
    throw new RequestError("disconnected");
  }
}

// 发送缓冲高于上水位时等它降到下水位。
export function drain(dc: RTCDataChannel): Promise<void> {
  if (dc.readyState !== "open")
    return Promise.reject(new RequestError("disconnected"));
  if (dc.bufferedAmount <= HIGH_WATER) return Promise.resolve();
  return new Promise((resolve, reject) => {
    const done = () => {
      dc.removeEventListener("bufferedamountlow", low);
      dc.removeEventListener("close", closed);
    };
    const low = () => {
      done();
      resolve();
    };
    const closed = () => {
      done();
      reject(new RequestError("disconnected"));
    };
    dc.addEventListener("bufferedamountlow", low);
    dc.addEventListener("close", closed);
  });
}

// 整个文件的 SHA-256，与发送位置无关（续传时 Host 的 offset 可能小于已发送的字节数）。
export async function hashFile(
  file: Blob,
  cancelled: () => boolean = () => false,
): Promise<Uint8Array> {
  const h = sha256.create();
  for (let pos = 0; pos < file.size; pos += HASH_BLOCK) {
    if (cancelled()) throw new Error("cancelled");
    h.update(
      new Uint8Array(await file.slice(pos, pos + HASH_BLOCK).arrayBuffer()),
    );
  }
  return h.digest();
}

const stores = new WeakMap<PortalClient, Transfers>();

export function transfers(client: PortalClient): Transfers {
  let s = stores.get(client);
  if (!s) {
    s = new Transfers(fsClient(client));
    stores.set(client, s);
  }
  return s;
}

export { parentPath };
