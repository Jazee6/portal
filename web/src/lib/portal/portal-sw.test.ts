import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import vm from "node:vm";
import { describe, expect, it } from "vitest";

const ORIGIN = "https://portal.example";
const source = readFileSync(
  fileURLToPath(new URL("../../../public/portal-sw.js", import.meta.url)),
  "utf8",
);

// 等 MessagePort 消息送达（node 里跨端口投递是异步的）。
const settle = () => new Promise<void>((r) => setTimeout(r, 20));

type Handler = (e: unknown) => void;
type Msg = { type: string; chunk?: Uint8Array };

// 在独立的 vm 上下文里运行 portal-sw.js，self 只收集事件处理器。
// 一分钟作废的定时器不真的排期，只记下来。
function loadSw() {
  const handlers: Record<string, Handler> = {};
  const timers: (() => void)[] = [];
  const self = {
    location: { origin: ORIGIN },
    addEventListener: (type: string, fn: Handler) => (handlers[type] = fn),
    skipWaiting: () => {},
    clients: { claim: async () => {} },
  };
  vm.runInNewContext(source, {
    self,
    URL,
    Response,
    ReadableStream,
    setTimeout: (fn: () => void) => timers.push(fn),
  });

  // 页面一侧：注册一次下载，返回页面的端口与收到的消息。
  async function register(id: string, name = "a.bin", size: unknown = null) {
    const ch = new MessageChannel();
    const page = ch.port1;
    const received: Msg[] = [];
    let closed = false;
    page.addEventListener("message", (e: MessageEvent<Msg>) =>
      received.push(e.data),
    );
    page.addEventListener("close", () => (closed = true));
    page.start();
    handlers.message({
      data: { type: "portal-download", id, name, size },
      ports: [ch.port2],
    });
    await settle();
    return {
      // MessagePort.postMessage 没有 targetOrigin 参数，这条规则只适用于 window。
      // oxlint-disable-next-line unicorn/require-post-message-target-origin
      send: (msg: Msg) => page.postMessage(msg),
      received,
      types: () => received.map((m) => m.type),
      isClosed: () => closed,
    };
  }

  // 浏览器一侧：发起请求，返回 respondWith 交出的响应；不处理时为 null。
  async function request(path: string, method = "GET") {
    let res: Response | null = null;
    handlers.fetch({
      request: { url: ORIGIN + path, method },
      respondWith: (r: Response) => (res = r),
    });
    return res as Response | null;
  }

  return { handlers, timers, register, request };
}

