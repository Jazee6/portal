// fs 通道客户端：在 `fs` DataChannel 上发 FsRequest、按 id 等待 FsResponse，合并分片的目录，
// 分发 Host 推送的 TransferFinished。每次可用（连通、续连、升为 Full）时按需重新打开通道。
// 线上格式见 proto/portal/v1/fs.proto 与 docs/protocol.md §6。
import {
  create,
  fromBinary,
  type MessageInitShape,
  toBinary,
} from "@bufbuild/protobuf";
import { AccessLevel, ErrorCode } from "@portal/proto/common";
import {
  type DownloadOpened,
  type FileEntry,
  type FileVersion,
  type FsDirectory,
  FsRequestSchema,
  type FsResponse,
  FsResponseSchema,
  type TransferFinished,
  type UploadOpened,
} from "@portal/proto/fs";
import { type PortalClient, RequestError } from "./client";

// Host 返回的错误。
export class FsError extends Error {
  constructor(
    readonly code: ErrorCode,
    message = "",
  ) {
    super(message || `fs request failed: ${ErrorCode[code]}`);
    this.name = "FsError";
  }
}

type RequestInit = MessageInitShape<typeof FsRequestSchema>["request"];
type Result = FsResponse["result"];
type ResultMap = {
  [K in NonNullable<Result["case"]>]: Extract<Result, { case: K }>["value"];
};

interface Pending {
  resolve: (r: FsResponse) => void;
  reject: (e: Error) => void;
  timer: ReturnType<typeof setTimeout>;
  // 重新开始计时（分片目录每收到一片就续上）。
  arm: () => void;
  // 分片目录已收到的条目。
  entries: FileEntry[];
}

const REQUEST_TIMEOUT_MS = 30_000;
// UploadCommit 要等 Host 写完并校验（Host 端最多等 60 秒没有数据）。
const COMMIT_TIMEOUT_MS = 120_000;
// 递归删除大目录可能要几分钟；真断线时请求会立即失败，不靠这个超时。
const DELETE_TIMEOUT_MS = 600_000;

export type FinishedListener = (f: TransferFinished) => void;

export class FsClient {
  private dc: RTCDataChannel | null = null;
  private opening: Promise<RTCDataChannel> | null = null;
  private nextId = 1;
  private pending = new Map<number, Pending>();
  private finishedListeners = new Set<FinishedListener>();
  private usableListeners = new Set<() => void>();
  private usable = false;
  // 打开着的 file:<id> 通道，断线时一并关闭。
  private transfers = new Set<RTCDataChannel>();

  constructor(readonly client: PortalClient) {
    client.subscribe(() => this.onState());
    this.onState();
    // dispose 不再派发状态变化：在这里按断线处理，关掉 fs 与 file 通道。
    client.onDispose(() => {
      if (!this.usable) return;
      this.usable = false;
      this.closeChannel();
      for (const dc of this.transfers) shut(dc);
      this.transfers.clear();
      for (const l of this.usableListeners) l();
    });
  }

  // P2P 已连通且为 Full。
  isUsable(): boolean {
    return this.usable;
  }

  // 可用性变化（断线、续连、Access Level 变化）。
  onUsable(listener: () => void): () => void {
    this.usableListeners.add(listener);
    return () => this.usableListeners.delete(listener);
  }

  onFinished(listener: FinishedListener): () => void {
    this.finishedListeners.add(listener);
    return () => this.finishedListeners.delete(listener);
  }

  private onState() {
    const s = this.client.getState();
    const usable =
      s.phase === "admitted" &&
      s.rtc === "connected" &&
      s.access === AccessLevel.FULL;
    if (usable === this.usable) return;
    this.usable = usable;
    if (!usable) {
      this.closeChannel();
      for (const dc of this.transfers) shut(dc);
      this.transfers.clear();
    }
    for (const l of this.usableListeners) l();
  }

  private closeChannel() {
    const dc = this.dc;
    this.dc = null;
    this.opening = null;
    // 正在打开的 channel() 靠它的 close 事件 reject。
    if (dc) shut(dc);
    const pending = [...this.pending.values()];
    this.pending.clear();
    for (const p of pending) {
      clearTimeout(p.timer);
      p.reject(new RequestError("disconnected"));
    }
  }

