// Desktop 剪贴板：Full 打开 clipboard 通道，接收 Host 剪贴板的变化；Driver 把本地剪贴板发给 Host。
// 线上格式见 proto/portal/v1/clipboard.proto 与 docs/protocol.md §7。
//
// Host → 本地：页面有焦点时自动写入；写不进去（Safari 需要用户手势、页面在后台）时记为待写入，
// 页面重新获得焦点时再试，或由工具栏按钮写入。
// 本地 → Host：按粘贴快捷键时发送（见 InputSurface），或页面获得焦点时发现本地剪贴板比上次看到的变了才发送；
// 有待写入的 Host 内容时先写入本地、不发送，免得用本地的旧内容覆盖 Host 上刚复制的东西。
import {
  create,
  toBinary,
  fromBinary,
  type MessageInitShape,
} from "@bufbuild/protobuf";
import { AccessLevel, Capability, ErrorCode } from "@portal/proto/common";
import {
  ClipboardFrameSchema,
  type ClipboardFrame,
} from "@portal/proto/clipboard";
import type { PortalClient } from "./client";

export const MAX_CLIP = 16 << 20;
// 发送缓冲高于上水位时等它降到下水位。
const HIGH_WATER = 4 << 20;
const LOW_WATER = 1 << 20;
// data 帧的载荷上限（帧不超过 16 KiB）。
export const CLIP_CHUNK = (16 << 10) - 16;
const PNG_MAGIC = [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a];

export interface Clip {
  text: string;
  png: Uint8Array | null;
}

export function clipEmpty(c: Clip): boolean {
  return c.text === "" && !c.png?.length;
}

function fnv(bytes: Iterable<number>): string {
  let h = 0x811c9dc5;
  for (const b of bytes) h = Math.imul(h ^ b, 0x01000193);
  return (h >>> 0).toString(16);
}

// ClipKeys 用于判断两份内容是否相同。strong 是文本加图片字节的摘要；weak 是文本、图片尺寸与缩略图的摘要，
// 用于比较经过浏览器写入的内容：Chromium 写入图片时会重新编码（加 sRGB 等块），字节与原图不同。
// 文本统一换行符（Windows 上写入后读回可能变成 \r\n）。
export interface ClipKeys {
  strong: string;
  weak: string;
}

export async function clipKeys(
  c: Clip,
  thumb: (png: Uint8Array) => Promise<string> = pngThumb,
): Promise<ClipKeys> {
  const text = c.text.replaceAll("\r\n", "\n");
  if (!c.png?.length) return { strong: `t:${text}`, weak: `t:${text}` };
  const size = pngSize(c.png);
  const strong = `i:${c.png.length}:${fnv(c.png)}:${text}`;
  const t = await thumb(c.png);
  // 算不出缩略图时不能只按尺寸比：同分辨率的两张截图会被当成同一份。
  return {
    strong,
    weak: t ? `i:${size?.w}x${size?.h}:${t}:${text}` : strong,
  };
}

// pngSize 从 IHDR 读出图片尺寸。
export function pngSize(b: Uint8Array): { w: number; h: number } | null {
  if (b.length < 24 || !isPNG(b)) return null;
  const v = new DataView(b.buffer, b.byteOffset, b.byteLength);
  return { w: v.getUint32(16), h: v.getUint32(20) };
}

// pngThumb 把图片缩到 16×16、每个通道只取高 4 位后求摘要，对重新编码不敏感；浏览器不支持时返回空串。
async function pngThumb(png: Uint8Array): Promise<string> {
  if (
    typeof createImageBitmap === "undefined" ||
    typeof OffscreenCanvas === "undefined"
  )
    return "";
  let bmp: ImageBitmap | null = null;
  try {
    bmp = await createImageBitmap(
      new Blob([png as Uint8Array<ArrayBuffer>], { type: "image/png" }),
      {
        resizeWidth: 16,
        resizeHeight: 16,
        colorSpaceConversion: "none",
        premultiplyAlpha: "none",
      },
    );
    const ctx = new OffscreenCanvas(16, 16).getContext("2d");
    if (!ctx) return "";
    ctx.drawImage(bmp, 0, 0);
    return fnv(ctx.getImageData(0, 0, 16, 16).data.map((x) => x >> 4));
  } catch {
    return "";
  } finally {
    bmp?.close();
  }
}

