import {
  create,
  fromBinary,
  type MessageInitShape,
  toBinary,
} from "@bufbuild/protobuf";
import { AccessLevel, ErrorCode } from "@portal/proto/common";
import { FileKind, FsRequestSchema, FsResponseSchema } from "@portal/proto/fs";
import { describe, expect, test } from "vitest";
import { type PortalClient, RequestError, type State } from "./client";
import { deleteBatches, FsClient, pathSegments } from "./files";
import type { SaveTarget } from "./save";
import { hashFile, Transfers } from "./transfers";
import { readFile, saveFile, TooLargeError } from "./content";

type ResultInit = MessageInitShape<typeof FsResponseSchema>["result"];

// 模拟 RTCDataChannel：两端各一个对象，send 交给对端。
class FakeChannel extends EventTarget {
  readyState: RTCDataChannelState = "connecting";
  bufferedAmount = 0;
  bufferedAmountLowThreshold = 0;
  peer: ((b: Uint8Array) => void) | null = null;
  onClosed: (() => void) | null = null;

  constructor(readonly label: string) {
    super();
  }

  open() {
    this.readyState = "open";
    this.dispatchEvent(new Event("open"));
  }

  send(b: Uint8Array) {
    if (this.readyState !== "open") throw new Error("closed");
    const copy = b.slice();
    queueMicrotask(() => this.peer?.(copy));
  }

  // Host 发给网页。
  deliver(b: Uint8Array) {
    if (this.readyState !== "open") return;
    const ev = new MessageEvent("message", { data: b.slice().buffer });
    this.dispatchEvent(ev);
  }

  close() {
    if (this.readyState === "closed") return;
    this.readyState = "closed";
    this.dispatchEvent(new Event("close"));
    this.onClosed?.();
  }
}

class FakeClient {
  state: State = {
    phase: "admitted",
    access: AccessLevel.FULL,
    capabilities: [],
    hostVersion: "",
    hostOs: "",
    turnQuotaExceeded: false,
    rtc: "connected",
    route: "direct",
    driver: null,
  };
  listeners = new Set<() => void>();
  onOpen: (dc: FakeChannel) => void = () => {};

  subscribe = (l: () => void) => {
    this.listeners.add(l);
    return () => this.listeners.delete(l);
  };
  getState = () => this.state;
  maxMessageSize = () => 16 << 10;
  disposeFns: (() => void)[] = [];
  onDispose = (fn: () => void) => this.disposeFns.push(fn);
  dispose() {
    for (const fn of this.disposeFns) fn();
  }
  openChannel(label: string) {
    const dc = new FakeChannel(label);
    queueMicrotask(() => {
      this.onOpen(dc);
      if (dc.readyState === "connecting") dc.open();
    });
    return dc as unknown as RTCDataChannel;
  }
  setRtc(rtc: "connected" | "reconnecting") {
    if (this.state.phase === "admitted") this.state = { ...this.state, rtc };
    for (const l of this.listeners) l();
  }
}

const fileEntry = (name: string) => ({ name, kind: FileKind.FILE });

function respond(dc: FakeChannel, id: number, result: ResultInit) {
  dc.deliver(
    toBinary(FsResponseSchema, create(FsResponseSchema, { id, result })),
  );
}

function setup() {
  const c = new FakeClient();
  const fs = new FsClient(c as unknown as PortalClient);
  return { c, fs };
}