  private channel(): Promise<RTCDataChannel> {
    if (this.dc?.readyState === "open") return Promise.resolve(this.dc);
    if (this.opening) return this.opening;
    const dc = this.usable ? this.client.openChannel("fs") : null;
    if (!dc) return Promise.reject(new RequestError("disconnected"));
    this.dc = dc;
    const opening = new Promise<RTCDataChannel>((resolve, reject) => {
      dc.addEventListener("open", () => resolve(dc), { once: true });
      dc.addEventListener(
        "close",
        () => reject(new RequestError("disconnected")),
        {
          once: true,
        },
      );
    });
    this.opening = opening;
    dc.addEventListener("message", (e) => {
      if (this.dc === dc && e.data instanceof ArrayBuffer) {
        this.onMessage(new Uint8Array(e.data));
      }
    });
    dc.addEventListener("close", () => {
      if (this.dc === dc) this.closeChannel();
    });
    opening.then(
      () => {
        if (this.opening === opening) this.opening = null;
      },
      () => {
        if (this.opening === opening) this.opening = null;
      },
    );
    return opening;
  }

  private onMessage(data: Uint8Array) {
    let r: FsResponse;
    try {
      r = fromBinary(FsResponseSchema, data);
    } catch {
      return;
    }
    if (r.id === 0) {
      if (r.result.case === "transferFinished") {
        for (const l of this.finishedListeners) l(r.result.value);
      }
      return;
    }
    const p = this.pending.get(r.id);
    if (!p) return;
    if (r.result.case === "directory") {
      p.entries.push(...r.result.value.entries);
      if (r.result.value.partial) {
        // 大目录分很多片：只要还在来，就不算超时。
        p.arm();
        return;
      }
      r.result.value.entries = p.entries;
    }
    this.pending.delete(r.id);
    clearTimeout(p.timer);
    p.resolve(r);
  }

  // 发送请求并等待响应；Host 返回错误时抛出 FsError，超时或断线抛出 RequestError。
  async request(
    request: RequestInit,
    timeoutMs = REQUEST_TIMEOUT_MS,
  ): Promise<FsResponse["result"]> {
    const dc = await this.channel();
    const id = this.nextId;
    // id 0 留给 Host 的推送。
    this.nextId = id >= 0xffff_ffff ? 1 : id + 1;
    const r = await new Promise<FsResponse>((resolve, reject) => {
      const expire = () => {
        this.pending.delete(id);
        reject(new RequestError("timeout"));
      };
      const p: Pending = {
        resolve,
        reject,
        timer: setTimeout(expire, timeoutMs),
        arm: () => {
          clearTimeout(p.timer);
          p.timer = setTimeout(expire, timeoutMs);
        },
        entries: [],
      };
      const timer = p.timer;
      this.pending.set(id, p);
      try {
        dc.send(
          toBinary(FsRequestSchema, create(FsRequestSchema, { id, request })),
        );
      } catch {
        this.pending.delete(id);
        clearTimeout(timer);
        // 请求太大（如一次删除很多路径）也会抛错；通道还开着时不能说成断线。
        reject(
          dc.readyState === "open"
            ? new FsError(ErrorCode.INTERNAL, "request too large")
            : new RequestError("disconnected"),
        );
      }
    });
    if (r.result.case === "error") {
      throw new FsError(r.result.value.code, r.result.value.message);
    }
    return r.result;
  }

  private async expect<K extends keyof ResultMap>(
    kind: K,
    request: RequestInit,
    timeoutMs?: number,
  ): Promise<ResultMap[K]> {
    const r = await this.request(request, timeoutMs);
    if (r.case !== kind)
      throw new FsError(ErrorCode.INTERNAL, `unexpected ${r.case}`);
    return r.value as ResultMap[K];
  }

  list(path: string): Promise<FsDirectory> {
    return this.expect("directory", { case: "list", value: { path } });
  }

  stat(path: string): Promise<FileEntry> {
    return this.expect("entry", { case: "stat", value: { path } });
  }

  async mkdir(path: string): Promise<void> {
    await this.expect("ack", { case: "mkdir", value: { path } });
  }

