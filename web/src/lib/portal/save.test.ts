import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { pickTargets, streamTarget } from "./save";

// 等 MessagePort 消息送达（node 里跨端口投递是异步的）。
const settle = () => new Promise<void>((r) => setTimeout(r, 20));

// 记录一个 promise 是否已经结束，用来断言 write / close 还在等待。
function track<T>(p: Promise<T>) {
  const s = { done: false, error: null as unknown };
  p.then(
    () => (s.done = true),
    (e: unknown) => {
      s.done = true;
      s.error = e;
    },
  );
  return s;
}

// ===== File System Access =====

class FakeWritable {
  writes: Uint8Array[] = [];
  closed = false;
  aborted = false;
  truncated: number | null = null;
  position = 0;

  async write(b: Uint8Array) {
    if (this.closed || this.aborted) throw new TypeError("stream is closed");
    this.writes.push(b.slice());
  }
  async truncate(n: number) {
    this.truncated = n;
  }
  async seek(n: number) {
    this.position = n;
  }
  async close() {
    this.closed = true;
  }
  async abort() {
    this.aborted = true;
  }
}

class FakeHandle {
  streams: FakeWritable[] = [];
  options: { keepExistingData?: boolean }[] = [];
  // 覆盖磁盘上的文件大小（默认为已提交的字节数）。
  size: number | null = null;

  async getFile() {
    const committed = this.streams
      .filter((s) => s.closed)
      .flatMap((s) => s.writes)
      .reduce((n, b) => n + b.length, 0);
    return { size: this.size ?? committed };
  }

  async createWritable(o: { keepExistingData?: boolean }) {
    const w = new FakeWritable();
    this.streams.push(w);
    this.options.push(o);
    return w;
  }
}

async function fsaTarget() {
  const handle = new FakeHandle();
  vi.stubGlobal("showSaveFilePicker", async () => handle);
  const [target] = await pickTargets(["a.txt"]);
  return { target, handle };
}

describe("FsaTarget", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("取消时删掉续传留下的半截文件，但不删用户原有的文件", async () => {
    const a = await fsaTarget();
    const removed = vi.fn(async () => {});
    Object.assign(a.handle, { remove: removed });
    // 选了已有的文件来覆盖，还没提交过。
    a.handle.size = 100;
    await a.target.open(0, 3);
    await a.target.discard!();
    expect(removed).not.toHaveBeenCalled();
    // 中断过一次：已经提交了一部分。
    await a.target.open(0, 3);
    await a.target.write(new Uint8Array([1]));
    await a.target.close();
    await a.target.discard!();
    expect(removed).toHaveBeenCalledOnce();
  });

  // F-1：断线后先 close，排队的写入再到达时必须报错，不能静默成功让进度领先文件内容。
  it("close 之后 write 报错，不写进文件", async () => {
    const { target, handle } = await fsaTarget();
    await target.open(0, 3);
    await target.write(new Uint8Array([1, 2, 3]));
    await target.close();
    await expect(target.write(new Uint8Array([4]))).rejects.toThrow(
      "save target is closed",
    );
    expect(handle.streams[0].closed).toBe(true);
    expect(handle.streams[0].writes).toEqual([new Uint8Array([1, 2, 3])]);
  });

  // F-1
  it("abort 之后 write 报错", async () => {
    const { target, handle } = await fsaTarget();
    await target.open(0, null);
    await target.abort();
    await expect(target.write(new Uint8Array([1]))).rejects.toThrow(
      "save target is closed",
    );
    expect(handle.streams[0].aborted).toBe(true);
    expect(handle.streams[0].writes).toEqual([]);
  });

  // F-1
  it("还没 open 时 write 报错", async () => {
    const { target } = await fsaTarget();
    await expect(target.write(new Uint8Array([1]))).rejects.toThrow(
      "save target is closed",
    );
  });

  // F-1：续传先 close 再从已提交的位置 open，之后的写入接在后面。
  it("close 后从 offset 重新 open 可以继续写", async () => {
    const { target, handle } = await fsaTarget();
    await target.open(0, 6);
    await target.write(new Uint8Array([1, 2, 3]));
    await target.close();
    await target.open(3, 6);
    await target.write(new Uint8Array([4, 5, 6]));
    await target.close();
    expect(handle.options).toEqual([
      { keepExistingData: false },
      { keepExistingData: true },
    ]);
    const second = handle.streams[1];
    expect(second.truncated).toBe(3);
    expect(second.position).toBe(3);
    expect(second.writes).toEqual([new Uint8Array([4, 5, 6])]);
  });

  // H-1：truncate 会用零补齐缺的部分。
  it("本地文件比 offset 短时 open 报错，不补零", async () => {
    const { target, handle } = await fsaTarget();
    handle.size = 2;
    await expect(target.open(3, 6)).rejects.toThrow("shorter");
    expect(handle.streams).toEqual([]);
  });
});