describe("FsClient", () => {
  test("本地 pc.close() 不派发 close：等待中的 fs 通道与 file 通道仍会失败", async () => {
    const { c, fs } = setup();
    const channels: FakeChannel[] = [];
    c.onOpen = (dc) => {
      dc.open = () => {};
      channels.push(dc);
    };
    const list = fs.list("/");
    const transfer = fs.openTransfer("t1");
    await new Promise((r) => setTimeout(r, 0));
    expect(channels).toHaveLength(2);
    for (const dc of channels) dc.readyState = "closed";
    c.setRtc("reconnecting");
    await expect(list).rejects.toBeInstanceOf(RequestError);
    await expect(transfer).rejects.toBeInstanceOf(RequestError);
  });

  test("合并分片的目录，分发 id 0 的 TransferFinished", async () => {
    const { c, fs } = setup();
    const finished: string[] = [];
    fs.onFinished((f) => finished.push(f.transferId));
    c.onOpen = (dc) => {
      dc.peer = (b) => {
        const req = fromBinary(FsRequestSchema, b);
        expect(req.id).not.toBe(0);
        respond(dc, 0, {
          case: "transferFinished",
          value: { transferId: "t1" },
        });
        respond(dc, req.id, {
          case: "directory",
          value: { path: "/a", entries: [fileEntry("x")], partial: true },
        });
        respond(dc, req.id, {
          case: "directory",
          value: { path: "/a", entries: [fileEntry("y")], partial: false },
        });
      };
    };
    const d = await fs.list("/a");
    expect(d.entries.map((e) => e.name)).toEqual(["x", "y"]);
    expect(finished).toEqual(["t1"]);
  });

  test("Host 的错误抛出 FsError，断线时 pending 请求被拒绝", async () => {
    const { c, fs } = setup();
    let fsDc: FakeChannel | null = null;
    let reply = true;
    c.onOpen = (dc) => {
      fsDc = dc;
      dc.peer = (b) => {
        const req = fromBinary(FsRequestSchema, b);
        if (reply)
          respond(dc, req.id, {
            case: "error",
            value: { code: ErrorCode.NOT_FOUND },
          });
      };
    };
    await expect(fs.stat("/nope")).rejects.toMatchObject({
      code: ErrorCode.NOT_FOUND,
    });
    reply = false;
    const p = fs.stat("/slow");
    await new Promise((r) => setTimeout(r, 0));
    c.setRtc("reconnecting");
    await expect(p).rejects.toMatchObject({ reason: "disconnected" });
    expect(fsDc!.readyState).toBe("closed");
    // 重新连通后重新打开 fs 通道。
    reply = true;
    c.setRtc("connected");
    await expect(fs.stat("/x")).rejects.toMatchObject({
      code: ErrorCode.NOT_FOUND,
    });
  });

  test("pathSegments", () => {
    expect(pathSegments("/")).toEqual([]);
    expect(pathSegments("/C:/Users")).toEqual([
      { name: "C:", path: "/C:" },
      { name: "Users", path: "/C:/Users" },
    ]);
  });
});

// 模拟 Host 的上传与下载。
class FakeHost {
  files = new Map<string, Uint8Array>();
  uploads = new Map<
    string,
    {
      path: string;
      size: number;
      data: Uint8Array;
      written: number;
      dc: FakeChannel | null;
    }
  >();
  downloads = new Map<string, { data: Uint8Array; offset: number }>();
  commits: Uint8Array[] = [];
  opens: { overwrite: boolean; expected?: { size: bigint } }[] = [];
  // 上传通道收到这么多字节后断开（模拟断线）。
  cutUploadAt = -1;
  // 续传时 Host 的 offset 比实际写入的少（模拟最后几块还在缓冲中）。
  resumeBehind = 0;
  // 下载通道发送这么多字节后断开。
  cutDownloadAt = -1;
  seq = 0;

  constructor(c: FakeClient) {
    c.onOpen = (dc) => {
      if (dc.label === "fs")
        dc.peer = (b) => this.onFs(dc, fromBinary(FsRequestSchema, b));
      else this.onFile(dc, dc.label.slice(5));
    };
  }

  private fsDc: FakeChannel | null = null;

