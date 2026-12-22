// Host 推送的光标（见 proto/portal/v1/cursor.proto 与 docs/protocol.md §7、ADR-0009）：形状经 control 推送，按 id 缓存；
// 位置经 cursor 通道（无序、不重传）到达。收到第一条 CursorUpdate 之前不绘制：旧版 Host 和 macOS 的光标仍画在画面里。
import { fromBinary } from "@bufbuild/protobuf";
import { Capability } from "@portal/proto/common";
import { type CursorUpdate, CursorUpdateSchema } from "@portal/proto/cursor";
import type { PortalClient } from "./client";

// 缓存的形状上限，超出时丢掉最早的。Host 每种形状只推送一次，它的缓存满 256 种才清空重来（host/internal/portal/cursor.go
// 的 maxCursorShapes）：这里取两倍，丢掉的只会是 Host 清空之前的旧形状。
const MAX_SHAPES = 512;
// Chromium 不显示超过 128×128 设备像素的 CSS 光标。
const MAX_CSS_CURSOR = 128;

export interface CursorImage {
  id: number;
  width: number;
  height: number;
  hotX: number;
  hotY: number;
  // 解码好的图像，供画布缩放；url 供 <img> 使用。
  image: CanvasImageSource;
  url: string;
}

export interface HostCursorState {
  displayId: string;
  // 热点位置，相对显示器归一化。
  x: number;
  y: number;
  visible: boolean;
  // 光标在这个显示器上但被隐藏（如游戏捕获了鼠标）；visible 与 hidden 都为假表示光标在别的显示器上。
  hidden: boolean;
  // 形状还没到（或还没解码完）时为 null。
  shape: CursorImage | null;
}

// CursorTracker 维护形状缓存与最新的光标状态，不涉及 DOM。
export class CursorTracker {
  private shapes = new Map<number, CursorImage>();
  private seq = 0;
  private update: CursorUpdate | null = null;
  state: HostCursorState | null = null;

  // 释放全部形状（离开 Portal 时）。
  clear() {
    for (const s of this.shapes.values()) URL.revokeObjectURL?.(s.url);
    this.shapes.clear();
    this.reset();
  }

  // 换了一条通道：Host 的 seq 从 1 重新开始。
  reset() {
    this.seq = 0;
    this.update = null;
    this.state = null;
  }

  // 返回状态是否变化。
  addShape(shape: CursorImage): boolean {
    const old = this.shapes.get(shape.id);
    if (old && old.url !== shape.url) URL.revokeObjectURL?.(old.url);
    this.shapes.delete(shape.id);
    this.shapes.set(shape.id, shape);
    // 从最早的开始丢，跳过正在用的那个（它常常就是最早收到的默认箭头）。
    for (const [id, s] of this.shapes) {
      if (this.shapes.size <= MAX_SHAPES) break;
      if (id === this.update?.shapeId) continue;
      this.shapes.delete(id);
      URL.revokeObjectURL?.(s.url);
    }
    if (this.update?.shapeId !== shape.id) return false;
    this.resolve();
    return true;
  }

  // 返回状态是否变化（过时的消息被丢弃）。
  addUpdate(u: CursorUpdate): boolean {
    if (((u.seq - this.seq) | 0) <= 0) return false;
    this.seq = u.seq;
    this.update = u;
    this.resolve();
    return true;
  }

  private resolve() {
    const u = this.update;
    if (!u) return;
    this.state = {
      displayId: u.displayId,
      x: u.x,
      y: u.y,
      visible: u.visible,
      hidden: u.hidden,
      shape: this.shapes.get(u.shapeId) ?? null,
    };
  }
}

async function decodeShape(
  png: Uint8Array,
): Promise<{ image: CanvasImageSource; url: string }> {
  const url = URL.createObjectURL(
    new Blob([png as Uint8Array<ArrayBuffer>], { type: "image/png" }),
  );
  const image = new Image();
  image.src = url;
  try {
    await image.decode();
  } catch (e) {
    URL.revokeObjectURL(url);
    throw e;
  }
  return { image, url };
}

export class HostCursor {
  private tracker = new CursorTracker();
  private dc: RTCDataChannel | null = null;
  // Host 关掉了这次连接上的 cursor 通道（旧版 Host 不认识它）：重新连通之前不再打开。
  private refused = false;
  private listeners = new Set<() => void>();