// LocalSeen 是上次看到的本地剪贴板。written：是自己写入的（本地读回时可能已被浏览器重新编码，只按 weak 比较）。
export interface LocalSeen {
  keys: ClipKeys;
  written: boolean;
}

function sameLocal(last: LocalSeen, local: ClipKeys): boolean {
  return last.written
    ? last.keys.weak === local.weak
    : last.keys.strong === local.strong;
}

type FrameInit = MessageInitShape<typeof ClipboardFrameSchema>["frame"];

// clipFrames 把内容切成 begin 加若干 data 帧。
export function clipFrames(id: number, c: Clip): FrameInit[] {
  const text = new TextEncoder().encode(c.text);
  const png = c.png ?? new Uint8Array();
  const frames: FrameInit[] = [
    {
      case: "begin",
      value: { id, textSize: text.length, pngSize: png.length },
    },
  ];
  for (const b of [text, png]) {
    for (let i = 0; i < b.length; i += CLIP_CHUNK) {
      frames.push({ case: "data", value: b.subarray(i, i + CLIP_CHUNK) });
    }
  }
  return frames;
}

// ClipAssembler 把 begin 与 data 帧拼成完整内容；违反协议时抛出。
export class ClipAssembler {
  private active = false;
  private initial = false;
  private textSize = 0;
  private buf = new Uint8Array();
  private n = 0;

  add(f: ClipboardFrame): { clip: Clip; initial: boolean } | null {
    const fr = f.frame;
    if (fr.case === "begin") {
      const total = fr.value.textSize + fr.value.pngSize;
      if (this.active || total > MAX_CLIP)
        throw new Error("clipboard: bad begin");
      this.active = true;
      this.initial = fr.value.initial;
      this.textSize = fr.value.textSize;
      this.buf = new Uint8Array(total);
      this.n = 0;
    } else if (fr.case === "data") {
      if (!this.active || this.n + fr.value.length > this.buf.length)
        throw new Error("clipboard: unexpected data");
      this.buf.set(fr.value, this.n);
      this.n += fr.value.length;
    } else {
      return null;
    }
    if (this.n < this.buf.length) return null;
    this.active = false;
    const buf = this.buf;
    // 不留着最多 16 MiB 的缓冲。
    this.buf = new Uint8Array();
    this.n = 0;
    const png = buf.subarray(this.textSize);
    return {
      clip: {
        text: new TextDecoder().decode(buf.subarray(0, this.textSize)),
        png: png.length ? png : null,
      },
      initial: this.initial,
    };
  }
}

export function isPNG(b: Uint8Array): boolean {
  return PNG_MAGIC.every((v, i) => b[i] === v);
}

// localAction 决定页面获得焦点（paste = false）或按粘贴快捷键（paste = true）时做什么。
// 只在本地剪贴板比上次看到的变了、且不是 Host 的当前内容时发送，免得覆盖 Host 上的文件、富文本，
// 或 Host 刚复制、还没写入本地的内容（此时获得焦点先写入本地，粘贴则不发送）。
// 还没看到过本地内容时：获得焦点只记下基准；粘贴则只要不是 Host 的当前内容就发送。
export function localAction(s: {
  pending: boolean;
  last: LocalSeen | null;
  local: ClipKeys;
  remote: ClipKeys | null;
  paste: boolean;
}): "write" | "send" | "none" {
  if (s.pending) return s.paste ? "none" : "write";
  if (s.last ? sameLocal(s.last, s.local) : !s.paste) return "none";
  return s.remote?.weak === s.local.weak ? "none" : "send";
}