describe("portal-sw.js", () => {
  it("注册后回 registered，按 pull 拉取数据直到 end", async () => {
    const sw = loadSw();
    const dl = await sw.register("x");
    expect(dl.types()).toEqual(["registered"]);
    const res = await sw.request("/__portal-dl/x");
    expect(res?.status).toBe(200);
    const reader = res!.body!.getReader();
    await settle();
    expect(dl.types()).toEqual(["registered", "pull"]);
    dl.send({ type: "chunk", chunk: new Uint8Array([1, 2]) });
    expect((await reader.read()).value).toEqual(new Uint8Array([1, 2]));
    await settle();
    dl.send({ type: "end" });
    expect((await reader.read()).done).toBe(true);
  });

  // F-3：页面在 fetch 之前中止，不能留下一个永远等数据的下载。
  it("fetch 之前到达的 abort 作废这次下载", async () => {
    const sw = loadSw();
    const dl = await sw.register("x");
    dl.send({ type: "abort" });
    await settle();
    expect(dl.isClosed()).toBe(true);
    const res = await sw.request("/__portal-dl/x");
    expect(res?.status).toBe(404);
  });

  // F-3：pull 之前就到达的消息要排队，不能因为没有人在等而丢掉。
  it("fetch 之前到达的 chunk 与 end 不丢失", async () => {
    const sw = loadSw();
    const dl = await sw.register("x");
    dl.send({ type: "chunk", chunk: new Uint8Array([7, 8, 9]) });
    dl.send({ type: "end" });
    await settle();
    const res = await sw.request("/__portal-dl/x");
    expect(new Uint8Array(await res!.arrayBuffer())).toEqual(
      new Uint8Array([7, 8, 9]),
    );
  });

  // F-3
  it("两次 pull 之间到达的 abort 不丢失，流以错误结束", async () => {
    const sw = loadSw();
    const dl = await sw.register("x");
    const res = await sw.request("/__portal-dl/x");
    const reader = res!.body!.getReader();
    await settle();
    // 回应第一次 pull；流缓冲已满，暂时不会再 pull。
    dl.send({ type: "chunk", chunk: new Uint8Array([1]) });
    await settle();
    dl.send({ type: "abort" });
    await settle();
    expect((await reader.read()).value).toEqual(new Uint8Array([1]));
    await expect(reader.read()).rejects.toThrow("download aborted");
    await settle();
    expect(dl.isClosed()).toBe(true);
  });

  // F-3：浏览器下载列表里取消时通知页面。
  it("响应流被取消时向页面发 cancel 并关闭端口", async () => {
    const sw = loadSw();
    const dl = await sw.register("x");
    const res = await sw.request("/__portal-dl/x");
    await res!.body!.cancel();
    await settle();
    expect(dl.types()).toContain("cancel");
    expect(dl.isClosed()).toBe(true);
  });

  // F-3：HEAD、预取不能消耗一次性的下载。
  it.each(["HEAD", "POST"])("%s 请求返回 405 且不消耗下载", async (method) => {
    const sw = loadSw();
    await sw.register("x");
    const res = await sw.request("/__portal-dl/x", method);
    expect(res?.status).toBe(405);
    expect((await sw.request("/__portal-dl/x"))?.status).toBe(200);
  });

  it("同一个下载只能打开一次", async () => {
    const sw = loadSw();
    await sw.register("x");
    expect((await sw.request("/__portal-dl/x"))?.status).toBe(200);
    expect((await sw.request("/__portal-dl/x"))?.status).toBe(404);
  });

  it("前缀之外的请求不接管", async () => {
    const sw = loadSw();
    await sw.register("x");
    expect(await sw.request("/dl/x")).toBeNull();
    expect(await sw.request("/")).toBeNull();
  });

  it("一分钟内没有打开就作废", async () => {
    const sw = loadSw();
    const dl = await sw.register("x");
    for (const t of sw.timers) t();
    await settle();
    expect(dl.isClosed()).toBe(true);
    expect((await sw.request("/__portal-dl/x"))?.status).toBe(404);
  });

  it("忽略格式不对的注册消息", async () => {
    const sw = loadSw();
    const ch = new MessageChannel();
    const got: unknown[] = [];
    ch.port1.addEventListener("message", (e) => got.push(e.data));
    ch.port1.start();
    sw.handlers.message({
      data: { type: "portal-download", id: 1, name: "a" },
      ports: [ch.port2],
    });
    sw.handlers.message({
      data: { type: "portal-download", id: "y" },
      ports: [],
    });
    await settle();
    expect(got).toEqual([]);
    expect((await sw.request("/__portal-dl/1"))?.status).toBe(404);
    expect((await sw.request("/__portal-dl/y"))?.status).toBe(404);
    ch.port1.close();
  });

  // F-3：size 不是非负安全整数时不写 Content-Length，免得浏览器按错误长度截断。
  it.each([-1, 1.5, "10", Number.NaN, 2 ** 53, null])(
    "非法 size %s 不设 Content-Length",
    async (size) => {
      const sw = loadSw();
      await sw.register("x", "a.bin", size);
      const res = await sw.request("/__portal-dl/x");
      expect(res?.status).toBe(200);
      expect(res?.headers.get("Content-Length")).toBeNull();
    },
  );

  it.each([0, 10])("合法 size %s 设 Content-Length", async (size) => {
    const sw = loadSw();
    await sw.register("x", "a.bin", size);
    const res = await sw.request("/__portal-dl/x");
    expect(res?.headers.get("Content-Length")).toBe(String(size));
  });

  // F-3：同源响应不能被当作 HTML 渲染执行。
  it("响应头含 nosniff、sandbox CSP 与 no-store", async () => {
    const sw = loadSw();
    await sw.register("x");
    const h = (await sw.request("/__portal-dl/x"))!.headers;
    expect(h.get("Content-Type")).toBe("application/octet-stream");
    expect(h.get("X-Content-Type-Options")).toBe("nosniff");
    expect(h.get("Content-Security-Policy")).toBe(
      "default-src 'none'; sandbox",
    );
    expect(h.get("Cache-Control")).toBe("no-store");
  });

  // F-3：RFC 5987 的 attr-char 不含 ! ' ( ) *，要百分号编码。
  it("Content-Disposition 按 RFC 5987 编码文件名", async () => {
    const sw = loadSw();
    await sw.register("x", "a!'()*b 报告.txt");
    const h = (await sw.request("/__portal-dl/x"))!.headers;
    expect(h.get("Content-Disposition")).toBe(
      "attachment; filename*=UTF-8''a%21%27%28%29%2Ab%20%E6%8A%A5%E5%91%8A.txt",
    );
  });
});
