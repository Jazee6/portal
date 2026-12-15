// Desktop 输入：自己是 Driver 且 Host 能注入时，打开 input（可靠有序）与 pointer（无序、不重传）两条通道；
// 不再是 Driver 时关闭，Host 随即释放按键。线上格式见 proto/portal/v1/input.proto 与 docs/protocol.md §7。
import { create, type MessageInitShape, toBinary } from "@bufbuild/protobuf";
import {
  InputEventSchema,
  MouseButton,
  PointerMoveSchema,
} from "@portal/proto/input";
import type { PortalClient } from "./client";

type InputEventInit = MessageInitShape<typeof InputEventSchema>["event"];

const MODIFIERS = new Set([
  "ShiftLeft",
  "ShiftRight",
  "ControlLeft",
  "ControlRight",
  "AltLeft",
  "AltRight",
  "MetaLeft",
  "MetaRight",
  "OSLeft",
  "OSRight",
  "CapsLock",
  "Fn",
]);

// input 通道打开之前最多缓存的消息数。
const MAX_PENDING = 256;
// 相对移动停下后补发最新累计值的时刻（毫秒）：最后一条丢了也能补上，每次补发用新的 seq。
const RELATIVE_RESEND_MS = [50, 150];

// RelativeAccumulator 累加锁定鼠标时的位移（见 input.proto 的 RelativeMotion）：按浮点累加，
// 发送时四舍五入为整数并按 int32 回绕，所以不会因为逐条取整而漂移。
export class RelativeAccumulator {
  private x = 0;
  private y = 0;

  add(dx: number, dy: number): void {
    // 一次 NaN / Infinity 会永久污染累计值。
    if (!Number.isFinite(dx) || !Number.isFinite(dy)) return;
    this.x += dx;
    this.y += dy;
  }

  value(): { cumX: number; cumY: number } {
    return { cumX: Math.round(this.x) | 0, cumY: Math.round(this.y) | 0 };
  }

  reset(): void {
    this.x = this.y = 0;
  }
}

export class DesktopInput {
  private input: RTCDataChannel | null = null;
  private pointer: RTCDataChannel | null = null;
  private pending: Uint8Array[] = [];
  private seq = 0;
  // 相对移动的累计值，与 pointer 通道同生命周期（Host 在通道打开时从 0 开始）。
  private rel = new RelativeAccumulator();
  private resend: ReturnType<typeof setTimeout>[] = [];
  private keys = new Set<string>();
  // 发给 Host 的键 → 按着它的本地物理键。
  private sources = new Map<string, Set<string>>();
  private buttons = new Set<MouseButton>();
  private listeners = new Set<() => void>();
  private active = false;
  // 通道打开前缓存满了：之后只发一条 releaseAll，免得按下的键等不到松开。
  private overflowed = false;

