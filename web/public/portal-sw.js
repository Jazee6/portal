// 下载用的 Service Worker（不支持 File System Access API 的浏览器）：
// 页面经 MessagePort 注册一次下载，然后让隐藏的 iframe 打开 /__portal-dl/<id>，
// 这里返回一个按需向页面拉取数据的流式响应，浏览器把它当作普通下载保存到磁盘。
const PREFIX = "/__portal-dl/";
const pending = new Map();

self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => e.waitUntil(self.clients.claim()));

self.addEventListener("message", (e) => {
  const d = e.data;
  if (!d || d.type !== "portal-download" || !e.ports[0]) return;
  if (typeof d.id !== "string") return;
  const size = Number.isSafeInteger(d.size) && d.size >= 0 ? d.size : undefined;
  const port = e.ports[0];
  // 端口一注册就开始收消息：abort / end 可能在 fetch 之前或两次 pull 之间到达，先排队。
  const dl = {
    port,
    name: String(d.name),
    size,
    queue: [],
    waiting: null,
    started: false,
  };
  port.addEventListener("message", (m) => {
    const msg = m.data;
    if (!dl.started && msg?.type === "abort") {
      pending.delete(d.id);
      port.close();
      return;
    }
    const w = dl.waiting;
    dl.waiting = null;
    if (w) w(msg);
    else dl.queue.push(msg);
  });
  port.start();
  pending.set(d.id, dl);
  // 一分钟内没有被打开就作废。
  setTimeout(() => {
    if (pending.get(d.id) !== dl) return;
    pending.delete(d.id);
    port.close();
  }, 60_000);
  port.postMessage({ type: "registered" });
});

// RFC 5987：encodeURIComponent 之外还要转义 ! ' ( ) *。
function encodeRfc5987(s) {
  return encodeURIComponent(s).replace(
    /[!'()*]/g,
    (c) => "%" + c.charCodeAt(0).toString(16).toUpperCase(),
  );
}

self.addEventListener("fetch", (e) => {
  const url = new URL(e.request.url);
  if (url.origin !== self.location.origin || !url.pathname.startsWith(PREFIX))
    return;
  // HEAD、预取之类不能消耗一次性的下载。
  if (e.request.method !== "GET") {
    e.respondWith(new Response("Method not allowed", { status: 405 }));
    return;
  }
  const id = url.pathname.slice(PREFIX.length);
  const d = pending.get(id);
  if (!d) {
    e.respondWith(new Response("Not found", { status: 404 }));
    return;
  }
  pending.delete(id);
  d.started = true;
  const { port } = d;
  const next = () =>
    d.queue.length
      ? Promise.resolve(d.queue.shift())
      : new Promise((resolve) => {
          d.waiting = resolve;
        });
  const stream = new ReadableStream(
    {
      async pull(controller) {
        port.postMessage({ type: "pull" });
        const msg = await next();
        if (msg?.type === "chunk") {
          controller.enqueue(msg.chunk);
        } else if (msg?.type === "end") {
          controller.close();
          port.close();
        } else {
          controller.error(new Error("download aborted"));
          port.close();
        }
      },
      cancel() {
        port.postMessage({ type: "cancel" });
        port.close();
      },
    },
    { highWaterMark: 1 },
  );
  const headers = {
    "Content-Type": "application/octet-stream",
    "Content-Disposition": `attachment; filename*=UTF-8''${encodeRfc5987(d.name)}`,
    "Cache-Control": "no-store",
    "X-Content-Type-Options": "nosniff",
    "Content-Security-Policy": "default-src 'none'; sandbox",
  };
  if (d.size !== undefined) headers["Content-Length"] = String(d.size);
  e.respondWith(new Response(stream, { headers }));
});
