import { ErrorCode } from "@portal/proto/common";
import type { DownloadOpened, TransferFinished } from "@portal/proto/fs";
import { afterEach, describe, expect, test, vi } from "vitest";
import { readFile } from "./content";
import { type FsClient, FsError } from "./files";
import type { SaveTarget } from "./save";
import { hashFile, Transfers } from "./transfers";

// 可以从外面兑现的 Promise。
function deferred<T = void>() {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const tick = () => new Promise((r) => setTimeout(r, 0));

// 模拟 file:<id> 通道：deliver 是 Host 发给网页的数据。
class FakeChannel extends EventTarget {
  readyState: RTCDataChannelState = "open";
  bufferedAmount = 0;
  bufferedAmountLowThreshold = 0;
  sent = 0;

  send(b: Uint8Array) {
    if (this.readyState !== "open") throw new Error("closed");
    this.sent += b.length;
  }

  deliver(b: Uint8Array) {
    if (this.readyState !== "open") return;
    this.dispatchEvent(new MessageEvent("message", { data: b.slice().buffer }));
  }

  close() {
    if (this.readyState === "closed") return;
    this.readyState = "closed";
    this.dispatchEvent(new Event("close"));
  }
}

interface OpenArgs {
  path: string;
  offset?: bigint;
  expectedSize?: bigint;
  expectedModifiedAtUnixMs?: bigint;
}

// 直接模拟 FsClient（不经 fs 通道与 protobuf），每个用例按需替换 Host 的行为。
class FakeFs {
  cancels: string[] = [];
  downloadOpens: OpenArgs[] = [];
  uploadOpens: { path: string; size: bigint }[] = [];
  commits: Uint8Array[] = [];
  transfers: string[] = [];
  channels: FakeChannel[] = [];
  private finishedListeners = new Set<(f: TransferFinished) => void>();
  private disposeFns: (() => void)[] = [];
  private seq = 0;

  client = { onDispose: (fn: () => void) => this.disposeFns.push(fn) };

  // 下载：Host 上的文件内容与是否为目录打包。
  data = new Uint8Array(0);
  archive = false;
  modified = 1n;
  // 替换 downloadOpen 的结果（返回 undefined 时用默认）。
  onDownloadOpen: (v: OpenArgs) => Promise<void> | void = () => {};
  // 替换 openTransfer：默认立即给出通道。
  onOpenTransfer: (id: string) => Promise<void> | void = () => {};
  // 从 offset 发完全部数据再报完成。
  sendAll = (id: string, dc: FakeChannel, offset: number) => {
    setTimeout(() => {
      dc.deliver(this.data.subarray(offset));
      this.finish(id, this.data.length - offset);
      dc.close();
    }, 0);
  };
  // 通道打开后 Host 的行为。
  onTransfer: (id: string, dc: FakeChannel, offset: number) => void =
    this.sendAll;
  private offsets = new Map<string, number>();

  isUsable = () => true;
  onUsable = () => () => {};
  maxMessageSize = () => 16 << 10;

  onFinished = (l: (f: TransferFinished) => void) => {
    this.finishedListeners.add(l);
    return () => this.finishedListeners.delete(l);
  };

  finish(transferId: string, bytes: number, error?: ErrorCode) {
    const f = {
      transferId,
      bytes: BigInt(bytes),
      error: error === undefined ? undefined : { code: error, message: "" },
    } as unknown as TransferFinished;
    for (const l of this.finishedListeners) l(f);
  }

  cancel = (id: string) => {
    this.cancels.push(id);
  };

  downloadOpen = async (v: OpenArgs): Promise<DownloadOpened> => {
    this.downloadOpens.push(v);
    await this.onDownloadOpen(v);
    const id = `d${++this.seq}`;
    this.offsets.set(id, Number(v.offset ?? 0n));
    return {
      transferId: id,
      size: this.archive ? 0n : BigInt(this.data.length),
      modifiedAtUnixMs: this.modified,
      archive: this.archive,
    } as DownloadOpened;
  };

  uploadOpen = async (v: { path: string; size: bigint }) => {
    this.uploadOpens.push(v);
    return { transferId: `u${++this.seq}`, offset: 0n };
  };

  uploadCommit = async (_id: string, sum: Uint8Array) => {
    this.commits.push(sum);
    return {};
  };

  openTransfer = async (id: string): Promise<RTCDataChannel> => {
    this.transfers.push(id);
    await this.onOpenTransfer(id);
    const dc = new FakeChannel();
    this.channels.push(dc);
    this.onTransfer(id, dc, this.offsets.get(id) ?? 0);
    return dc as unknown as RTCDataChannel;
  };

  get fs() {
    return this as unknown as FsClient;
  }
}

// 内存里的写入目标，记录调用顺序。
class MemoryTarget implements SaveTarget {
  readonly resumable: boolean = true;
  data = new Uint8Array(0);
  log: string[] = [];
  opens: [number, number | null][] = [];
  async open(offset: number, size: number | null) {
    this.opens.push([offset, size]);
    this.log.push("open");
    this.data = this.data.slice(0, offset);
  }
  async write(chunk: Uint8Array) {
    this.log.push("write");
    const n = new Uint8Array(this.data.length + chunk.length);
    n.set(this.data);
    n.set(chunk, this.data.length);
    this.data = n;
  }
  async close() {
    this.log.push("close");
  }
  async abort() {
    this.log.push("abort");
  }
}

// 像 Service Worker / Blob 目标一样不能续传：每次 open 都从头开始。
class OnceTarget extends MemoryTarget {
  override readonly resumable = false;
  override async open(offset: number, size: number | null) {
    await super.open(offset, size);
    this.data = new Uint8Array(0);
  }
}

function sample(n: number) {
  const b = new Uint8Array(n);
  for (let i = 0; i < n; i++) b[i] = (i * 31 + (i >> 8)) & 0xff;
  return b;
}

function status(t: Transfers, id = 1) {
  return t.getSnapshot().find((s) => s.id === id);
}

function waitStatus(t: Transfers, s: string, id = 1) {
  return expect.poll(() => status(t, id)?.status).toBe(s);
}

// 传 n 字节后 Host 报错并关通道（不可续传的目标或目录 zip 因此直接失败）。
function failAfter(host: FakeFs, n: number, code = ErrorCode.IO) {
  host.onTransfer = (id, dc, offset) => {
    setTimeout(() => {
      dc.deliver(host.data.subarray(offset, offset + n));
      dc.close();
      host.finish(id, host.data.length - offset, code);
    }, 0);
  };
}

afterEach(() => {
  vi.useRealTimers();
});

describe("F-5 重试失败的下载", () => {
  test("不能续传的目标：重试时从 0 重下，大小与版本按新打开的结果", async () => {
    const host = new FakeFs();
    host.data = sample(1000);
    failAfter(host, 400);
    const t = new Transfers(host.fs);
    const target = new OnceTarget();
    t.download([{ path: "/a.bin", name: "a.bin", archive: false, target }]);
    await waitStatus(t, "failed");
    expect(status(t)).toMatchObject({ bytes: 400, size: 1000 });

    // 文件在两次之间变了：重试时不能带着旧的 expected。
    host.data = sample(1500);
    host.modified = 2n;
    host.onTransfer = host.sendAll;
    t.retry(1);
    expect(status(t)).toMatchObject({ bytes: 0, size: null });
    await waitStatus(t, "done");
    expect(host.downloadOpens[1]).toMatchObject({
      offset: 0n,
      expectedSize: undefined,
      expectedModifiedAtUnixMs: undefined,
    });
    expect(target.opens[1]).toEqual([0, 1500]);
    expect(target.data).toEqual(host.data);
    expect(status(t)).toMatchObject({ bytes: 1500, size: 1500 });
  });

  test("目录 zip：重试时不带 offset（Host 不接受），从头写入", async () => {
    const host = new FakeFs();
    host.data = sample(1000);
    host.archive = true;
    failAfter(host, 400);
    const t = new Transfers(host.fs);
    const target = new MemoryTarget();
    t.download([{ path: "/dir", name: "dir.zip", archive: true, target }]);
    await waitStatus(t, "failed");
    expect(status(t)?.bytes).toBe(400);

    host.onTransfer = host.sendAll;
    t.retry(1);
    await waitStatus(t, "done");
    expect(host.downloadOpens[1]?.offset).toBe(0n);
    expect(target.opens[1]).toEqual([0, null]);
    expect(target.data).toEqual(host.data);
  });

  test("因 FILE_CHANGED 用尽重试后再重试：不带过期的 expected，从 0 重下", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    const host = new FakeFs();
    host.data = sample(1000);
    failAfter(host, 400, ErrorCode.FILE_CHANGED);
    // 之后每次打开都报文件已变化，直到用尽自动重试。
    let changed = true;
    host.onDownloadOpen = () => {
      if (host.downloadOpens.length > 1 && changed)
        throw new FsError(ErrorCode.FILE_CHANGED);
    };
    const t = new Transfers(host.fs);
    const target = new MemoryTarget();
    t.download([{ path: "/a.bin", name: "a.bin", archive: false, target }]);
    for (let i = 0; i < 10 && status(t)?.status !== "failed"; i++)
      await vi.advanceTimersByTimeAsync(1500);
    expect(status(t)).toMatchObject({
      status: "failed",
      error: ErrorCode.FILE_CHANGED,
    });

    changed = false;
    host.modified = 2n;
    host.onTransfer = host.sendAll;
    const n = host.downloadOpens.length;
    t.retry(1);
    await vi.advanceTimersByTimeAsync(10);
    vi.useRealTimers();
    await waitStatus(t, "done");
    expect(host.downloadOpens[n]).toMatchObject({
      offset: 0n,
      expectedSize: undefined,
    });
    expect(target.data).toEqual(host.data);
  });
});

