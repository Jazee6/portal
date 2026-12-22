import { MouseButton } from "@portal/proto/input";
import { describe, expect, test } from "vitest";
import { MouseButtons } from "./mouse";

const { LEFT, RIGHT } = MouseButton;

describe("MouseButtons", () => {
  test("画面内按下、拖动、松开", () => {
    const b = new MouseButtons();
    expect(b.start(1)).toEqual([{ button: LEFT, down: true }]);
    expect(b.dragging).toBe(true);
    expect(b.sync(1)).toEqual([]);
    expect(b.sync(0)).toEqual([{ button: LEFT, down: false }]);
    expect(b.dragging).toBe(false);
  });

  // H-3：在黑边、工具栏按下后移进画面。
  test("不是在画面内按下的一概忽略，直到松开后重新按下", () => {
    const b = new MouseButtons();
    expect(b.sync(1)).toEqual([]);
    expect(b.sync(3)).toEqual([]);
    expect(b.dragging).toBe(false);
    expect(b.sync(0)).toEqual([]);
    expect(b.start(1)).toEqual([{ button: LEFT, down: true }]);
  });

  test("按住左键再按右键：按位掩码的变化补发，先松开哪个都不卡键", () => {
    const b = new MouseButtons();
    b.start(1);
    expect(b.sync(3)).toEqual([{ button: RIGHT, down: true }]);
    expect(b.sync(2)).toEqual([{ button: LEFT, down: false }]);
    expect(b.sync(0)).toEqual([{ button: RIGHT, down: false }]);
  });

  test("pointercancel：松开全部", () => {
    const b = new MouseButtons();
    b.start(1);
    b.sync(3);
    expect(b.sync(0)).toHaveLength(2);
  });
});