  private onFs(
    dc: FakeChannel,
    req: ReturnType<typeof fromBinary<typeof FsRequestSchema>>,
  ) {
    this.fsDc = dc;
    const r = req.request;
    switch (r.case) {
      case "uploadOpen": {
        const v = r.value;
        this.opens.push(v);
        const old = v.resumeTransferId
          ? this.uploads.get(v.resumeTransferId)
          : undefined;
        if (old) {
          old.dc?.close();
          old.written = Math.max(0, old.written - this.resumeBehind);
          return respond(dc, req.id, {
            case: "uploadOpened",
            value: {
              transferId: v.resumeTransferId,
              offset: BigInt(old.written),
            },
          });
        }
        const id = `u${++this.seq}`;
        this.uploads.set(id, {
          path: v.path,
          size: Number(v.size),
          data: new Uint8Array(Number(v.size)),
          written: 0,
          dc: null,
        });
        return respond(dc, req.id, {
          case: "uploadOpened",
          value: { transferId: id, offset: 0n },
        });
      }
      case "uploadCommit": {
        const u = this.uploads.get(r.value.transferId)!;
        const wait = () => {
          if (u.written < u.size) {
            if (u.dc?.readyState !== "open") {
              return respond(dc, req.id, {
                case: "error",
                value: { code: ErrorCode.CANCELLED },
              });
            }
            return setTimeout(wait, 5);
          }
          this.commits.push(r.value.sha256);
          this.files.set(u.path, u.data);
          u.dc?.close();
          respond(dc, req.id, {
            case: "entry",
            value: { name: u.path, size: BigInt(u.size) },
          });
        };
        return wait();
      }
      case "downloadOpen": {
        const data = this.files.get(r.value.path)!;
        const id = `d${++this.seq}`;
        this.downloads.set(id, { data, offset: Number(r.value.offset) });
        return respond(dc, req.id, {
          case: "downloadOpened",
          value: {
            transferId: id,
            size: BigInt(data.length),
            modifiedAtUnixMs: 1n,
          },
        });
      }
      case "transferCancel":
        return respond(dc, req.id, { case: "ack", value: {} });
    }
  }

  private onFile(dc: FakeChannel, id: string) {
    const u = this.uploads.get(id);
    if (u) {
      u.dc = dc;
      dc.peer = (b) => {
        if (dc.readyState !== "open") return;
        u.data.set(b, u.written);
        u.written += b.length;
        if (this.cutUploadAt >= 0 && u.written >= this.cutUploadAt) {
          this.cutUploadAt = -1;
          dc.close();
        }
      };
      return;
    }
    const d = this.downloads.get(id)!;
    // 浏览器里 message 是单独的任务，晚于 open 回调之后的微任务。
    setTimeout(() => {
      let end = d.data.length;
      if (this.cutDownloadAt >= 0) {
        end = Math.min(end, this.cutDownloadAt);
        this.cutDownloadAt = -1;
      }
      // TransferFinished 先于最后一块数据到达。
      const sent = end - d.offset;
      const last = Math.max(d.offset, end - 1000);
      for (let o = d.offset; o < last; o += 4096)
        dc.deliver(d.data.subarray(o, Math.min(o + 4096, last)));
      if (end === d.data.length) {
        respond(this.fsDc!, 0, {
          case: "transferFinished",
          value: { transferId: id, bytes: BigInt(sent) },
        });
        dc.deliver(d.data.subarray(last, end));
        dc.close();
      } else {
        dc.deliver(d.data.subarray(last, end));
        dc.close();
      }
    }, 0);
  }
}

function waitFor(t: Transfers, id: number, status: string) {
  return new Promise<void>((resolve, reject) => {
    const check = () => {
      const x = t.getSnapshot().find((s) => s.id === id);
      if (x?.status === status) {
        off();
        resolve();
      } else if (x?.status === "failed") {
        off();
        reject(new Error(`failed: ${x.error}`));
      }
    };
    const off = t.subscribe(check);
    check();
  });
}