// 像 File System Access：写入先进交换文件，close 成功才替换磁盘内容，续写位置之前缺的用零补齐。
class DiskTarget implements SaveTarget {
  readonly resumable = true;
  disk = new Uint8Array(0);
  offsets: number[] = [];
  failWrite = false;
  failClose = false;
  private swap: Uint8Array | null = null;
  private broken = false;
  async open(offset: number) {
    this.offsets.push(offset);
    this.swap = new Uint8Array(offset);
    this.swap.set(this.disk.subarray(0, offset));
    this.broken = false;
  }
  async write(chunk: Uint8Array) {
    if (this.failWrite) {
      this.broken = true;
      throw new Error("quota exceeded");
    }
    const old = this.swap!;
    this.swap = new Uint8Array(old.length + chunk.length);
    this.swap.set(old);
    this.swap.set(chunk, old.length);
  }
  async close() {
    const s = this.swap;
    this.swap = null;
    if (!s) return;
    if (this.broken || this.failClose) throw new Error("commit failed");
    this.disk = new Uint8Array(s);
  }
  async abort() {
    this.swap = null;
  }
}

describe("H-1 写入或提交失败后续传", () => {
  function start(target: DiskTarget) {
    const host = new FakeFs();
    host.data = sample(1000);
    const t = new Transfers(host.fs);
    const run = () =>
      t.download([{ path: "/a.bin", name: "a.bin", archive: false, target }]);
    return { host, t, run };
  }

  test("写到一半磁盘满：重试从头下载，不留零字节空洞", async () => {
    const target = new DiskTarget();
    const { host, t, run } = start(target);
    host.onTransfer = (_id, dc) => {
      setTimeout(async () => {
        dc.deliver(host.data.subarray(0, 500));
        await tick();
        target.failWrite = true;
        dc.deliver(host.data.subarray(500));
      }, 0);
    };
    run();
    await waitStatus(t, "failed");
    expect(status(t)?.bytes).toBe(0);
    target.failWrite = false;
    host.onTransfer = host.sendAll;
    t.retry(1);
    await waitStatus(t, "done");
    expect(target.offsets).toEqual([0, 0]);
    expect(target.disk).toEqual(host.data);
  });

  test("最后提交失败：重试从头下载", async () => {
    const target = new DiskTarget();
    const { host, t, run } = start(target);
    target.failClose = true;
    run();
    await waitStatus(t, "failed");
    target.failClose = false;
    t.retry(1);
    await waitStatus(t, "done");
    expect(target.offsets).toEqual([0, 0]);
    expect(target.disk).toEqual(host.data);
  });

  // 第一次断线提交了 400 字节，第二次断线提交失败：退回 400，而不是 700。
  test("断线续传：只从提交成功的位置接着写", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
    const target = new DiskTarget();
    const { host, t, run } = start(target);
    const drop = (n: number) => (_id: string, dc: FakeChannel, at: number) => {
      setTimeout(() => {
        dc.deliver(host.data.subarray(at, at + n));
        dc.close();
      }, 0);
    };
    host.onTransfer = drop(400);
    run();
    await vi.advanceTimersByTimeAsync(3500);
    expect(target.disk.length).toBe(400);
    host.onTransfer = drop(300);
    target.failClose = true;
    await vi.advanceTimersByTimeAsync(4000);
    expect(target.offsets).toEqual([0, 400]);
    target.failClose = false;
    host.onTransfer = host.sendAll;
    await vi.advanceTimersByTimeAsync(2000);
    vi.useRealTimers();
    await waitStatus(t, "done");
    expect(target.offsets).toEqual([0, 400, 400]);
    expect(target.disk).toEqual(host.data);
  });
});

