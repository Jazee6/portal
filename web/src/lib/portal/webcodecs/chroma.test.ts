import { describe, expect, it } from "vitest";
import { auxHeight, auxNewer, interleave } from "./chroma";

describe("4:4:4 拼合", () => {
  it("辅助帧的高度与 Host 一致", () => {
    // 与 host/internal/desktop/aux_test.go 的 TestAuxHeight 相同。
    for (const [h, want] of [
      [1600, 2144],
      [1440, 1920],
      [1080, 1440],
      [900, 1200],
      [2160, 2880],
      [2, 16],
    ])
      expect(auxHeight(h)).toBe(want);
  });

  it("辅助帧晚于主码流帧才适用（32 位回绕）", () => {
    expect(auxNewer(1000, 999)).toBe(true);
    expect(auxNewer(999, 1000)).toBe(false);
    expect(auxNewer(1000, 1000)).toBe(false);
    expect(auxNewer(5, 0xffff_fff0)).toBe(true);
    expect(auxNewer(0xffff_fff0, 5)).toBe(false);
  });

  it("I420 的 U、V 平面按 NV12 的顺序交错", () => {
    // 4×2 的 UV：U 平面每行 2 个、行距 3；V 平面同样。
    const data = new Uint8Array([
      1,
      2,
      0,
      3,
      4,
      0, // U
      5,
      6,
      0,
      7,
      8,
      0, // V
    ]);
    const out = interleave(
      data,
      { offset: 0, stride: 3 },
      { offset: 6, stride: 3 },
      4,
      2,
    );
    expect([...out]).toEqual([1, 5, 2, 6, 3, 7, 4, 8]);
  });
});