  constructor(
    private readonly client: PortalClient,
    private readonly decode = decodeShape,
  ) {
    client.onDispose(() => {
      this.tracker.clear();
      this.listeners.clear();
    });
    client.onControl((m) => {
      if (m.message.case !== "event") return;
      const e = m.message.value.event;
      if (e.case !== "cursorShape") return;
      const s = e.value;
      void this.decode(s.png).then(
        ({ image, url }) => {
          const changed = this.tracker.addShape({
            id: s.id,
            width: s.width,
            height: s.height,
            hotX: s.hotX,
            hotY: s.hotY,
            image,
            url,
          });
          if (changed) this.emit();
        },
        () => {},
      );
    });
    client.subscribe(() => this.sync());
    this.sync();
  }

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  };

  // 最新的光标状态；Host 没有推送过时为 null。
  get = (): HostCursorState | null => this.tracker.state;

  private emit() {
    for (const l of this.listeners) l();
  }

  // P2P 连通且 Desktop 开放时打开 cursor 通道（View 也打开）。
  private sync() {
    const s = this.client.getState();
    const want =
      s.phase === "admitted" &&
      s.rtc === "connected" &&
      s.capabilities.includes(Capability.DESKTOP);
    if (!want) {
      this.refused = false;
      if (!this.dc) return;
      this.dc.close();
      this.dc = null;
      this.tracker.reset();
      this.emit();
      return;
    }
    if (this.dc || this.refused) return;
    const dc = this.client.openChannel("cursor", {
      ordered: false,
      maxRetransmits: 0,
    });
    if (!dc) return;
    this.dc = dc;
    this.tracker.reset();
    dc.addEventListener("message", (e: MessageEvent) => {
      if (this.dc !== dc) return;
      let u: CursorUpdate;
      try {
        u = fromBinary(
          CursorUpdateSchema,
          new Uint8Array(e.data as ArrayBuffer),
        );
      } catch {
        return;
      }
      if (this.tracker.addUpdate(u)) this.emit();
    });
    dc.addEventListener("close", () => {
      if (this.dc !== dc) return;
      this.dc = null;
      this.refused = true;
    });
  }
}

const stores = new WeakMap<PortalClient, HostCursor>();

export function hostCursor(client: PortalClient): HostCursor {
  let s = stores.get(client);
  if (!s) {
    s = new HostCursor(client);
    stores.set(client, s);
  }
  return s;
}

// cursorScale 返回 Host 显示器的一个物理像素在页面上是多少 CSS 像素。rect 是 <video> 的位置（含本地缩放），
// displayWidth 是 Host 显示器的物理宽度（未知时按视频宽度）。
export function cursorScale(
  rect: { width: number; height: number },
  videoWidth: number,
  videoHeight: number,
  displayWidth: number,
): number {
  if (!videoWidth || !videoHeight) return 0;
  const k = Math.min(rect.width / videoWidth, rect.height / videoHeight);
  return (k * videoWidth) / (displayWidth || videoWidth);
}

export interface CursorBitmap {
  // CSS 像素的尺寸与热点。
  width: number;
  height: number;
  hotX: number;
  hotY: number;
  // 缩放系数，按 Chromium 的上限收小过。
  scale: number;
}

// cursorBitmap 计算 CSS 光标的尺寸：按 scale 缩放，设备像素不超过 MAX_CSS_CURSOR。热点保持在图像之内。
export function cursorBitmap(
  shape: { width: number; height: number; hotX: number; hotY: number },
  scale: number,
  dpr: number,
): CursorBitmap {
  const limit = MAX_CSS_CURSOR / dpr / Math.max(shape.width, shape.height, 1);
  const s = Math.min(scale, limit);
  // 取整后不能越过上限：dpr = 3 时 128 / 3 四舍五入成 43，乘回去是 129。
  const max = Math.max(1, Math.floor(MAX_CSS_CURSOR / dpr));
  const width = Math.min(max, Math.max(1, Math.round(shape.width * s)));
  const height = Math.min(max, Math.max(1, Math.round(shape.height * s)));
  return {
    width,
    height,
    hotX: Math.min(width - 1, Math.max(0, Math.round(shape.hotX * s))),
    hotY: Math.min(height - 1, Math.max(0, Math.round(shape.hotY * s))),
    scale: s,
  };
}

const cssCache = new Map<string, string[]>();

// cssCursor 生成 CSS cursor 的取值：高 DPI 屏上先给 image-set（不支持的浏览器忽略这条赋值），再退回普通 url。
// 返回按顺序尝试的取值。
export function cssCursor(
  shape: CursorImage,
  scale: number,
  dpr: number,
): string[] {
  const b = cursorBitmap(shape, scale, dpr);
  const key = `${shape.url}:${b.width}x${b.height}:${dpr}`;
  const cached = cssCache.get(key);
  if (cached) return cached;
  const render = (w: number, h: number) => {
    const canvas = document.createElement("canvas");
    canvas.width = w;
    canvas.height = h;
    const ctx = canvas.getContext("2d");
    if (!ctx) return "";
    ctx.imageSmoothingQuality = "high";
    ctx.drawImage(shape.image, 0, 0, w, h);
    return canvas.toDataURL("image/png");
  };
  const lo = render(b.width, b.height);
  // 画不出来（没有 2d 上下文）：不缓存，用默认光标。
  if (!lo) return [];
  const values = [`url("${lo}") ${b.hotX} ${b.hotY}, default`];
  if (dpr > 1) {
    const hi = render(
      Math.min(MAX_CSS_CURSOR, Math.round(b.width * dpr)),
      Math.min(MAX_CSS_CURSOR, Math.round(b.height * dpr)),
    );
    if (hi)
      values.push(
        `image-set(url("${hi}") ${dpr}x) ${b.hotX} ${b.hotY}, default`,
      );
  }
  if (cssCache.size > 32) cssCache.clear();
  cssCache.set(key, values);
  return values;
}