describe("F-6 readFile 中止", () => {
  test("打开 file 通道期间中止：通知 Host 取消，关掉通道不再收数据", async () => {
    const host = new FakeFs();
    host.data = sample(1000);
    const gate = deferred();
    host.onOpenTransfer = () => gate.promise;
    let delivered = false;
    host.onTransfer = (id, dc) => {
      setTimeout(() => {
        delivered = dc.readyState === "open";
        dc.deliver(host.data);
        host.finish(id, host.data.length);
      }, 0);
    };
    const ac = new AbortController();
    const p = readFile(host.fs, "/a.bin", 1 << 20, ac.signal);
    await expect.poll(() => host.transfers.length).toBe(1);
    ac.abort(new Error("gone"));
    gate.resolve();
    await expect(p).rejects.toThrow("gone");
    expect(host.cancels).toEqual(["d1"]);
    expect(host.channels[0]?.readyState).toBe("closed");
    await tick();
    expect(delivered).toBe(false);
  });

  test("打开下载期间中止：通知 Host 取消，不打开 file 通道", async () => {
    const host = new FakeFs();
    host.data = sample(1000);
    const gate = deferred();
    host.onDownloadOpen = () => gate.promise;
    const ac = new AbortController();
    const p = readFile(host.fs, "/a.bin", 1 << 20, ac.signal);
    await tick();
    ac.abort(new Error("gone"));
    gate.resolve();
    await expect(p).rejects.toThrow("gone");
    expect(host.cancels).toEqual(["d1"]);
    expect(host.transfers).toEqual([]);
  });

  test("已中止的 signal：立即失败，不向 Host 打开下载", async () => {
    const host = new FakeFs();
    const ac = new AbortController();
    ac.abort(new Error("gone"));
    await expect(
      readFile(host.fs, "/a.bin", 1 << 20, ac.signal),
    ).rejects.toThrow("gone");
    expect(host.downloadOpens).toEqual([]);
    expect(host.transfers).toEqual([]);
  });
});

