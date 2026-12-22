import { describe, expect, it } from "vitest";
import { fromFileList, safeRel } from "./drop";
import { localNames } from "./save";

const file = (name: string, rel = "") =>
  Object.assign(new File(["x"], name), { webkitRelativePath: rel });

describe("safeRel", () => {
  it("拒绝空段、. 、..、反斜杠与 NUL", () => {
    expect(safeRel("a/b.txt")).toBe(true);
    for (const bad of ["", "a//b", "./a", "a/../b", "..", "a\\b", "a\0"])
      expect(safeRel(bad)).toBe(false);
  });

  it("fromFileList 跳过不合法的相对路径", () => {
    const list = [file("a.txt", "dir/a.txt"), file("b.txt", "dir/../b.txt")];
    const p = fromFileList(list as unknown as FileList);
    expect(p.files.map((f) => f.rel)).toEqual(["dir/a.txt"]);
    expect(p.skipped).toBe(1);
  });
});

describe("localNames", () => {
  it("替换 Windows 不允许的字符，重名的加序号", async () => {
    const names = ["foo.zip", "FOO.zip", "a:b?.txt", "x. "];
    expect(await localNames(names, async () => false)).toEqual([
      "foo.zip",
      "FOO (1).zip",
      "a_b_.txt",
      "x",
    ]);
  });
});
