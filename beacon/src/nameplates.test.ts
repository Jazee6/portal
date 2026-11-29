import { describe, expect, it } from "vitest";
import { chooseNameplate, secureRandomInt } from "./nameplates";

const all = (lo: number, hi: number) =>
  Array.from({ length: hi - lo + 1 }, (_, i) => String(lo + i));

describe("chooseNameplate", () => {
  it("空闲时从 1 位开始", () => {
    expect(chooseNameplate(new Set(), secureRandomInt)).toMatch(/^[1-9]$/);
  });

  it("1 位占用过半后扩展到 2 位", () => {
    const occupied = new Set(["1", "2", "3", "4", "5"]);
    expect(chooseNameplate(occupied, secureRandomInt)).toMatch(/^[1-9][0-9]$/);
  });

  it("不会选中已占用的编号，也不会有前导零", () => {
    const occupied = new Set(["1", "2", "3", "4"]);
    for (let i = 0; i < 200; i++) {
      const n = chooseNameplate(occupied, secureRandomInt)!;
      expect(occupied.has(n)).toBe(false);
      expect(n).toMatch(/^[1-9]$/);
    }
  });

  it("最高位几乎占满时仍能找到空位，全满时返回 null", () => {
    const occupied = new Set([...all(1, 999), ...all(1000, 9999)]);
    occupied.delete("4321");
    expect(chooseNameplate(occupied, () => 0)).toBe("4321");
    occupied.add("4321");
    expect(chooseNameplate(occupied, secureRandomInt)).toBeNull();
  });
});

describe("secureRandomInt", () => {
  it("落在 [0, n) 内", () => {
    for (let i = 0; i < 1000; i++) {
      const v = secureRandomInt(7);
      expect(v).toBeGreaterThanOrEqual(0);
      expect(v).toBeLessThan(7);
    }
  });
});