describe("F-9 打开期间取消与哈希重算", () => {
  test("等待 target.open 时取消：打开后中止目标，不打开 file 通道", async () => {
    const host = new FakeFs();
    host.data = sample(1000);
    const t = new Transfers(host.fs);
    const target = new MemoryTarget();
    const gate = deferred();
    target.open = async () => {
      target.log.push("open");
      await gate.promise;
      target.log.push("opened");
    };
    t.download([{ path: "/a.bin", name: "a.bin", archive: false, target }]);
    await expect.poll(() => target.log).toContain("open");
    t.cancel(1);
    gate.resolve();
    await expect.poll(() => target.log.at(-1)).toBe("abort");
    expect(target.log.lastIndexOf("abort")).toBeGreaterThan(
      target.log.indexOf("opened"),
    );
    expect(target.log).not.toContain("close");
    expect(host.cancels).toContain("d1");
    expect(host.transfers).toEqual([]);
    expect(status(t)?.status).toBe("cancelled");
  });

  test("等待 openTransfer 时取消：通道被关闭，目标被中止且没有写入", async () => {
    const host = new FakeFs();
    host.data = sample(1000);
    const gate = deferred();
    host.onOpenTransfer = () => gate.promise;
    // Host 不主动关通道：只有网页关掉它才不泄漏。
    host.onTransfer = () => {};
    const t = new Transfers(host.fs);
    const target = new MemoryTarget();
    t.download([{ path: "/a.bin", name: "a.bin", archive: false, target }]);
    await expect.poll(() => host.transfers.length).toBe(1);
    t.cancel(1);
    const aborts = target.log.filter((x) => x === "abort").length;
    gate.resolve();
    await expect.poll(() => host.channels[0]?.readyState).toBe("closed");
    await expect
      .poll(() => target.log.filter((x) => x === "abort").length)
      .toBeGreaterThan(aborts);
    expect(target.log).not.toContain("write");
    expect(target.log).not.toContain("close");
    expect(status(t)?.status).toBe("cancelled");
  });

  test("首次计算哈希读文件失败：重试时重新计算，提交正确的哈希", async () => {
    const host = new FakeFs();
    const content = sample(5000);
    const blob = new Blob([content]);
    // 第一次读取（哈希先开始读）失败，之后正常。
    let reads = 0;
    const file = {
      name: "a.bin",
      size: content.length,
      slice: (start: number, end: number) => {
        const part = blob.slice(start, end);
        return {
          arrayBuffer: () =>
            reads++ === 0
              ? Promise.reject(new Error("unreadable"))
              : part.arrayBuffer(),
        };
      },
    } as unknown as File;
    const t = new Transfers(host.fs);
    t.upload([{ file, path: "/a.bin" }]);
    await waitStatus(t, "failed");
    expect(status(t)?.error).toBe(ErrorCode.IO);
    expect(host.commits).toEqual([]);

    t.retry(1);
    await waitStatus(t, "done");
    expect(host.commits).toEqual([await hashFile(blob)]);
  });
});