// ===== Service Worker =====

type SwMessage = { type: string; chunk?: Uint8Array };

// 扮演 portal-sw.js：收下页面的端口，记录页面发来的消息。
class FakeServiceWorker {
  port: MessagePort | null = null;
  registration: Record<string, unknown> | null = null;
  received: SwMessage[] = [];
  closed = false;
  // 为 false 时不回 registered，模拟注册还没确认。
  autoRegister = true;

  postMessage(msg: Record<string, unknown>, transfer: MessagePort[]) {
    this.registration = msg;
    const port = transfer[0];
    this.port = port;
    port.addEventListener("message", (e: MessageEvent<SwMessage>) => {
      this.received.push(e.data);
    });
    port.addEventListener("close", () => (this.closed = true));
    port.start();
    if (this.autoRegister) this.registered();
  }

  registered() {
    this.port?.postMessage({ type: "registered" });
  }

  send(msg: SwMessage) {
    this.port?.postMessage(msg);
  }

  types() {
    return this.received.map((m) => m.type);
  }
}

// serviceWorker() 缓存注册结果；容器在各用例间共用，只换 controller。
const container = Object.assign(new EventTarget(), {
  controller: null as FakeServiceWorker | null,
  register: async () => ({}),
  ready: Promise.resolve({}),
});

let frames: { src: string; hidden: boolean; remove: () => void }[] = [];

function stubBrowser() {
  frames = [];
  vi.stubGlobal("navigator", { serviceWorker: container });
  vi.stubGlobal("window", { isSecureContext: true });
  vi.stubGlobal("document", {
    createElement: () => ({ src: "", hidden: false, remove() {} }),
    body: {
      appendChild: (f: (typeof frames)[number]) => frames.push(f),
    },
  });
}

async function swTarget(size: number | null = null) {
  const sw = new FakeServiceWorker();
  container.controller = sw;
  const target = streamTarget("a.bin");
  await target.open(0, size);
  return { target, sw };
}