  async rename(from: string, to: string): Promise<void> {
    await this.expect("ack", { case: "rename", value: { from, to } });
  }

  // 路径多时分几次发，每条请求不超过 SCTP 的消息上限。
  async delete(paths: string[]): Promise<void> {
    for (const batch of deleteBatches(paths, this.maxMessageSize())) {
      await this.expect(
        "ack",
        { case: "delete", value: { paths: batch } },
        DELETE_TIMEOUT_MS,
      );
    }
  }

  uploadOpen(value: {
    path: string;
    size: bigint;
    overwrite?: boolean;
    resumeTransferId?: string;
    expected?: FileVersion;
  }): Promise<UploadOpened> {
    return this.expect("uploadOpened", { case: "uploadOpen", value });
  }

  uploadCommit(transferId: string, sha256: Uint8Array): Promise<FileEntry> {
    return this.expect(
      "entry",
      { case: "uploadCommit", value: { transferId, sha256 } },
      COMMIT_TIMEOUT_MS,
    );
  }

  downloadOpen(value: {
    path: string;
    offset?: bigint;
    expectedSize?: bigint;
    expectedModifiedAtUnixMs?: bigint;
  }): Promise<DownloadOpened> {
    return this.expect("downloadOpened", { case: "downloadOpen", value });
  }

  // 尽力而为：断线时 Host 那边的传输本来也会中断。
  cancel(transferId: string): void {
    this.request({ case: "transferCancel", value: { transferId } }).catch(
      () => {},
    );
  }

  // 打开 file:<transferId>，等它打开。
  async openTransfer(transferId: string): Promise<RTCDataChannel> {
    const dc = this.usable
      ? this.client.openChannel(`file:${transferId}`)
      : null;
    if (!dc) throw new RequestError("disconnected");
    this.transfers.add(dc);
    dc.addEventListener("close", () => this.transfers.delete(dc), {
      once: true,
    });
    await new Promise<void>((resolve, reject) => {
      dc.addEventListener("open", () => resolve(), { once: true });
      dc.addEventListener(
        "close",
        () => reject(new RequestError("disconnected")),
        {
          once: true,
        },
      );
    });
    return dc;
  }

  maxMessageSize(): number {
    return this.client.maxMessageSize();
  }
}

// deleteBatches 按估算的编码大小（每个路径的 UTF-8 长度加字段开销）把路径分组。
export function deleteBatches(paths: string[], maxBytes: number): string[][] {
  const limit = Math.max(1024, maxBytes - 256);
  const out: string[][] = [];
  let cur: string[] = [];
  let size = 0;
  for (const p of paths) {
    const n = new TextEncoder().encode(p).length + 8;
    if (cur.length && size + n > limit) {
      out.push(cur);
      cur = [];
      size = 0;
    }
    cur.push(p);
    size += n;
  }
  if (cur.length) out.push(cur);
  return out;
}

// shut 关闭通道并保证监听方收到 close 事件：本地 pc.close() 把通道直接置为 closed，
// 却不派发 close，等着它的传输与请求会一直挂着。
function shut(dc: RTCDataChannel) {
  const closed = dc.readyState === "closed";
  try {
    dc.close();
  } catch {
    // 已关闭。
  }
  if (closed) dc.dispatchEvent(new Event("close"));
}

const stores = new WeakMap<PortalClient, FsClient>();

export function fsClient(client: PortalClient): FsClient {
  let s = stores.get(client);
  if (!s) {
    s = new FsClient(client);
    stores.set(client, s);
  }
  return s;
}

// ===== 虚拟路径 =====

export function joinPath(dir: string, name: string): string {
  return dir === "/" ? `/${name}` : `${dir}/${name}`;
}

export function parentPath(path: string): string {
  const i = path.lastIndexOf("/");
  return i <= 0 ? "/" : path.slice(0, i);
}

export function baseName(path: string): string {
  return path.slice(path.lastIndexOf("/") + 1);
}

// 路径的各级：[{name, path}]，不含根。
export function pathSegments(path: string): { name: string; path: string }[] {
  const parts = path.split("/").filter(Boolean);
  return parts.map((name, i) => ({
    name,
    path: `/${parts.slice(0, i + 1).join("/")}`,
  }));
}
