import { create } from "@bufbuild/protobuf";
import { CursorUpdateSchema } from "@portal/proto/cursor";
import { describe, expect, it, vi } from "vitest";
import {
  type CursorImage,
  CursorTracker,
  cursorBitmap,
  cursorScale,
} from "./cursor";

const shape = (id: number): CursorImage => ({
  id,
  width: 32,
  height: 32,
  hotX: 4,
  hotY: 2,
  image: {} as CanvasImageSource,
  url: `blob:${id}`,
});

const update = (seq: number, shapeId: number, x = 0.5) =>
  create(CursorUpdateSchema, {
    seq,
    displayId: "1",
    x,
    y: 0.25,
    visible: true,
    shapeId,
  });

describe("CursorTracker", () => {
  it("最早的形状正在用时，缓存照样不超过上限", () => {
    const revoked: string[] = [];
    vi.stubGlobal("URL", { revokeObjectURL: (u: string) => revoked.push(u) });
    const t = new CursorTracker();
    t.addShape(shape(1));
    t.addUpdate(update(1, 1));
    for (let id = 2; id <= 600; id++) t.addShape(shape(id));
    vi.unstubAllGlobals();
    expect(revoked).toHaveLength(600 - 512);
    expect(revoked).not.toContain("blob:1");
    expect(t.state?.shape?.id).toBe(1);
  });

  it("Host 缓存的 256 种形状全部留得住（每种只推送一次）", () => {
    vi.stubGlobal("URL", { revokeObjectURL: () => {} });
    const t = new CursorTracker();
    for (let id = 1; id <= 256; id++) t.addShape(shape(id));
    vi.unstubAllGlobals();
    t.addUpdate(update(1, 1));
    expect(t.state?.shape?.id).toBe(1);
  });

  it("没收到位置之前没有状态", () => {
    const t = new CursorTracker();
    expect(t.addShape(shape(1))).toBe(false);
    expect(t.state).toBeNull();
  });

  it("形状晚于位置到达时补上", () => {
    const t = new CursorTracker();
    expect(t.addUpdate(update(1, 7))).toBe(true);
    expect(t.state).toMatchObject({ displayId: "1", x: 0.5, shape: null });
    expect(t.addShape(shape(3))).toBe(false);
    expect(t.addShape(shape(7))).toBe(true);
    expect(t.state?.shape?.id).toBe(7);
  });

  it("丢弃过时的位置，换通道后重新计数", () => {
    const t = new CursorTracker();
    t.addShape(shape(1));
    expect(t.addUpdate(update(5, 1, 0.1))).toBe(true);
    expect(t.addUpdate(update(4, 1, 0.9))).toBe(false);
    expect(t.addUpdate(update(5, 1, 0.9))).toBe(false);
    expect(t.state?.x).toBeCloseTo(0.1);
    t.reset();
    expect(t.state).toBeNull();
    expect(t.addUpdate(update(1, 1, 0.3))).toBe(true);
    expect(t.state?.shape?.id).toBe(1);
  });

  it("seq 回绕后仍然认为更新", () => {
    const t = new CursorTracker();
    t.addUpdate(update(0xffffffff, 0));
    expect(t.addUpdate(update(1, 0))).toBe(true);
  });
});

describe("cursorScale", () => {
  it("按画面缩放与显示器物理宽度换算", () => {
    // 3840 宽的显示器编码成 1920 宽，显示在 960×600 的区域里（上下有黑边）。
    expect(cursorScale({ width: 960, height: 600 }, 1920, 1080, 3840)).toBe(
      0.25,
    );
    // 不知道显示器宽度时按视频宽度。
    expect(cursorScale({ width: 960, height: 600 }, 1920, 1080, 0)).toBe(0.5);
    expect(cursorScale({ width: 960, height: 600 }, 0, 0, 3840)).toBe(0);
  });
});

describe("cursorBitmap", () => {
  it("缩放尺寸与热点", () => {
    expect(cursorBitmap(shape(1), 0.5, 2)).toEqual({
      width: 16,
      height: 16,
      hotX: 2,
      hotY: 1,
      scale: 0.5,
    });
  });

  it("设备像素不超过 128", () => {
    const b = cursorBitmap(
      { width: 256, height: 128, hotX: 255, hotY: 0 },
      1,
      2,
    );
    expect(b.width * 2).toBeLessThanOrEqual(128);
    expect(b.hotX).toBeLessThan(b.width);
  });

  it("dpr = 3 与分数缩放取整后也不超过 128", () => {
    for (const dpr of [3, 1.35, 2.625]) {
      const b = cursorBitmap(
        { width: 128, height: 128, hotX: 0, hotY: 0 },
        1,
        dpr,
      );
      expect(Math.round(b.width * dpr)).toBeLessThanOrEqual(128);
    }
  });
});