describe("SwTarget", () => {
  beforeEach(stubBrowser);
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    container.controller = null;
  });

  it("注册后用隐藏 iframe 打开下载地址", async () => {
    const { sw } = await swTarget(10);
    expect(sw.registration).toMatchObject({
      type: "portal-download",
      name: "a.bin",
      size: 10,
    });
    expect(frames).toHaveLength(1);
    expect(frames[0].hidden).toBe(true);
    expect(frames[0].src).toBe(`/__portal-dl/${String(sw.registration?.id)}`);
  });

  it("按 pull 逐块发送，没有 pull 时不发", async () => {
    const { target, sw } = await swTarget();
    await target.write(new Uint8Array([1, 2]));
    await target.write(new Uint8Array([3]));
    await settle();
    expect(sw.received).toEqual([]);
    sw.send({ type: "pull" });
    await settle();
    // 排队的小块合并成一块。
    expect(sw.received).toHaveLength(1);
    expect(sw.received[0].type).toBe("chunk");
    expect(new Uint8Array(sw.received[0].chunk!)).toEqual(
      new Uint8Array([1, 2, 3]),
    );
  });

  // F-3：浏览器不来取时，超过高水位的 write 要等待，不能把整个文件堆进内存。
  it("排队超过高水位时 write 等到被拉走", async () => {
    const { target, sw } = await swTarget();
    await target.write(new Uint8Array(1 << 20));
    const big = track(target.write(new Uint8Array(8 << 20)));
    await settle();
    expect(big.done).toBe(false);
    sw.send({ type: "pull" });
    await settle();
    // 一次 pull 只拉走第一块 1 MiB，剩下 8 MiB 不超过高水位，放行。
    expect(big.done).toBe(true);
    expect(big.error).toBeNull();
    expect(sw.received.map((m) => m.chunk!.byteLength)).toEqual([1 << 20]);
  });

  // F-3
  it("单块超过高水位时 write 等到这一块被拉走", async () => {
    const { target, sw } = await swTarget();
    const big = track(target.write(new Uint8Array((8 << 20) + 1)));
    await settle();
    expect(big.done).toBe(false);
    sw.send({ type: "pull" });
    await settle();
    expect(big.done).toBe(true);
    expect(sw.received[0].chunk!.byteLength).toBe((8 << 20) + 1);
  });

  // F-3：close 要等最后一块交出去、end 发出之后才算完成，否则界面提前显示完成。
  it("close 等到 end 发出才结束", async () => {
    const { target, sw } = await swTarget();
    await target.write(new Uint8Array([1, 2, 3]));
    const closing = track(target.close());
    await settle();
    expect(closing.done).toBe(false);
    sw.send({ type: "pull" });
    await settle();
    expect(sw.types()).toEqual(["chunk"]);
    expect(closing.done).toBe(false);
    sw.send({ type: "pull" });
    await settle();
    expect(sw.types()).toEqual(["chunk", "end"]);
    expect(closing.done).toBe(true);
    expect(closing.error).toBeNull();
    // 完成后关闭端口。
    expect(sw.closed).toBe(true);
  });

  // F-3
  it("已有等待中的 pull 时 close 立即发 end", async () => {
    const { target, sw } = await swTarget();
    sw.send({ type: "pull" });
    await settle();
    await target.close();
    await settle();
    expect(sw.types()).toEqual(["end"]);
  });

  // F-3：用户在浏览器里取消下载后，write 必须报错让 Host 停止发送，并释放端口。
  it("收到 cancel 后 write 与 close 报错并关闭端口", async () => {
    const { target, sw } = await swTarget();
    sw.send({ type: "cancel" });
    await settle();
    await expect(target.write(new Uint8Array([1]))).rejects.toThrow(
      "download cancelled in the browser",
    );
    await expect(target.close()).rejects.toThrow(
      "download cancelled in the browser",
    );
    expect(sw.closed).toBe(true);
  });

  // F-3
  it("cancel 唤醒因背压等待的 write 并让它报错", async () => {
    const { target, sw } = await swTarget();
    const big = track(target.write(new Uint8Array((8 << 20) + 1)));
    await settle();
    expect(big.done).toBe(false);
    sw.send({ type: "cancel" });
    await settle();
    expect(big.done).toBe(true);
    expect(String(big.error)).toContain("download cancelled in the browser");
  });

  // F-3
  it("cancel 让等待 end 的 close 报错", async () => {
    const { target, sw } = await swTarget();
    await target.write(new Uint8Array([1]));
    const closing = track(target.close());
    sw.send({ type: "cancel" });
    await settle();
    expect(closing.done).toBe(true);
    expect(String(closing.error)).toContain(
      "download cancelled in the browser",
    );
  });

  // F-3：页面中止要通知 Service Worker，否则它的下一次 pull 会永远等下去。
  it("abort 通知 Service Worker 并关闭端口，之后 write 报错", async () => {
    const { target, sw } = await swTarget();
    await target.abort();
    await settle();
    expect(sw.types()).toEqual(["abort"]);
    expect(sw.closed).toBe(true);
    await expect(target.write(new Uint8Array([1]))).rejects.toThrow(
      "download aborted",
    );
    // 可重复调用，不会再发一次。
    await target.abort();
    await settle();
    expect(sw.types()).toEqual(["abort"]);
  });

  // F-3：注册还没确认时中止：open 立刻失败，不打开下载，Service Worker 收到 abort。
  it("注册期间 abort：open 立刻失败，不打开 iframe", async () => {
    const sw = new FakeServiceWorker();
    sw.autoRegister = false;
    container.controller = sw;
    const target = streamTarget("a.bin");
    const opening = target.open(0, null);
    await settle();
    await target.abort();
    await expect(opening).rejects.toThrow("download aborted");
    // 迟到的注册确认不再打开下载。
    sw.registered();
    await settle();
    await target.abort();
    await settle();
    expect(sw.types()).toEqual(["abort"]);
    expect(sw.closed).toBe(true);
    expect(frames).toHaveLength(0);
  });

  // 还没打开就写入：报错，不能悄悄丢数据。
  it("open 之前 write / close 失败", async () => {
    container.controller = new FakeServiceWorker();
    const target = streamTarget("a.bin");
    await expect(target.write(new Uint8Array(1))).rejects.toThrow();
    await expect(target.close()).rejects.toThrow();
  });

  // F-3：iframe 打开后浏览器迟迟不来取，不能让 write / close 一直等着。
  it("迟迟没有第一次 pull 时放弃下载", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const sw = new FakeServiceWorker();
    container.controller = sw;
    const target = streamTarget("a.bin");
    const opening = target.open(0, null);
    // 注册确认经 MessagePort 送达，不受假定时器影响。
    for (let i = 0; i < 50 && !frames.length; i++)
      await new Promise((r) => setImmediate(r));
    await opening;
    const big = track(target.write(new Uint8Array((8 << 20) + 1)));
    vi.advanceTimersByTime(15_000);
    await Promise.resolve();
    await Promise.resolve();
    expect(big.done).toBe(true);
    expect(String(big.error)).toContain("download did not start");
    await expect(target.close()).rejects.toThrow("download did not start");
  });

  it("第一次 pull 之后不再触发启动超时", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    const sw = new FakeServiceWorker();
    container.controller = sw;
    const target = streamTarget("a.bin");
    const opening = target.open(0, null);
    for (let i = 0; i < 50 && !frames.length; i++)
      await new Promise((r) => setImmediate(r));
    await opening;
    await target.write(new Uint8Array([1]));
    sw.send({ type: "pull" });
    for (let i = 0; i < 50 && !sw.received.length; i++)
      await new Promise((r) => setImmediate(r));
    expect(sw.types()).toEqual(["chunk"]);
    vi.advanceTimersByTime(15_000);
    await expect(target.write(new Uint8Array([2]))).resolves.toBeUndefined();
  });
});

describe("多个文件存进所选目录", () => {
  afterEach(() => vi.unstubAllGlobals());

  // M-27
  it("目录里已有同名的文件或文件夹时改名，不覆盖", async () => {
    const files = new Set(["a.txt", "a (1).txt"]);
    const created: string[] = [];
    const dir = {
      getFileHandle: async (n: string, o?: { create?: boolean }) => {
        if (n === "docs.zip")
          throw new DOMException("is a directory", "TypeMismatchError");
        if (o?.create) created.push(n);
        else if (!files.has(n))
          throw new DOMException("not found", "NotFoundError");
        return new FakeHandle();
      },
    };
    vi.stubGlobal("showDirectoryPicker", async () => dir);
    const targets = await pickTargets(["a.txt", "b.txt", "docs.zip"]);
    expect(targets).toHaveLength(3);
    expect(created).toEqual(["a (2).txt", "b.txt", "docs (1).zip"]);
  });
});
