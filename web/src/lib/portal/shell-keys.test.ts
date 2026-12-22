import { describe, expect, it } from "vitest";
import { arrowSequence, withMods } from "./shell-keys";

const none = { ctrl: false, alt: false };
const ctrl = { ctrl: true, alt: false };
const alt = { ctrl: false, alt: true };

describe("withMods", () => {
  it("没有修饰键时原样返回", () => {
    expect(withMods("c", none)).toBe("c");
  });
  it("Ctrl 换算成控制字符，不分大小写", () => {
    expect(withMods("c", ctrl)).toBe("\x03");
    expect(withMods("C", ctrl)).toBe("\x03");
    expect(withMods("[", ctrl)).toBe("\x1b");
    expect(withMods("\\", ctrl)).toBe("\x1c");
    expect(withMods("]", ctrl)).toBe("\x1d");
    expect(withMods(" ", ctrl)).toBe("\0");
    expect(withMods("/", ctrl)).toBe("\x1f");
  });
  it("Ctrl 没有对应控制字符时保持原样", () => {
    expect(withMods("1", ctrl)).toBe("1");
    expect(withMods("中", ctrl)).toBe("中");
  });
  it("Alt 加 ESC 前缀，可以和 Ctrl 叠加", () => {
    expect(withMods("b", alt)).toBe("\x1bb");
    expect(withMods("c", { ctrl: true, alt: true })).toBe("\x1b\x03");
  });
});

describe("arrowSequence", () => {
  it("跟随应用光标键模式", () => {
    expect(arrowSequence("up", none, false)).toBe("\x1b[A");
    expect(arrowSequence("up", none, true)).toBe("\x1bOA");
  });
  it("带修饰键时用 CSI 1;n 形式，不管模式", () => {
    expect(arrowSequence("left", ctrl, true)).toBe("\x1b[1;5D");
    expect(arrowSequence("right", alt, false)).toBe("\x1b[1;3C");
  });
});