function sample(n: number) {
  const b = new Uint8Array(n);
  for (let i = 0; i < n; i++) b[i] = (i * 31 + (i >> 8)) & 0xff;
  return b;
}

async function digest(b: Uint8Array) {
  return new Uint8Array(
    await crypto.subtle.digest("SHA-256", b as Uint8Array<ArrayBuffer>),
  );
}

class MemoryTarget implements SaveTarget {
  readonly resumable: boolean = true;
  data = new Uint8Array(0);
  closed = 0;
  async open(offset: number) {
    this.data = this.data.slice(0, offset);
  }
  async write(chunk: Uint8Array) {
    const n = new Uint8Array(this.data.length + chunk.length);
    n.set(this.data);
    n.set(chunk, this.data.length);
    this.data = n;
  }
  async close() {
    this.closed++;
  }
  async abort() {}
}

describe("Transfers", () => {
  test("hashFile 与 WebCrypto 一致", async () => {
    const b = sample(9 << 20);
    expect(await hashFile(new Blob([b]))).toEqual(await digest(b));
  });

  test(
    "上传中断后续传，Host 的 offset 小于已发送的字节数",
    { timeout: 15_000 },
    async () => {
      const { c, fs } = setup();
      const host = new FakeHost(c);
      host.cutUploadAt = 1 << 20;
      host.resumeBehind = 100_000;
      const t = new Transfers(fs);
      const content = sample((3 << 20) + 123);
      t.upload([{ file: new File([content], "a.bin"), path: "/a.bin" }]);
      await waitFor(t, 1, "done");
      expect(host.files.get("/a.bin")).toEqual(content);
      expect(host.commits[0]).toEqual(await digest(content));
    },
  );

  test(
    "下载：TransferFinished 先于最后的数据到达；中断后从已写入处续传",
    { timeout: 15_000 },
    async () => {
      const { c, fs } = setup();
      const host = new FakeHost(c);
      const content = sample(300_000);
      host.files.set("/b.bin", content);
      const t = new Transfers(fs);
      const target = new MemoryTarget();
      t.download([{ path: "/b.bin", name: "b.bin", archive: false, target }]);
      await waitFor(t, 1, "done");
      expect(target.data).toEqual(content);

      host.cutDownloadAt = 100_000;
      const target2 = new MemoryTarget();
      t.download([
        { path: "/b.bin", name: "b.bin", archive: false, target: target2 },
      ]);
      await waitFor(t, 2, "done");
      expect(target2.data).toEqual(content);
      expect(target2.closed).toBe(2);
    },
  );

  test(
    "下载：断线时排队中的写入先落盘再提交，续传后内容完整",
    { timeout: 15_000 },
    async () => {
      const { c, fs } = setup();
      const host = new FakeHost(c);
      const content = sample(300_000);
      host.files.set("/c.bin", content);
      host.cutDownloadAt = 20_000;
      const t = new Transfers(fs);
      const target = new SlowTarget();
      t.download([{ path: "/c.bin", name: "c.bin", archive: false, target }]);
      await waitFor(t, 1, "done");
      expect(target.data).toEqual(content);
    },
  );
});

test(
  "下载：不能续传的目标失败后重试，从头下载",
  { timeout: 15_000 },
  async () => {
    const { c, fs } = setup();
    const host = new FakeHost(c);
    const content = sample(300_000);
    host.files.set("/d.bin", content);
    host.cutDownloadAt = 100_000;
    const t = new Transfers(fs);
    const target = new OnceTarget();
    t.download([{ path: "/d.bin", name: "d.bin", archive: false, target }]);
    await expect(waitFor(t, 1, "done")).rejects.toThrow("failed");
    t.retry(1);
    await waitFor(t, 1, "done");
    expect(target.data).toEqual(content);
  },
);

// 像 Service Worker / Blob 目标一样不能续传：每次 open 都从头开始。
class OnceTarget extends MemoryTarget {
  override readonly resumable = false;
  override async open() {
    this.data = new Uint8Array(0);
  }
}

