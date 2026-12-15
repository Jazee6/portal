// 触控输入：手势识别、本地视图缩放与粘滞修饰键。只处理 pointerType 为 touch 的事件，鼠标和触控板仍走原来的路径。
//
// 手势（只在能输入时生效，否则单指平移、双指缩放本地视图）：
//   - 触控板模式：单指滑动按相对位移移动指针；轻点在指针处左键单击（等待 DOUBLE_TAP，以便识别双击和拖动）；
//     轻点后立刻按住并移动为按住左键拖动；长按右键。
//   - 直接点击模式：指针跟着手指；轻点左键，长按右键，按住移动为拖动。
//   - 双指：距离变化比中心点位移明显时为捏合缩放（中心点位移同时平移视图），否则为滚动；轻点为右键。

export type TouchMode = "trackpad" | "direct";

export interface GestureSink {
  // 触控板模式：指针的相对位移（页面像素，已加速）。
  moveBy(dx: number, dy: number): void;
  // 直接点击模式：指针移到页面坐标。clamp 为 false 时，落在画面外（黑边）返回 false 且不移动。
  moveTo(x: number, y: number, clamp: boolean): boolean;
  // 在指针当前位置按下或松开。
  button(button: "left" | "right", down: boolean): void;
  // 双指滚动：页面像素，方向与 WheelEvent 相同（手指上移为向下滚动）；(x, y) 是两指中点。
  scroll(dx: number, dy: number, x: number, y: number): void;
  // 缩放和平移本地视图：factor 是相对上一次的倍数，(x, y) 是上一次的中心点，(dx, dy) 是中心点的位移。
  zoom(factor: number, x: number, y: number, dx: number, dy: number): void;
  // 长按触发右键时调用（用于震动反馈）。
  longPress?(): void;
}

// 移动超过此距离（页面像素）才算滑动。
export const TAP_SLOP = 8;
export const LONG_PRESS = 500;
// 触控板模式轻点后等待第二次触摸的时间。
export const DOUBLE_TAP = 250;
// 双指轻点的最长时间。
export const TWO_FINGER_TAP = 300;

interface Point {
  x: number;
  y: number;
}

interface Sample extends Point {
  t: number;
}

const mid = (a: Point, b: Point): Point => ({
  x: (a.x + b.x) / 2,
  y: (a.y + b.y) / 2,
});
const dist = (a: Point, b: Point) => Math.hypot(a.x - b.x, a.y - b.y);

// trackpadGain 是触控板模式的加速：慢速移动精细，快速移动走得远。speed 单位为像素/毫秒。
export function trackpadGain(speed: number): number {
  return 1.2 + 1.3 * Math.min(1, speed / 1.5);
}

export class TouchGestures {
  mode: TouchMode = "trackpad";
  // 能否输入（自己是 Driver）；不能时只缩放和平移本地视图。
  input = false;

  private pts = new Map<number, Point>();
  private phase: "idle" | "one" | "two" | "ignore" = "idle";

  // 单指
  private start: Sample = { x: 0, y: 0, t: 0 };
  private last: Sample = { x: 0, y: 0, t: 0 };
  private moved = false;
  private dragging = false;
  private long = false;
  // 直接点击模式下按在黑边上：这次手势不点击、不拖动。
  private miss = false;
  // 触控板模式下紧跟在轻点之后的第二次触摸。
  private second = false;
  private longTimer: ReturnType<typeof setTimeout> | null = null;
  private tapTimer: ReturnType<typeof setTimeout> | null = null;

  // 双指
  private kind: "?" | "pinch" | "scroll" = "?";
  private c0: Point = { x: 0, y: 0 };
  private d0 = 0;
  private cLast: Point = { x: 0, y: 0 };
  private dLast = 0;
  private t0 = 0;

  constructor(private readonly sink: GestureSink) {}

  down(id: number, x: number, y: number, t: number): void {
    this.pts.set(id, { x, y });
    const n = this.pts.size;
    if (n === 1 && this.phase === "idle") return this.oneDown(x, y, t);
    if (n === 2 && this.phase === "one" && !this.moved && !this.long) {
      this.clearLong();
      // 第二次触摸变成了双指：前一次轻点照常单击。
      if (this.second) this.click("left");
      return this.twoStart(t);
    }
    this.endOne();
    this.phase = "ignore";
  }