// isPasteShortcut：Mac 上是 Cmd+V，其他系统是 Ctrl+V（可以加 Shift）。只用来拦截粘贴，不改键位。
export function isPasteShortcut(
  e: { code: string; metaKey: boolean; ctrlKey: boolean; altKey: boolean },
  mac: boolean,
): boolean {
  if (e.code !== "KeyV" || e.altKey) return false;
  return mac ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey;
}

export function isMac(): boolean {
  const n = navigator as Navigator & { userAgentData?: { platform: string } };
  return /mac|iphone|ipad/i.test(n.userAgentData?.platform ?? n.platform ?? "");
}

// 从 paste 事件或 navigator.clipboard 拿到的内容。
export async function clipFromDataTransfer(dt: DataTransfer): Promise<Clip> {
  const text = dt.getData("text/plain");
  let png: Uint8Array | null = null;
  for (const item of dt.items) {
    const f =
      item.kind === "file" && item.type === "image/png"
        ? item.getAsFile()
        : null;
    if (f) {
      png = new Uint8Array(await f.arrayBuffer());
      break;
    }
  }
  return { text, png };
}

async function readLocal(): Promise<Clip> {
  const cb = navigator.clipboard;
  if (!cb.read) return { text: await cb.readText(), png: null };
  const clip: Clip = { text: "", png: null };
  for (const item of await cb.read()) {
    if (!clip.text && item.types.includes("text/plain"))
      clip.text = await (await item.getType("text/plain")).text();
    if (!clip.png && item.types.includes("image/png"))
      clip.png = new Uint8Array(
        await (await item.getType("image/png")).arrayBuffer(),
      );
  }
  return clip;
}

async function writeLocal(c: Clip): Promise<void> {
  const cb = navigator.clipboard;
  if (!c.png || typeof ClipboardItem === "undefined") {
    await cb.writeText(c.text);
    return;
  }
  const items: Record<string, Blob> = {
    "image/png": new Blob([c.png as Uint8Array<ArrayBuffer>], {
      type: "image/png",
    }),
  };
  if (c.text) items["text/plain"] = new Blob([c.text], { type: "text/plain" });
  await cb.write([new ClipboardItem(items)]);
}

// 只有 Chromium 能在没有用户手势时读取剪贴板（授权后）；Firefox 与 Safari 的 permissions.query 不认识 clipboard-read。
async function canReadOnFocus(): Promise<boolean> {
  try {
    const s = await navigator.permissions.query({
      name: "clipboard-read" as PermissionName,
    });
    return s.state !== "denied";
  } catch {
    return false;
  }
}

export interface ClipboardSnapshot {
  // Host 支持剪贴板（已收到初始内容）。
  available: boolean;
  // Host 的内容还没写入本地。
  pending: boolean;
  // Host 当前有可复制的内容。
  hasRemote: boolean;
}

const CLOSED: ClipboardSnapshot = {
  available: false,
  pending: false,
  hasRemote: false,
};

export class DesktopClipboard {
  private dc: RTCDataChannel | null = null;
  private asm = new ClipAssembler();
  private nextID = 0;
  private acks = new Map<number, (code: ErrorCode | null) => void>();
  private remote: Clip | null = null;
  private remoteKeys: ClipKeys | null = null;
  private lastLocal: LocalSeen | null = null;
  // 推送按到达顺序处理（计算摘要是异步的）。
  private queue: Promise<void> = Promise.resolve();
  // 一次内容的 begin + data 帧必须连续发出，后来的 send 排在后面。
  private sending: Promise<void> = Promise.resolve();
  private snap: ClipboardSnapshot = CLOSED;
  private listeners = new Set<() => void>();

