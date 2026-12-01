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

export class DesktopInput {
  private input: RTCDataChannel | null = null;
  private pointer: RTCDataChannel | null = null;
  private pending: Uint8Array[] = [];
  private seq = 0;
  private keys = new Set<string>();
  private buttons = new Set<MouseButton>();
  private listeners = new Set<() => void>();
  private active = false;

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
        for (const b of this.pending) input.send(b as Uint8Array<ArrayBuffer>);
        this.pending = [];
      },
      { once: true },
    );
    this.input = input;
    this.pointer = pointer;
    this.seq = 0;
    this.active = true;
  }

  private close() {
    this.input?.close();
    this.pointer?.close();
    this.input = this.pointer = null;
    this.pending = [];
    this.keys.clear();
    this.buttons.clear();
    this.active = false;
  }

  private send(event: InputEventInit) {
    const dc = this.input;
    if (!dc) return;
    const b = toBinary(InputEventSchema, create(InputEventSchema, { event }));
    if (dc.readyState === "open") dc.send(b as Uint8Array<ArrayBuffer>);
    else if (
      dc.readyState === "connecting" &&
      this.pending.length < MAX_PENDING
    )
      this.pending.push(b);
  }

  // 坐标是相对画面的归一化值 [0,1]。移动走无序通道，丢了无害。
  move(x: number, y: number): void {
    const dc = this.pointer;
    if (!dc || dc.readyState !== "open") return;
    this.seq = (this.seq + 1) >>> 0;
    const b = toBinary(
      PointerMoveSchema,
      create(PointerMoveSchema, { seq: this.seq, x, y }),
    );
    dc.send(b as Uint8Array<ArrayBuffer>);
  }

  button(button: MouseButton, down: boolean, x: number, y: number): void {
    if (down) this.buttons.add(button);
    else if (!this.buttons.delete(button)) return;
    this.send({ case: "button", value: { button, down, x, y } });
  }

  wheel(x: number, y: number, dx: number, dy: number): void {
    if (dx === 0 && dy === 0) return;
    this.send({ case: "wheel", value: { x, y, dx, dy } });
  }

  // cmd：这是本地的 Cmd 键（可能已经换成 Ctrl 发送，见 hostKeyCode）。
  key(
    code: string,
    down: boolean,
    repeat = false,
    cmd = isMetaCode(code),
  ): void {
    if (!code) return;
    if (down) this.keys.add(code);
    else if (!this.keys.delete(code)) return;
    this.send({ case: "key", value: { code, down, repeat } });
    // macOS 上的浏览器在按住 Cmd 时不触发其他键的 keyup：Cmd 松开时一并松开，避免 Host 卡键。
    if (!down && cmd) {
      for (const k of this.keys) {
        if (!MODIFIERS.has(k)) this.key(k, false);
      }
    }
  }

  text(text: string): void {
    if (text) this.send({ case: "text", value: { text } });
  }

  // 页面失焦、切到后台时调用。
  releaseAll(): void {
    if (this.keys.size === 0 && this.buttons.size === 0) return;
    this.keys.clear();
    this.buttons.clear();
    this.send({ case: "releaseAll", value: {} });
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

// hostKeyCode：在 Mac 上操作 Windows / Linux 时，修饰键按键盘上的位置顺序映射：
// ⌃ ⌥ ⌘ 依次发 Ctrl、Win、Alt，与 Windows 键盘左下角的 Ctrl、Win、Alt 对应。以后再加设置。
// 只用于实体键盘；移动端修饰键条照常发送。
export function remapsModifiers(clientMac: boolean, hostOs: string): boolean {
  return clientMac && hostOs !== "" && hostOs !== "darwin";
}

export function hostKeyCode(
  code: string,
  clientMac: boolean,
  hostOs: string,
): string {
  if (!remapsModifiers(clientMac, hostOs)) return code;
  if (code === "AltLeft") return "MetaLeft";
  if (code === "AltRight") return "MetaRight";
  if (code === "MetaLeft" || code === "OSLeft") return "AltLeft";
  if (code === "MetaRight" || code === "OSRight") return "AltRight";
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
  } else if (x < 0 || x > 1 || y < 0 || y > 1) {
    return null;
  }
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