  move(id: number, x: number, y: number, t: number): void {
    if (!this.pts.has(id)) return;
    this.pts.set(id, { x, y });
    if (this.phase === "one") this.oneMove(x, y, t);
    else if (this.phase === "two") this.twoMove();
  }

  // cancel 为 true 时（pointercancel）不触发轻点。
  up(id: number, t: number, cancel = false): void {
    if (!this.pts.delete(id)) return;
    if (this.phase === "one") this.oneUp(cancel);
    else if (this.phase === "two") this.twoUp(t, cancel);
    this.phase = this.pts.size === 0 ? "idle" : "ignore";
  }

  // 放弃进行中的手势并松开拖动（模式切换、失去输入权、卸载）。
  reset(): void {
    this.endOne();
    if (this.tapTimer) clearTimeout(this.tapTimer);
    this.tapTimer = null;
    this.pts.clear();
    this.phase = "idle";
  }

  private click(b: "left" | "right") {
    this.sink.button(b, true);
    this.sink.button(b, false);
  }

  private clearLong() {
    if (this.longTimer) clearTimeout(this.longTimer);
    this.longTimer = null;
  }

  private endOne() {
    this.clearLong();
    if (this.dragging) this.sink.button("left", false);
    this.dragging = false;
  }

  private oneDown(x: number, y: number, t: number) {
    this.phase = "one";
    this.start = this.last = { x, y, t };
    this.moved = this.dragging = this.long = this.miss = false;
    this.second = this.tapTimer !== null;
    if (this.tapTimer) clearTimeout(this.tapTimer);
    this.tapTimer = null;
    if (!this.input) return;
    if (this.mode === "direct" && !this.sink.moveTo(x, y, false)) {
      this.miss = true;
      return;
    }
    if (this.second) return;
    this.longTimer = setTimeout(() => {
      this.longTimer = null;
      this.long = true;
      this.sink.longPress?.();
      this.click("right");
    }, LONG_PRESS);
  }

  private oneMove(x: number, y: number, t: number) {
    if (this.long || this.miss) return;
    if (!this.moved) {
      if (dist({ x, y }, this.start) < TAP_SLOP) return;
      this.moved = true;
      this.clearLong();
      if (this.input && (this.second || this.mode === "direct")) {
        this.dragging = true;
        this.sink.button("left", true);
      }
    }
    const dx = x - this.last.x;
    const dy = y - this.last.y;
    const dt = Math.max(1, t - this.last.t);
    const from = this.last;
    this.last = { x, y, t };
    if (!this.input) return this.sink.zoom(1, from.x, from.y, dx, dy);
    if (this.mode === "direct") {
      this.sink.moveTo(x, y, true);
      return;
    }
    const g = trackpadGain(Math.hypot(dx, dy) / dt);
    this.sink.moveBy(dx * g, dy * g);
  }

  private oneUp(cancel: boolean) {
    const tap =
      this.input && !this.moved && !this.long && !this.miss && !cancel;
    const { dragging } = this;
    this.endOne();
    if (dragging || !tap) return;
    if (this.mode === "direct") return this.click("left");
    if (this.second) {
      this.click("left");
      this.click("left");
      return;
    }
    this.tapTimer = setTimeout(() => {
      this.tapTimer = null;
      this.click("left");
    }, DOUBLE_TAP);
  }

  private two(): [Point, Point] {
    const [a, b] = [...this.pts.values()];
    return [a as Point, b as Point];
  }

  private twoStart(t: number) {
    this.phase = "two";
    const [a, b] = this.two();
    this.c0 = this.cLast = mid(a, b);
    this.d0 = this.dLast = dist(a, b);
    this.kind = "?";
    this.t0 = t;
  }

