// 下载的写入目标：
// - File System Access API（Chromium）：流式写盘，可以从已写入的位置续传。
// - Service Worker：把数据流作为一个带 Content-Disposition 的响应交给浏览器下载，不可续传。
// - Blob：浏览器不支持 Service Worker 时的兜底，整个文件先放在内存里。

export interface SaveTarget {
  readonly resumable: boolean;
  // 从 offset 开始写（offset 为 0 时清空已有内容）。
  open(offset: number, size: number | null): Promise<void>;
  write(chunk: Uint8Array): Promise<void>;
  // 提交已写入的内容。File System Access 的中断续传也先 close 再 open。
  close(): Promise<void>;
  abort(): Promise<void>;
}

interface FsaWindow {
  showSaveFilePicker(o?: {
    suggestedName?: string;
  }): Promise<FileSystemFileHandle>;
  showDirectoryPicker(o?: {
    mode?: "read" | "readwrite";
  }): Promise<FileSystemDirectoryHandle>;
}

export function supportsFsa(): boolean {
  return (
    typeof (globalThis as Partial<FsaWindow>).showSaveFilePicker === "function"
  );
}

// 用户取消了选择。
export function isAbort(e: unknown): boolean {
  return e instanceof DOMException && e.name === "AbortError";
}

// 必须在用户手势里同步调用（第一个 await 之前）。一个文件弹保存对话框，多个文件选一个目录。
export async function pickTargets(names: string[]): Promise<SaveTarget[]> {
  const w = globalThis as unknown as FsaWindow;
  if (names.length === 1) {
    return [
      new FsaTarget(await w.showSaveFilePicker({ suggestedName: names[0] })),
    ];
  }
  const dir = await w.showDirectoryPicker({ mode: "readwrite" });
  return Promise.all(
    names.map(
      async (n) => new FsaTarget(await dir.getFileHandle(n, { create: true })),
    ),
  );
}

class FsaTarget implements SaveTarget {
  readonly resumable = true;
  private w: FileSystemWritableFileStream | null = null;

  constructor(private readonly handle: FileSystemFileHandle) {}

  async open(offset: number) {
    const w = await this.handle.createWritable({
      keepExistingData: offset > 0,
    });
    if (offset > 0) {
      await w.truncate(offset);
      await w.seek(offset);
    }
    this.w = w;
  }

  async write(chunk: Uint8Array) {
    // 已提交或已中止：不能当作写入成功，否则进度领先文件内容，续传会留下空洞。
    if (!this.w) throw new Error("save target is closed");
    await this.w.write(chunk as Uint8Array<ArrayBuffer>);
  }

  async close() {
    const w = this.w;
    this.w = null;
    await w?.close();
  }

  async abort() {
    const w = this.w;
    this.w = null;
    await w?.abort().catch(() => {});
  }
}

// ===== Service Worker =====

const SW_URL = "/portal-sw.js";
// 不能用 /dl/*：那是 Beacon Worker 提供二进制下载的路径。
const SW_PREFIX = "/__portal-dl/";

let swReady: Promise<ServiceWorker | null> | null = null;

// 注册并等待 Service Worker 接管本页；不可用时为 null。
function serviceWorker(): Promise<ServiceWorker | null> {
  swReady ??= (async () => {
    const sw = navigator.serviceWorker;
    if (!sw || !window.isSecureContext) return null;
    try {
      await sw.register(SW_URL, { scope: "/" });
      await sw.ready;
      if (!sw.controller) {
        // clients.claim() 之后才会接管已打开的页面。
        await new Promise<void>((resolve) => {
          const t = setTimeout(resolve, 3000);
          sw.addEventListener(
            "controllerchange",
            () => {
              clearTimeout(t);
              resolve();
            },
            { once: true },
          );
        });
      }
      return sw.controller;
    } catch {
      return null;
    }
  })();
  return swReady;
}

export function streamTarget(name: string): SaveTarget {
  return new StreamTarget(name);
}

// 先尝试 Service Worker，不可用时退回 Blob。
class StreamTarget implements SaveTarget {
  readonly resumable = false;
  private impl: SaveTarget | null = null;