  constructor(private readonly client: PortalClient) {
    client.subscribe(() => this.sync());
    this.sync();
  }

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  };

  getSnapshot = (): ClipboardSnapshot => this.snap;

  private set(patch: Partial<ClipboardSnapshot>) {
    this.snap = { ...this.snap, ...patch };
    for (const l of this.listeners) l();
  }

  private sync() {
    const s = this.client.getState();
    const want =
      s.phase === "admitted" &&
      s.rtc === "connected" &&
      s.access === AccessLevel.FULL &&
      s.capabilities.includes(Capability.DESKTOP);
    if (want && !this.dc) this.open();
    else if (!want && this.dc) this.close();
  }

  private open() {
    const dc = this.client.openChannel("clipboard");
    if (!dc) return;
    this.dc = dc;
    this.asm = new ClipAssembler();
    dc.bufferedAmountLowThreshold = LOW_WATER;
    dc.addEventListener("message", (e) => {
      if (this.dc !== dc) return;
      try {
        this.onFrame(
          fromBinary(
            ClipboardFrameSchema,
            new Uint8Array(e.data as ArrayBuffer),
          ),
        );
      } catch {
        dc.close();
      }
    });
    dc.addEventListener("close", () => {
      if (this.dc !== dc) return;
      this.close();
    });
  }

  private close() {
    this.dc?.close();
    this.dc = null;
    for (const resolve of this.acks.values()) resolve(null);
    this.acks.clear();
    this.remote = this.remoteKeys = null;
    if (this.snap !== CLOSED) {
      this.snap = CLOSED;
      for (const l of this.listeners) l();
    }
  }

  private onFrame(f: ClipboardFrame) {
    if (f.frame.case === "ack") {
      const { id, error } = f.frame.value;
      this.acks.get(id)?.(error);
      this.acks.delete(id);
      return;
    }
    const got = this.asm.add(f);
    if (!got) return;
    const dc = this.dc;
    this.queue = this.queue
      .catch(() => {})
      .then(async () => {
        const keys = await clipKeys(got.clip);
        if (this.dc !== dc) return;
        if (got.initial) {
          // 初始内容只用于手动复制，不自动覆盖本地剪贴板。
          const empty = clipEmpty(got.clip);
          this.remote = empty ? null : got.clip;
          this.remoteKeys = empty ? null : keys;
          this.set({ available: true, pending: false, hasRemote: !empty });
          return;
        }
        this.remote = got.clip;
        this.remoteKeys = keys;
        // 本地已经是这份内容（刚写入或刚发出；浏览器与 Host 在同一台机器上时，写入本地会被 Host 再推回来）。
        if (this.lastLocal?.keys.weak === keys.weak) {
          this.set({ available: true, pending: false, hasRemote: true });
          return;
        }
        this.set({ available: true, pending: true, hasRemote: true });
        if (document.hasFocus()) await this.copyToLocal();
      });
  }

  // copyToLocal 把 Host 的当前内容写入本地剪贴板（工具栏按钮，或页面有焦点时自动）。
  async copyToLocal(): Promise<boolean> {
    const r = this.remote;
    if (!r) return false;
    try {
      await writeLocal(r);
    } catch {
      return false;
    }
    if (this.remote === r && this.remoteKeys) {
      this.lastLocal = { keys: this.remoteKeys, written: true };
      this.set({ pending: false });
    }
    return true;
  }

  // send 把内容发给 Host，等 Host 写入后返回是否成功。只有 Driver 会成功。
  async send(c: Clip): Promise<boolean> {
    const dc = this.dc;
    if (!dc || dc.readyState !== "open" || !this.snap.available) return false;
    if (c.png && !isPNG(c.png)) c = { ...c, png: null };
    if (clipEmpty(c)) return true;
    const textBytes = new TextEncoder().encode(c.text).length;
    if (textBytes + (c.png?.length ?? 0) > MAX_CLIP) {
      // 先丢图片只留文字；文字本身也超限时不发（Host 会因此关掉通道）。
      if (!c.png || textBytes > MAX_CLIP) return false;
      c = { ...c, png: null };
    }
    this.nextID = (this.nextID + 1) >>> 0;
    const id = this.nextID;
    const frames = this.sending.then(() => {
      if (this.dc !== dc) throw new Error("clipboard: channel replaced");
      return sendFrames(dc, id, c);
    });
    this.sending = frames.catch(() => {});
    try {
      await frames;
    } catch {
      return false;
    }
    // 最后一帧已同步发出，Host 的确认只会在之后的事件里到达。
    const done = new Promise<ErrorCode | null>((resolve) => {
      // 按 1 MiB/s 估算，至少 5 秒。
      const ms = 5000 + ((textBytes + (c.png?.length ?? 0)) >> 20) * 1000;
      const timer = setTimeout(() => {
        if (this.acks.delete(id)) resolve(null);
      }, ms);
      this.acks.set(id, (code) => {
        clearTimeout(timer);
        resolve(code);
      });
    });
    const ok = (await done) === ErrorCode.UNSPECIFIED;
    // 等确认期间换了通道：状态属于新连接，不再改。
    if (this.dc !== dc) return ok;
    if (ok) {
      const keys = await clipKeys(c);
      this.lastLocal = { keys, written: false };
      // Host 不会把这次写入推回来：当前内容就是它。
      this.remote = c;
      this.remoteKeys = keys;
      this.set({ hasRemote: true, pending: false });
    }
    return ok;
  }

  // sendLocal 读取本地剪贴板并发给 Host（工具栏按钮，在用户手势中调用）。
  async sendLocal(): Promise<boolean> {
    try {
      return await this.send(await readLocal());
    } catch {
      return false;
    }
  }

  // onFocus 在页面获得焦点时调用，见 localAction。canSend：自己是 Driver。
  async onFocus(canSend: boolean): Promise<void> {
    if (!this.snap.available) return;
    if (this.snap.pending) {
      await this.copyToLocal();
      return;
    }
    if (!canSend || !(await canReadOnFocus())) return;
    let local: Clip;
    try {
      local = await readLocal();
    } catch {
      return;
    }
    await this.observe(local, false);
  }

  // onPaste 在 Driver 按粘贴快捷键、收到 paste 事件时调用，需要发送时等 Host 写入后才返回。
  async onPaste(local: Clip): Promise<void> {
    if (this.snap.available) await this.observe(local, true);
  }

  private async observe(local: Clip, paste: boolean) {
    const keys = await clipKeys(local);
    const action = localAction({
      pending: this.snap.pending,
      last: this.lastLocal,
      local: keys,
      remote: this.remoteKeys,
      paste,
    });
    if (action === "send") {
      // 只有发送成功才算看过这份内容（send 里会记下）：失败时下次粘贴还要再发。
      // 图片超限被去掉时 send 记下的是只有文字的版本：按本地原样记，免得每次聚焦都重发。
      if (await this.send(local)) this.lastLocal = { keys, written: false };
      return;
    }
    this.lastLocal = { keys, written: false };
    if (action === "write") await this.copyToLocal();
  }
}

async function sendFrames(dc: RTCDataChannel, id: number, c: Clip) {
  for (const frame of clipFrames(id, c)) {
    if (dc.bufferedAmount > HIGH_WATER) await drain(dc);
    dc.send(
      toBinary(
        ClipboardFrameSchema,
        create(ClipboardFrameSchema, { frame }),
      ) as Uint8Array<ArrayBuffer>,
    );
  }
}

function drain(dc: RTCDataChannel): Promise<void> {
  // 已关闭的通道不会再派发 close 事件。
  if (dc.readyState !== "open")
    return Promise.reject(new Error("clipboard: channel closed"));
  if (dc.bufferedAmount <= dc.bufferedAmountLowThreshold)
    return Promise.resolve();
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
      reject(new Error("clipboard: channel closed"));
    };
    dc.addEventListener("bufferedamountlow", low);
    dc.addEventListener("close", closed);
  });
}

const stores = new WeakMap<PortalClient, DesktopClipboard>();

export function desktopClipboard(client: PortalClient): DesktopClipboard {
  let s = stores.get(client);
  if (!s) {
    s = new DesktopClipboard(client);
    stores.set(client, s);
  }
  return s;
}
