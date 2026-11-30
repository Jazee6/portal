import { MouseButton } from "@portal/proto/input";
import { describe, expect, it } from "vitest";
import { mouseButton, videoPoint, videoToClient, wheelPixels } from "./input";

describe("videoPoint", () => {
  // 1000×500 的元素里显示 1600×1000 的画面：按高度缩放到 800×500，左右各 100 黑边。
  const rect = { left: 10, top: 20, width: 1000, height: 500 };

  it("扣掉左右黑边", () => {
    expect(videoPoint(rect, 1600, 1000, 110, 20)).toEqual({ x: 0, y: 0 });
    expect(videoPoint(rect, 1600, 1000, 510, 270)).toEqual({ x: 0.5, y: 0.5 });
    expect(videoPoint(rect, 1600, 1000, 910, 520)).toEqual({ x: 1, y: 1 });
  });

  it("黑边上返回 null，拖动时收到边缘", () => {
    expect(videoPoint(rect, 1600, 1000, 50, 100)).toBeNull();
    expect(videoPoint(rect, 1600, 1000, 50, 600, true)).toEqual({ x: 0, y: 1 });
  });

  it("扣掉上下黑边", () => {
    // 宽画面：1000×500 的元素里显示 2000×500，缩放到 1000×250，上下各 125 黑边。
    expect(videoPoint(rect, 2000, 500, 510, 20 + 125 + 125)).toEqual({
      x: 0.5,
      y: 0.5,
    });
    expect(videoPoint(rect, 2000, 500, 510, 30)).toBeNull();
  });

  it("还没有画面时返回 null", () => {
    expect(videoPoint(rect, 0, 0, 510, 270)).toBeNull();
  });

  it("videoToClient 是反向换算", () => {
    expect(videoToClient(rect, 1600, 1000, 0.5, 0.5)).toEqual({
      x: 510,
      y: 270,
    });
    expect(videoToClient(rect, 2000, 500, 1, 0)).toEqual({ x: 1010, y: 145 });
  });
});

describe("wheelPixels", () => {
  it("按 deltaMode 换算为像素", () => {
    expect(wheelPixels({ deltaX: 2, deltaY: -3, deltaMode: 0 })).toEqual({
      dx: 2,
      dy: -3,
    });
    expect(wheelPixels({ deltaX: 0, deltaY: 3, deltaMode: 1 })).toEqual({
      dx: 0,
      dy: 48,
    });
    expect(wheelPixels({ deltaX: 0, deltaY: 1, deltaMode: 2 })).toEqual({
      dx: 0,
      dy: 800,
    });
  });
});

describe("mouseButton", () => {
  it("映射 MouseEvent.button", () => {
    expect(mouseButton(0)).toBe(MouseButton.LEFT);
    expect(mouseButton(2)).toBe(MouseButton.RIGHT);
    expect(mouseButton(4)).toBe(MouseButton.FORWARD);
    expect(mouseButton(7)).toBeNull();
  });
});