  constructor(private readonly name: string) {}

  async open(offset: number, size: number | null) {
    const sw = await serviceWorker();
    this.impl = sw ? new SwTarget(sw, this.name) : new BlobTarget(this.name);
    await this.impl.open(offset, size);
  }

  write(chunk: Uint8Array) {
    return this.impl?.write(chunk) ?? Promise.resolve();
  }

  close() {
    return this.impl?.close() ?? Promise.resolve();
  }

  abort() {
    return this.impl?.abort() ?? Promise.resolve();
  }
}

// 页面按 Service Worker 的 pull 逐块发送，Service Worker 里只缓存一块。
class SwTarget implements SaveTarget {
  readonly resumable = false;
  private port: MessagePort | null = null;
  private queue: Uint8Array[] = [];
  private queued = 0;
  private pulls = 0;
  private ended = false;
  private frame: HTMLIFrameElement | null = null;

  constructor(
    private readonly sw: ServiceWorker,
    private readonly name: string,
  ) {}

  async open(_offset: number, size: number | null) {
    const ch = new MessageChannel();
    this.port = ch.port1;
    const id = crypto.randomUUID();
    const registered = new Promise<void>((resolve) => {
      ch.port1.addEventListener(
        "message",
        (e: MessageEvent<{ type: string }>) => {
          if (e.data.type === "registered") resolve();
          else if (e.data.type === "pull") {
            this.pulls++;
            this.flush();
          } else if (e.data.type === "cancel") {
            // 用户在浏览器的下载列表里取消了：之后的数据丢弃。
            this.ended = true;
            this.queue = [];
          }
        },
      );
      ch.port1.start();
    });
    this.sw.postMessage(
      { type: "portal-download", id, name: this.name, size },
      [ch.port2],
    );
    await registered;
    const frame = document.createElement("iframe");
    frame.hidden = true;
    frame.src = SW_PREFIX + id;
    document.body.appendChild(frame);
    this.frame = frame;
  }

  private flush() {
    while (this.pulls > 0 && this.queue.length) {
      // 合并成不超过 1 MiB 的块，减少消息数。
      let n = 0;
      let i = 0;
      while (
        i < this.queue.length &&
        (i === 0 || n + this.queue[i].length <= 1 << 20)
      ) {
        n += this.queue[i].length;
        i++;
      }
      const parts = this.queue.splice(0, i);
      const chunk = new Uint8Array(n);
      let o = 0;
      for (const p of parts) {
        chunk.set(p, o);
        o += p.length;
      }
      this.queued -= n;
      this.pulls--;
      this.port?.postMessage({ type: "chunk", chunk }, [chunk.buffer]);
    }
    if (this.ended && !this.queue.length && this.pulls > 0) {
      this.port?.postMessage({ type: "end" });
      this.cleanup();
    }
  }

  async write(chunk: Uint8Array) {
    if (this.ended) return;
    this.queue.push(chunk);
    this.queued += chunk.length;
    this.flush();
  }

  async close() {
    this.ended = true;
    this.flush();
  }

  async abort() {
    this.queue = [];
    this.port?.postMessage({ type: "abort" });
    this.cleanup();
  }

  private cleanup() {
    const frame = this.frame;
    this.frame = null;
    this.port = null;
    // 下载开始之后再移除 iframe。
    if (frame) setTimeout(() => frame.remove(), 60_000);
  }
}

class BlobTarget implements SaveTarget {
  readonly resumable = false;
  private parts: Uint8Array<ArrayBuffer>[] = [];

  constructor(private readonly name: string) {}

  async open() {
    this.parts = [];
  }

  async write(chunk: Uint8Array) {
    this.parts.push(chunk as Uint8Array<ArrayBuffer>);
  }

  async close() {
    const url = URL.createObjectURL(new Blob(this.parts));
    this.parts = [];
    const a = document.createElement("a");
    a.href = url;
    a.download = this.name;
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 60_000);
  }

  async abort() {
    this.parts = [];
  }
}