  constructor(private readonly client: PortalClient) {
    client.subscribe(() => this.sync());
    this.sync();
  }

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  };

  // 能否发送输入：自己是 Driver，且 Host 能注入。
  getEnabled = (): boolean => this.active;

  private sync() {
    const s = this.client.getState();
    const want =
      s.phase === "admitted" &&
      s.rtc === "connected" &&
      s.driver?.you === true &&
      !s.driver.inputUnavailable;
    if (want === this.active) return;
    if (want) this.open();
    else this.close();
    for (const l of this.listeners) l();
  }

  private open() {
    const input = this.client.openChannel("input");
    const pointer = this.client.openChannel("pointer", {
      ordered: false,
      maxRetransmits: 0,
    });
    if (!input || !pointer) {
      input?.close();
      pointer?.close();
      return;
    }
    input.addEventListener(
      "open",
      () => {
        for (const b of this.pending) trySend(input, b);
        this.pending = [];
      },
      { once: true },
    );
    this.input = input;
    this.pointer = pointer;
    this.overflowed = false;
    this.seq = 0;
    this.rel.reset();
    this.active = true;
  }

  private close() {
    this.clearResend();
    this.input?.close();
    this.pointer?.close();
    this.input = this.pointer = null;
    this.pending = [];
    this.keys.clear();
    this.sources.clear();
    this.buttons.clear();
    this.active = false;
  }

  private send(event: InputEventInit) {
    const dc = this.input;
    if (!dc) return;
    const b = toBinary(InputEventSchema, create(InputEventSchema, { event }));
    if (dc.readyState === "open") {
      trySend(dc, b);
    } else if (dc.readyState === "connecting" && !this.overflowed) {
      if (this.pending.length < MAX_PENDING) {
        this.pending.push(b);
        return;
      }
      // 丢掉中间的 keyup 会卡键：整段换成一条 releaseAll。
      this.overflowed = true;
      this.keys.clear();
      this.sources.clear();
      this.buttons.clear();
      this.pending = [
        toBinary(
          InputEventSchema,
          create(InputEventSchema, {
            event: { case: "releaseAll", value: {} },
          }),
        ),
      ];
    }
  }

  // 坐标是相对画面的归一化值 [0,1]。移动走无序通道，丢了无害。
  move(x: number, y: number): void {
    const dc = this.pointer;
    if (!dc || dc.readyState !== "open") return;
    if (!Number.isFinite(x) || !Number.isFinite(y)) return;
    this.seq = (this.seq + 1) >>> 0;
    const b = toBinary(
      PointerMoveSchema,
      create(PointerMoveSchema, { seq: this.seq, x, y }),
    );
    trySend(dc, b);
  }

  // 锁定鼠标（Pointer Lock）时的相对位移，单位与 movementX / movementY 相同。
  moveBy(dx: number, dy: number): void {
    const dc = this.pointer;
    if (!dc || dc.readyState !== "open" || (dx === 0 && dy === 0)) return;
    this.rel.add(dx, dy);
    this.sendRelative();
    this.clearResend();
    this.resend = RELATIVE_RESEND_MS.map((ms) =>
      setTimeout(() => this.sendRelative(), ms),
    );
  }

  private sendRelative() {
    const dc = this.pointer;
    if (!dc || dc.readyState !== "open") return;
    this.seq = (this.seq + 1) >>> 0;
    const b = toBinary(
      PointerMoveSchema,
      create(PointerMoveSchema, { seq: this.seq, rel: this.relative() }),
    );
    trySend(dc, b);
  }

  private clearResend() {
    for (const t of this.resend) clearTimeout(t);
    this.resend = [];
  }

  // 按键与滚轮带上的累计值：Host 先补上还没到的位移。
  private relative() {
    return { seq: this.seq, ...this.rel.value() };
  }

  // 锁定鼠标时在 Host 光标当前位置按键。
  buttonHere(button: MouseButton, down: boolean): void {
    if (down) this.buttons.add(button);
    else if (!this.buttons.delete(button)) return;
    this.send({
      case: "button",
      value: { button, down, rel: this.relative() },
    });
  }

  // 松开按下的鼠标按键（退出锁定时）。
  releaseButtonsHere(): void {
    // 遍历 Set 时删除当前元素是安全的。
    for (const b of this.buttons) this.buttonHere(b, false);
  }

  wheelHere(dx: number, dy: number): void {
    if (dx === 0 && dy === 0) return;
    if (!Number.isFinite(dx) || !Number.isFinite(dy)) return;
    this.send({ case: "wheel", value: { dx, dy, rel: this.relative() } });
  }

  button(button: MouseButton, down: boolean, x: number, y: number): void {
    if (down) this.buttons.add(button);
    else if (!this.buttons.delete(button)) return;
    this.send({ case: "button", value: { button, down, x, y } });
  }

  wheel(x: number, y: number, dx: number, dy: number): void {
    if (dx === 0 && dy === 0) return;
    if (![x, y, dx, dy].every(Number.isFinite)) return;
    this.send({ case: "wheel", value: { x, y, dx, dy } });
  }

  // cmd：这是本地的 Cmd 键（可能已经换成 Ctrl 发送，见 hostKeyCode）。
  // source：本地的物理键；⌘ 与 ⌃ 都发 ControlLeft 时，两个都松开 Host 上的 Ctrl 才松开。
  key(
    code: string,
    down: boolean,
    repeat = false,
    cmd = isMetaCode(code),
    source = code,
  ): void {
    if (!code) return;
    let held = this.sources.get(code);
    if (down) {
      const other = held !== undefined && held.size > 0 && !held.has(source);
      if (!held) this.sources.set(code, (held = new Set()));
      held.add(source);
      this.keys.add(code);
      if (!other) this.send({ case: "key", value: { code, down, repeat } });
      return;
    }
    if (held?.delete(source)) {
      if (held.size === 0) {
        this.sources.delete(code);
        this.keys.delete(code);
        this.send({ case: "key", value: { code, down, repeat } });
      }
    }
    // macOS 上的浏览器在按住 Cmd 时不触发其他键的 keyup：Cmd 松开时一并松开，避免 Host 卡键。
    // Cmd 的 keydown 丢了（或已随另一个键松开）时也要做。
    if (cmd) {
      for (const k of this.keys) {
        if (!MODIFIERS.has(k)) this.releaseKey(k);
      }
    }
  }

  private releaseKey(code: string) {
    this.sources.delete(code);
    if (this.keys.delete(code))
      this.send({ case: "key", value: { code, down: false, repeat: false } });
  }

  text(text: string): void {
    if (text) this.send({ case: "text", value: { text } });
  }

  // 页面失焦、切到后台时调用。
  releaseAll(): void {
    if (this.keys.size === 0 && this.buttons.size === 0) return;
    this.keys.clear();
    this.sources.clear();
    this.buttons.clear();
    this.send({ case: "releaseAll", value: {} });
  }
}

