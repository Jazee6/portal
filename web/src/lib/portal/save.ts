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
  // 用户取消：中止，并删掉这次下载留下的文件。没有实现时等同 abort。
  discard?(): Promise<void>;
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
  const targets: SaveTarget[] = [];
  // 逐个探测并创建：所选目录里已有同名的文件或文件夹时改名，不覆盖。
  for (const n of await localNames(names, (x) => existsIn(dir, x)))
    targets.push(
      new FsaTarget(await dir.getFileHandle(n, { create: true }), () =>
        dir.removeEntry(n),
      ),
    );
  return targets;
}

async function existsIn(
  dir: FileSystemDirectoryHandle,
  name: string,
): Promise<boolean> {
  try {
    await dir.getFileHandle(name);
    return true;
  } catch (e) {
    const kind = e instanceof DOMException ? e.name : "";
    if (kind === "NotFoundError") return false;
    // 同名的是文件夹。
    if (kind === "TypeMismatchError") return true;
    throw e;
  }
}

// localNames 把 Host 上的名字换成本机能用的文件名（去掉 Windows 不允许的字符），
// 重名的加上 " (1)"：目录 foo 打包成 foo.zip 时，和同时选中的文件 foo.zip 不能写进同一个文件。
// exists 报告本机目录里是否已有这个名字，有的也要避开。
export async function localNames(
  names: string[],
  exists: (name: string) => Promise<boolean>,
): Promise<string[]> {
  const used = new Set<string>();
  const out: string[] = [];
  for (const raw of names) {
    // oxlint-disable-next-line no-control-regex -- 控制字符正是要替换掉的
    let n = raw.replace(/[\\/:*?"<>|\x00-\x1f]/g, "_").replace(/[. ]+$/, "");
    if (!n) n = "_";
    const dot = n.lastIndexOf(".");
    const [stem, ext] = dot > 0 ? [n.slice(0, dot), n.slice(dot)] : [n, ""];
    for (let i = 1; used.has(n.toLowerCase()) || (await exists(n)); i++)
      n = `${stem} (${i})${ext}`;
    used.add(n.toLowerCase());
    out.push(n);
  }
  return out;
}

// FileSystemHandle.remove() 只有 Chromium 有，lib.dom 里没有。
type Removable = FileSystemFileHandle & { remove?(): Promise<void> };

class FsaTarget implements SaveTarget {
  readonly resumable = true;
  private w: FileSystemWritableFileStream | null = null;
  // 提交过内容（中断续传）：原来的文件已经被替换成半截的内容。
  private committed = false;

  constructor(
    private readonly handle: FileSystemFileHandle,
    // 不提供时文件是在保存对话框里选的，可能是用户已有的文件。
    private readonly remove?: () => Promise<void>,
  ) {}

  async discard() {
    await this.abort();
    try {
      // 用户选了已有的文件来覆盖、又还没提交过：原来的内容还在，不能删。
      if (
        !this.remove &&
        !this.committed &&
        (await this.handle.getFile()).size > 0
      )
        return;
      if (this.remove) await this.remove();
      else await (this.handle as Removable).remove?.();
    } catch {
      // 已经删掉了，或浏览器不允许。
    }
  }

  async open(offset: number) {
    // truncate 会用零补齐：文件比 offset 短时不能续写。
    if (offset > 0 && (await this.handle.getFile()).size < offset)
      throw new Error("saved file is shorter than the resume offset");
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
    if (w) this.committed = true;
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

let swReady: Promise<boolean> | null = null;

// 注册并等待 Service Worker 接管本页；不可用时为 null。不缓存 ServiceWorker 对象：
// 部署新版 portal-sw.js 后旧实例会变成 redundant，每次都取当前的 controller。
async function serviceWorker(): Promise<ServiceWorker | null> {
  const sw = navigator.serviceWorker;
  if (!sw || !window.isSecureContext) return null;
  swReady ??= (async () => {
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
      return true;
    } catch {
      return false;
    }
  })();
  const ok = await swReady;
  const controller = ok ? sw.controller : null;
  // 失败或还没接管：下次再试。
  if (!controller) swReady = null;
  return controller;
}

export function streamTarget(name: string): SaveTarget {
  return new StreamTarget(name);
}

// 先尝试 Service Worker，不可用时退回 Blob。
class StreamTarget implements SaveTarget {
  readonly resumable = false;
  private impl: SaveTarget | null = null;
  private aborted = false;

  constructor(private readonly name: string) {}

  async open(offset: number, size: number | null) {
    const sw = await serviceWorker();
    if (this.aborted) throw new Error("save target aborted");
    if (sw) {
      const t = new SwTarget(sw, this.name);
      // 先记下：等 Service Worker 注册期间中止时，abort 要能传到它，免得注册完还打开下载。
      this.impl = t;
      try {
        await t.open(offset, size);
        return;
      } catch (e) {
        if (this.aborted) throw e;
        // Service Worker 没有应答（正在更新等）：退回 Blob。
        swReady = null;
      }
    }
    this.impl = new BlobTarget(this.name);
    await this.impl.open(offset, size);
  }

  write(chunk: Uint8Array) {
    if (!this.impl) return Promise.reject(new Error("save target is not open"));
    return this.impl.write(chunk);
  }

  close() {
    if (!this.impl) return Promise.reject(new Error("save target is not open"));
    return this.impl.close();
  }

  abort() {
    this.aborted = true;
    return this.impl?.abort() ?? Promise.resolve();
  }
}

// Service Worker 多久没确认注册就放弃。
const REGISTER_TIMEOUT_MS = 5000;
// 页面里最多压着这么多还没被浏览器拉走的数据，超过时 write 等待（背压）。
// 注意：DataChannel 不能暂停接收，这里阻塞 write 只是不再往 Service Worker 队列里堆，
// 收到的数据仍在 runDownload 的写入链上排队；真正的背压要 Host 侧流控。
const SW_HIGH_WATER = 8 << 20;
// iframe 打开后多久还没有第一次 pull 就放弃。
const START_TIMEOUT_MS = 15_000;

// 页面按 Service Worker 的 pull 逐块发送，Service Worker 里只缓存一块。
class SwTarget implements SaveTarget {
  readonly resumable = false;
  private port: MessagePort | null = null;
  private queue: Uint8Array[] = [];
  private queued = 0;
  private pulls = 0;
  private ended = false;
  // 用户在浏览器的下载列表里取消了，或页面中止了。
  private stopped: Error | null = null;
  private frame: HTMLIFrameElement | null = null;
  private drained: (() => void)[] = [];
  private finished: { resolve: () => void; reject: (e: Error) => void } | null =
    null;
  private startTimer: ReturnType<typeof setTimeout> | undefined;
  // 等注册确认期间中止时，让 open 立刻失败。
  private cancelOpen: ((e: Error) => void) | null = null;

  constructor(
    private readonly sw: ServiceWorker,
    private readonly name: string,
  ) {}

  async open(_offset: number, size: number | null) {
    const ch = new MessageChannel();
    this.port = ch.port1;
    const id = crypto.randomUUID();
    const registered = new Promise<void>((resolve, reject) => {
      const t = setTimeout(() => {
        ch.port1.close();
        reject(new Error("service worker did not respond"));
      }, REGISTER_TIMEOUT_MS);
      this.cancelOpen = (e) => {
        clearTimeout(t);
        reject(e);
      };
      ch.port1.addEventListener(
        "message",
        (e: MessageEvent<{ type: string }>) => {
          if (e.data.type === "registered") {
            clearTimeout(t);
            resolve();
          } else if (e.data.type === "pull") {
            clearTimeout(this.startTimer);
            this.pulls++;
            this.flush();
          } else if (e.data.type === "cancel") {
            this.stop(new Error("download cancelled in the browser"));
          }
        },
      );
      ch.port1.start();
    });
    this.sw.postMessage(
      { type: "portal-download", id, name: this.name, size },
      [ch.port2],
    );
    try {
      await registered;
    } finally {
      this.cancelOpen = null;
    }
    // 等注册期间已中止：不再打开下载。
    if (this.stopped) throw this.stopped;
    const frame = document.createElement("iframe");
    frame.hidden = true;
    frame.src = SW_PREFIX + id;
    document.body.appendChild(frame);
    this.frame = frame;
    // 浏览器迟迟不来取（Service Worker 换代、被拦截）：不能让 write / close 一直等着。
    this.startTimer = setTimeout(
      () => this.stop(new Error("download did not start")),
      START_TIMEOUT_MS,
    );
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
    if (this.queued <= SW_HIGH_WATER) this.release();
    if (this.ended && !this.queue.length && this.pulls > 0) {
      this.port?.postMessage({ type: "end" });
      this.cleanup();
      this.finished?.resolve();
    }
  }

  private release() {
    const d = this.drained;
    this.drained = [];
    for (const r of d) r();
  }

  private stop(e: Error) {
    clearTimeout(this.startTimer);
    if (this.stopped) return;
    this.stopped = e;
    this.cancelOpen?.(e);
    this.queue = [];
    this.queued = 0;
    this.release();
    this.finished?.reject(e);
    this.cleanup();
  }

  async write(chunk: Uint8Array) {
    if (this.stopped) throw this.stopped;
    this.queue.push(chunk);
    this.queued += chunk.length;
    this.flush();
    if (this.queued > SW_HIGH_WATER)
      await new Promise<void>((r) => this.drained.push(r));
    if (this.stopped) throw this.stopped;
  }

  // 等最后一块交给浏览器、end 发出之后才算完成。
  close() {
    if (this.stopped) return Promise.reject(this.stopped);
    this.ended = true;
    const done = new Promise<void>((resolve, reject) => {
      this.finished = { resolve, reject };
    });
    this.flush();
    return done;
  }

  async abort() {
    if (this.stopped) return;
    this.port?.postMessage({ type: "abort" });
    this.stop(new Error("download aborted"));
  }

  private cleanup() {
    const frame = this.frame;
    this.frame = null;
    this.port?.close();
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
