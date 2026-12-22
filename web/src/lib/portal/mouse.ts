// 未锁定鼠标时的按键状态（PointerEvent.buttons 位掩码），不涉及 DOM。
// 按住一个键再按另一个只有 pointermove，没有第二个 pointerdown / pointerup，要按位掩码的变化补发。
// 只跟踪在画面内开始的按压：从黑边、工具栏或页面外按住拖进来的不是对 Host 的操作，松开之前一概忽略。
import { MouseButton } from "@portal/proto/input";

// PointerEvent.buttons 的位 → 按键。
const BUTTON_BITS: [number, MouseButton][] = [
  [1, MouseButton.LEFT],
  [2, MouseButton.RIGHT],
  [4, MouseButton.MIDDLE],
  [8, MouseButton.BACK],
  [16, MouseButton.FORWARD],
];

export interface ButtonChange {
  button: MouseButton;
  down: boolean;
}

export class MouseButtons {
  private pressed = 0;

  // 正在画面内开始的拖动中：坐标应收到画面边缘。
  get dragging(): boolean {
    return this.pressed !== 0;
  }

  // 在画面内按下（pointerdown）。
  start(buttons: number): ButtonChange[] {
    return this.update(buttons);
  }

  // pointermove / pointerup 时按最新的位掩码同步；pointercancel 传 0。
  sync(buttons: number): ButtonChange[] {
    return this.dragging ? this.update(buttons) : [];
  }

  private update(buttons: number): ButtonChange[] {
    const out: ButtonChange[] = [];
    for (const [bit, button] of BUTTON_BITS) {
      const down = (buttons & bit) !== 0;
      if (down !== ((this.pressed & bit) !== 0)) out.push({ button, down });
    }
    this.pressed = buttons;
    return out;
  }
}