// 前几块写得很慢（慢过 3 秒的断线判定）；提交之后的写入被静默丢弃，模拟已关闭的文件流。
class SlowTarget extends MemoryTarget {
  private isOpen = false;
  private slow = 5;
  override async open(offset: number) {
    await super.open(offset);
    this.isOpen = true;
  }
  override async write(chunk: Uint8Array) {
    if (this.slow > 0) {
      this.slow--;
      await new Promise((r) => setTimeout(r, 800));
    }
    if (this.isOpen) await super.write(chunk);
  }
  override async close() {
    this.isOpen = false;
    await super.close();
  }
}

test("离开 Portal 时取消进行中的下载并中止写入目标", async () => {
  const { c, fs } = setup();
  const host = new FakeHost(c);
  host.files.set("/e.bin", sample(300_000));
  const t = new Transfers(fs);
  const target = new MemoryTarget();
  let aborted = 0;
  target.abort = async () => {
    aborted++;
  };
  t.download([{ path: "/e.bin", name: "e.bin", archive: false, target }]);
  await waitFor(t, 1, "running");
  c.dispose();
  expect(t.getSnapshot()[0]?.status).toBe("cancelled");
  // 等在途的写入结束后才中止目标。
  for (let i = 0; i < 100 && !aborted; i++)
    await new Promise((r) => setTimeout(r, 5));
  expect(aborted).toBe(1);
  expect(fs.isUsable()).toBe(false);
});

test("上传期间本地文件变短：报错，不空转", async () => {
  const { c, fs } = setup();
  new FakeHost(c);
  const t = new Transfers(fs);
  const file = {
    name: "s.bin",
    size: 1000,
    slice: () => new Blob([]),
  } as unknown as File;
  t.upload([{ file, path: "/s.bin" }]);
  await waitFor(t, 1, "failed");
  expect(t.getSnapshot()[0]?.error).toBe(ErrorCode.IO);
});

test("批量删除按消息上限分批", () => {
  const paths = Array.from(
    { length: 500 },
    (_, i) => `/dir/${"x".repeat(40)}-${i}`,
  );
  const batches = deleteBatches(paths, 16 * 1024);
  expect(batches.length).toBeGreaterThan(1);
  expect(batches.flat()).toEqual(paths);
  for (const b of batches)
    expect(b.reduce((n, p) => n + p.length + 8, 0)).toBeLessThanOrEqual(
      16 * 1024,
    );
});

describe("readFile / saveFile", () => {
  test("读进内存：TransferFinished 先于最后的数据到达", async () => {
    const { c, fs } = setup();
    const host = new FakeHost(c);
    const data = new Uint8Array(20000).map((_, i) => i % 251);
    host.files.set("/a.bin", data);
    const r = await readFile(fs, "/a.bin", 1 << 20);
    expect(r.bytes).toEqual(data);
    expect(r.version.size).toBe(20000n);
    await expect(readFile(fs, "/a.bin", 100)).rejects.toBeInstanceOf(
      TooLargeError,
    );
  });

  test("保存：带 expected 时不设 overwrite，内容与哈希一致", async () => {
    const { c, fs } = setup();
    const host = new FakeHost(c);
    const data = new TextEncoder().encode("x".repeat(40000));
    await saveFile(fs, "/b.txt", data, {
      size: 3n,
      modifiedAtUnixMs: 7n,
    } as never);
    expect(host.files.get("/b.txt")).toEqual(data);
    expect(host.commits[0]).toEqual(await hashFile(new Blob([data])));
    expect(host.opens[0]).toMatchObject({
      overwrite: false,
      expected: { size: 3n },
    });
    await saveFile(fs, "/b.txt", new Uint8Array());
    expect(host.opens[1].overwrite).toBe(true);
    expect(host.files.get("/b.txt")).toEqual(new Uint8Array());
  });
});
