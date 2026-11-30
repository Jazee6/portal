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
  const port = e.ports[0];
  pending.set(d.id, { port, name: String(d.name), size: d.size });
  // 一分钟内没有被打开就作废。
  setTimeout(() => pending.delete(d.id), 60_000);
  port.postMessage({ type: "registered" });
});

self.addEventListener("fetch", (e) => {
  const url = new URL(e.request.url);
  if (url.origin !== self.location.origin || !url.pathname.startsWith(PREFIX))
    return;
  const id = url.pathname.slice(PREFIX.length);
  const d = pending.get(id);
  if (!d) {
    e.respondWith(new Response("Not found", { status: 404 }));
    return;
  }
  pending.delete(id);
  const { port } = d;
  let waiting = null;
  port.addEventListener("message", (m) => {
    const w = waiting;
    waiting = null;
    w?.(m.data);
  });
  port.start();
  const stream = new ReadableStream(
    {
      pull(controller) {
        return new Promise((resolve) => {
          waiting = (msg) => {
            if (msg.type === "chunk") controller.enqueue(msg.chunk);
            else if (msg.type === "end") controller.close();
            else controller.error(new Error("download aborted"));
            resolve();
          };
          port.postMessage({ type: "pull" });
        });
      },
      cancel() {
        port.postMessage({ type: "cancel" });
      },
    },
    { highWaterMark: 1 },
  );
  const headers = {
    "Content-Type": "application/octet-stream",
    "Content-Disposition": `attachment; filename*=UTF-8''${encodeURIComponent(d.name)}`,
    "Cache-Control": "no-store",
  };
  if (typeof d.size === "number") headers["Content-Length"] = String(d.size);
  e.respondWith(new Response(stream, { headers }));
});