  private twoMove() {
    const [a, b] = this.two();
    const c = mid(a, b);
    const d = dist(a, b);
    if (this.kind === "?") {
      // 只动一根手指的捏合中点也会移动（距离变化的一半）：按哪种变化更明显来判定。
      const dd = Math.abs(d - this.d0);
      const dc = dist(c, this.c0);
      if (Math.max(dd, dc) < TAP_SLOP) return;
      this.kind = !this.input || dd > dc ? "pinch" : "scroll";
    }
    const dx = c.x - this.cLast.x;
    const dy = c.y - this.cLast.y;
    if (this.kind === "pinch")
      this.sink.zoom(
        this.dLast ? d / this.dLast : 1,
        this.cLast.x,
        this.cLast.y,
        dx,
        dy,
      );
    else this.sink.scroll(-dx, -dy, c.x, c.y);
    this.cLast = c;
    this.dLast = d;
  }

  private twoUp(t: number, cancel: boolean) {
    if (
      this.kind !== "?" ||
      !this.input ||
      cancel ||
      t - this.t0 > TWO_FINGER_TAP
    )
      return;
    if (
      this.mode === "direct" &&
      !this.sink.moveTo(this.c0.x, this.c0.y, false)
    )
      return;
    this.click("right");
  }
}

// ===== 本地视图（捏合缩放）=====

// 视图变换：页面位置 = (x, y) + s × 内容位置（相对画面容器）。
export interface View {
  s: number;
  x: number;
  y: number;
}

// 画面容器（w × h）与其中按 object-contain 显示的画面区域（未缩放时，相对容器）。
export interface Box {
  w: number;
  h: number;
  cx: number;
  cy: number;
  cw: number;
  ch: number;
}

export const MAX_ZOOM = 4;
export const IDENTITY: View = { s: 1, x: 0, y: 0 };

export function contentBox(
  w: number,
  h: number,
  videoWidth: number,
  videoHeight: number,
): Box {
  const k = Math.min(w / videoWidth, h / videoHeight);
  const cw = videoWidth * k;
  const ch = videoHeight * k;
  return { w, h, cx: (w - cw) / 2, cy: (h - ch) / 2, cw, ch };
}

// 一个方向上的平移：画面比容器大时不留黑边，否则居中。
function clampAxis(t: number, s: number, size: number, c: number, len: number) {
  if (s * len <= size) return (size - s * len) / 2 - s * c;
  return Math.min(0 - s * c, Math.max(size - s * (c + len), t));
}

// clampView 把缩放限制在 [1, MAX_ZOOM]，并让画面尽量盖住容器。
export function clampView(v: View, b: Box): View {
  const s = Math.min(MAX_ZOOM, Math.max(1, v.s));
  return {
    s,
    x: clampAxis(v.x, s, b.w, b.cx, b.cw),
    y: clampAxis(v.y, s, b.h, b.cy, b.ch),
  };
}

// zoomView 以 (cx, cy) 为中心缩放 factor 倍，再平移 (dx, dy)：手指下的内容跟着手指走。坐标相对容器。
export function zoomView(
  v: View,
  factor: number,
  cx: number,
  cy: number,
  dx: number,
  dy: number,
  b: Box,
): View {
  const s = Math.min(MAX_ZOOM, Math.max(1, v.s * factor));
  const px = (cx - v.x) / v.s;
  const py = (cy - v.y) / v.s;
  return clampView({ s, x: cx + dx - px * s, y: cy + dy - py * s }, b);
}

// followView 在 (px, py)（指针在容器中的位置）离边缘不足 margin 时平移视图，让指针留在可见区域内。
export function followView(
  v: View,
  px: number,
  py: number,
  b: Box,
  margin: number,
): View {
  let { x, y } = v;
  if (px < margin) x += margin - px;
  else if (px > b.w - margin) x -= px - (b.w - margin);
  if (py < margin) y += margin - py;
  else if (py > b.h - margin) y -= py - (b.h - margin);
  return clampView({ s: v.s, x, y }, b);
}

// ===== 粘滞修饰键 =====

export type Mod = "ctrl" | "alt" | "meta" | "shift";
export type ModState = "off" | "once" | "locked";
export type Mods = Readonly<Record<Mod, ModState>>;

