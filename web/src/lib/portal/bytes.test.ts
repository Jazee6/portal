import { describe, expect, test } from "vitest";
import { equal, fromBase64Url, toBase64Url } from "./bytes";

describe("bytes", () => {
  test("base64url 往返，大数组不栈溢出", () => {
    const big = new Uint8Array(200_000).map((_, i) => i * 31);
    const s = toBase64Url(big);
    expect(s).not.toMatch(/[+/=]/);
    expect(equal(fromBase64Url(s)!, big)).toBe(true);
  });

  test("非法 base64url 返回 null", () => {
    expect(fromBase64Url("a+b")).toBeNull();
    expect(fromBase64Url("a")).toBeNull();
  });
});