// 通道正在关闭时 send 会抛错：输入丢了无妨，不能让异常打断事件处理。
function trySend(dc: RTCDataChannel, b: Uint8Array) {
  try {
    dc.send(b as Uint8Array<ArrayBuffer>);
  } catch {
    // 已关闭。
  }
}

export function isMetaCode(code: string): boolean {
  return (
    code === "MetaLeft" ||
    code === "MetaRight" ||
    code === "OSLeft" ||
    code === "OSRight"
  );
}

// hostKeyCode：在 Mac 上操作 Windows / Linux 时，⌘ 与 ⌃ 都发 Ctrl，⌥ 发 Alt：
// ⌘C、⌘V 符合 Mac 习惯（⌘V 还能触发粘贴前的剪贴板同步）；⌘W、⌘T 等被浏览器占用的组合可以改按 ⌃，⌃+Tab 就是 Ctrl+Tab。
// Win 键从工具栏的快捷键菜单发送。以后再加设置（如按键盘位置映射）。
// 只用于实体键盘；移动端修饰键条照常发送。
function remapsModifiers(clientMac: boolean, hostOs: string): boolean {
  return clientMac && hostOs !== "" && hostOs !== "darwin";
}

export function hostKeyCode(
  code: string,
  clientMac: boolean,
  hostOs: string,
): string {
  if (!remapsModifiers(clientMac, hostOs)) return code;
  if (code === "MetaLeft" || code === "OSLeft") return "ControlLeft";
  if (code === "MetaRight" || code === "OSRight") return "ControlRight";
  return code;
}

const stores = new WeakMap<PortalClient, DesktopInput>();

export function desktopInput(client: PortalClient): DesktopInput {
  let s = stores.get(client);
  if (!s) {
    s = new DesktopInput(client);
    stores.set(client, s);
  }
  return s;
}

export interface Rect {
  left: number;
  top: number;
  width: number;
  height: number;
}

// videoPoint 把页面坐标换算为画面上的归一化坐标：<video> 用 object-contain 显示，要扣掉黑边。
// 落在黑边上时返回 null；clamp 为 true（拖动中）时收到画面边缘。
export function videoPoint(
  rect: Rect,
  videoWidth: number,
  videoHeight: number,
  clientX: number,
  clientY: number,
  clamp = false,
): { x: number; y: number } | null {
  if (!videoWidth || !videoHeight || !rect.width || !rect.height) return null;
  const scale = Math.min(rect.width / videoWidth, rect.height / videoHeight);
  const w = videoWidth * scale;
  const h = videoHeight * scale;
  let x = (clientX - rect.left - (rect.width - w) / 2) / w;
  let y = (clientY - rect.top - (rect.height - h) / 2) / h;
  if (clamp) {
    x = Math.min(1, Math.max(0, x));
    y = Math.min(1, Math.max(0, y));
  } else if (!(x >= 0 && x <= 1 && y >= 0 && y <= 1)) {
    // 写成取反：NaN 的比较都为假。
    return null;
  }
  if (!Number.isFinite(x) || !Number.isFinite(y)) return null;
  return { x, y };
}

// videoToClient 是 videoPoint 的反向换算：画面上的归一化坐标 → 页面坐标。
export function videoToClient(
  rect: Rect,
  videoWidth: number,
  videoHeight: number,
  x: number,
  y: number,
): { x: number; y: number } | null {
  if (!videoWidth || !videoHeight || !rect.width || !rect.height) return null;
  const scale = Math.min(rect.width / videoWidth, rect.height / videoHeight);
  const w = videoWidth * scale;
  const h = videoHeight * scale;
  return {
    x: rect.left + (rect.width - w) / 2 + x * w,
    y: rect.top + (rect.height - h) / 2 + y * h,
  };
}

// wheelPixels 把 WheelEvent 的滚动量统一换算为像素。
export function wheelPixels(e: {
  deltaX: number;
  deltaY: number;
  deltaMode: number;
}): { dx: number; dy: number } {
  // DOM_DELTA_LINE：按 16 像素一行；DOM_DELTA_PAGE：按 800 像素一页。
  const k = e.deltaMode === 1 ? 16 : e.deltaMode === 2 ? 800 : 1;
  return { dx: e.deltaX * k, dy: e.deltaY * k };
}

// mouseButton 把 MouseEvent.button 映射为协议中的按键；不认识的返回 null。
export function mouseButton(button: number): MouseButton | null {
  switch (button) {
    case 0:
      return MouseButton.LEFT;
    case 1:
      return MouseButton.MIDDLE;
    case 2:
      return MouseButton.RIGHT;
    case 3:
      return MouseButton.BACK;
    case 4:
      return MouseButton.FORWARD;
  }
  return null;
}