describe("F-10 Host 报错的 TransferFinished", () => {
  test("下载未收齐时 Host 报错：立即以该错误失败，不等 3 秒报断线", async () => {
    const host = new FakeFs();
    host.data = sample(1000);
    failAfter(host, 400, ErrorCode.FILE_CHANGED);
    const t = new Transfers(host.fs);
    const target = new OnceTarget();
    const start = Date.now();
    t.download([{ path: "/a.bin", name: "a.bin", archive: false, target }]);
    await waitStatus(t, "failed");
    expect(Date.now() - start).toBeLessThan(1000);
    expect(status(t)?.error).toBe(ErrorCode.FILE_CHANGED);
  });

  test("下载通道仍开着时 Host 报错：也立即失败", async () => {
    const host = new FakeFs();
    host.data = sample(1000);
    host.onTransfer = (id, dc) => {
      setTimeout(() => {
        dc.deliver(host.data.subarray(0, 400));
        host.finish(id, 1000, ErrorCode.IO);
      }, 0);
    };
    const t = new Transfers(host.fs);
    const target = new OnceTarget();
    t.download([{ path: "/a.bin", name: "a.bin", archive: false, target }]);
    await waitStatus(t, "failed");
    expect(status(t)?.error).toBe(ErrorCode.IO);
  });

  test("readFile 未收齐时 Host 报错：立即抛出 FsError", async () => {
    const host = new FakeFs();
    host.data = sample(1000);
    failAfter(host, 400, ErrorCode.FILE_CHANGED);
    const start = Date.now();
    const err = await readFile(host.fs, "/a.bin", 1 << 20).catch((e) => e);
    expect(Date.now() - start).toBeLessThan(1000);
    expect(err).toBeInstanceOf(FsError);
    expect(err).toMatchObject({ code: ErrorCode.FILE_CHANGED });
  });
});

// M-29：不再续传的上传要让 Host 丢弃，否则一直占着名额与磁盘。
describe("上传结束时通知 Host 丢弃", () => {
  const file = () => new File([sample(1000)], "a.bin");

  test("等待 uploadOpen 时取消：打开后补发取消，不打开 file 通道", async () => {
    const host = new FakeFs();
    const gate = deferred();
    const open = host.uploadOpen;
    host.uploadOpen = async (v) => {
      await gate.promise;
      return open(v);
    };
    const t = new Transfers(host.fs);
    t.upload([{ file: file(), path: "/a.bin" }]);
    await tick();
    t.cancel(1);
    expect(host.cancels).toEqual([]);
    gate.resolve();
    await expect.poll(() => host.cancels).toEqual(["u1"]);
    expect(host.transfers).toEqual([]);
    expect(status(t)?.status).toBe("cancelled");
  });

  test("上传失败：取消 Host 上的传输", async () => {
    const host = new FakeFs();
    host.onTransfer = (id, dc) => {
      host.finish(id, 0, ErrorCode.IO);
      dc.close();
    };
    const t = new Transfers(host.fs);
    t.upload([{ file: file(), path: "/a.bin" }]);
    await expect.poll(() => status(t)?.status).toBe("failed");
    expect(host.cancels).toEqual(["u1"]);
  });
});