export const MOD_ORDER: readonly Mod[] = ["ctrl", "alt", "meta", "shift"];
export const MOD_CODES: Readonly<Record<Mod, string>> = {
  ctrl: "ControlLeft",
  alt: "AltLeft",
  meta: "MetaLeft",
  shift: "ShiftLeft",
};

const OFF: Mods = { ctrl: "off", alt: "off", meta: "off", shift: "off" };

// StickyMods：点一下作用于下一次按键或点击，再点一下锁定，第三下关闭。
export class StickyMods {
  private state: Mods = OFF;
  private listeners = new Set<() => void>();

  subscribe = (l: () => void): (() => void) => {
    this.listeners.add(l);
    return () => this.listeners.delete(l);
  };

  getSnapshot = (): Mods => this.state;

  private set(s: Mods) {
    if (MOD_ORDER.every((m) => s[m] === this.state[m])) return;
    this.state = s;
    for (const l of this.listeners) l();
  }

  tap(m: Mod): void {
    const next = { once: "locked", locked: "off", off: "once" } as const;
    this.set({ ...this.state, [m]: next[this.state[m]] });
  }

  // 关掉一个修饰键（不论是一次还是锁定）。
  clearMod(m: Mod): void {
    this.set({ ...this.state, [m]: "off" });
  }

  // 当前生效的修饰键的 KeyboardEvent.code。
  codes(): string[] {
    return MOD_ORDER.filter((m) => this.state[m] !== "off").map(
      (m) => MOD_CODES[m],
    );
  }

  // 一次按键或点击之后调用：只作用一次的修饰键复位。
  consume(): void {
    const s = { ...this.state };
    for (const m of MOD_ORDER) if (s[m] === "once") s[m] = "off";
    this.set(s);
  }

  clear(): void {
    this.set(OFF);
  }
}

// ===== 软键盘 =====

// 软键盘上没有 code 的按键：按 KeyboardEvent.key 换算。
export const SOFT_KEYS: Readonly<Record<string, string>> = {
  Backspace: "Backspace",
  Enter: "Enter",
  Tab: "Tab",
  Escape: "Escape",
  Delete: "Delete",
  ArrowLeft: "ArrowLeft",
  ArrowRight: "ArrowRight",
  ArrowUp: "ArrowUp",
  ArrowDown: "ArrowDown",
  Home: "Home",
  End: "End",
  PageUp: "PageUp",
  PageDown: "PageDown",
};

const PUNCT: Record<string, [code: string, shift: boolean]> = {};
for (const [code, plain, shifted] of [
  ["Backquote", "`", "~"],
  ["Minus", "-", "_"],
  ["Equal", "=", "+"],
  ["BracketLeft", "[", "{"],
  ["BracketRight", "]", "}"],
  ["Backslash", "\\", "|"],
  ["Semicolon", ";", ":"],
  ["Quote", "'", '"'],
  ["Comma", ",", "<"],
  ["Period", ".", ">"],
  ["Slash", "/", "?"],
] as const) {
  PUNCT[plain] = [code, false];
  PUNCT[shifted] = [code, true];
}
const SHIFTED_DIGITS = ")!@#$%^&*(";

// charToKey 把软键盘输入的字符换算为美式键盘上的物理键，用于和粘滞修饰键组合（如 Ctrl + C）。换算不了时返回 null。
export function charToKey(ch: string): { code: string; shift: boolean } | null {
  if (/^[a-z]$/.test(ch))
    return { code: `Key${ch.toUpperCase()}`, shift: false };
  if (/^[A-Z]$/.test(ch)) return { code: `Key${ch}`, shift: true };
  if (/^[0-9]$/.test(ch)) return { code: `Digit${ch}`, shift: false };
  const d = SHIFTED_DIGITS.indexOf(ch);
  if (d >= 0) return { code: `Digit${d}`, shift: true };
  if (ch === " ") return { code: "Space", shift: false };
  if (ch === "\n") return { code: "Enter", shift: false };
  const p = PUNCT[ch];
  return p ? { code: p[0], shift: p[1] } : null;
}
