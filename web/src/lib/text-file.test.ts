import { describe, expect, test } from "vitest";
import { decodeText, encodeText } from "./text-file";

const enc = (s: string) => new TextEncoder().encode(s);

describe("文本文件", () => {
  test.each([
    ["LF", "a\nb\n"],
    ["CRLF", "a\r\nb\r\n"],
    ["结尾没有换行", "a\r\nb"],
    ["空文件", ""],
    ["换行符混用", "a\r\nb\nc\r\n\nd"],
    ["中文", "你好\n世界"],
  ])("%s 原样往返", (_, s) => {
    const f = decodeText(enc(s))!;
    expect(f.text).not.toContain("\r\n");
    expect(encodeText(f.text, f)).toEqual(enc(s));
  });

  test("保留 BOM", () => {
    const bytes = new Uint8Array([0xef, 0xbb, 0xbf, ...enc("x\r\ny")]);
    const f = decodeText(bytes)!;
    expect(f).toEqual({ text: "x\ny", eol: "\r\n", bom: true });
    expect(encodeText(f.text, f)).toEqual(bytes);
  });

  test("编辑后按原来的换行符保存", () => {
    const f = decodeText(enc("a\r\nb"))!;
    expect(encodeText(`${f.text}\nc`, f)).toEqual(enc("a\r\nb\r\nc"));
  });

  test("换行符混用时没改过的行保持原样", () => {
    const f = decodeText(enc("a\r\nb\nc\r\nd\n"))!;
    expect(encodeText("a\nb\nX\nd\n", f)).toEqual(enc("a\r\nb\nX\r\nd\n"));
    expect(encodeText("a\nb\nnew\nc\nd\n", f)).toEqual(
      enc("a\r\nb\nnew\r\nc\r\nd\n"),
    );
    expect(encodeText("a\nd\n", f)).toEqual(enc("a\r\nd\n"));
  });

  test("二进制与非 UTF-8 返回 null", () => {
    expect(decodeText(new Uint8Array([0x61, 0, 0x62]))).toBeNull();
    expect(decodeText(new Uint8Array([0xff, 0xfe, 0x41]))).toBeNull();
  });
});
