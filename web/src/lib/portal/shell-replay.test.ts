import { describe, expect, test } from "vitest";
import { ShellReplay } from "./shell-replay";

// 模拟 term.write：先排队，parse 时才依次解析并回调。
function fakeTerm() {
  const queue: [Uint8Array, (() => void) | undefined][] = [];
  return {
    write: (b: Uint8Array, cb?: () => void) => void queue.push([b, cb]),
    parse() {
      const [b, cb] = queue.shift()!;
      cb?.();
      return b.length;
    },
    queue,
  };
}

const DA = "\x1b[?1;2c";

describe("ShellReplay", () => {
  test("重放解析完之前丢弃自动应答，之后照常发送", () => {
    const r = new ShellReplay();
    const term = fakeTerm();
    r.text("replay:10");
    r.write(new Uint8Array(6), term.write);
    r.write(new Uint8Array(7), term.write);
    expect(term.queue.map(([b]) => b.length)).toEqual([6, 4, 3]);
    expect(r.drops(DA)).toBe(true);
    term.parse();
    expect(r.drops(DA)).toBe(true);
    term.parse();
    // 后面 3 个字节是新输出，其中的查询要应答。
    expect(r.drops(DA)).toBe(false);
  });

  test("没有 replay 消息（首次接入、旧版 Host）时不丢", () => {
    const r = new ShellReplay();
    const term = fakeTerm();
    r.write(new Uint8Array(5), term.write);
    expect(r.drops(DA)).toBe(false);
    r.text("replay:x");
    r.text("other");
    expect(r.drops(DA)).toBe(false);
  });

  test("只丢自动应答，不丢用户的输入", () => {
    const r = new ShellReplay();
    r.text("replay:1");
    for (const s of [
      DA,
      "\x1b[>0;276;0c",
      "\x1b[0n",
      "\x1b[12;40R",
      "\x1b[?2026;2$y",
      "\x1b[8;24;80t",
      "\x1b[I",
      "\x1bP1$r0m\x1b\\",
      "\x1b]11;rgb:0000/0000/0000\x1b\\",
    ])
      expect(r.drops(s), JSON.stringify(s)).toBe(true);
    for (const s of [
      "c",
      "ls\r",
      "\x1b",
      "\x1b[A",
      "\x1bOA",
      "\x1b[15~",
      "\x1b[1;5C",
      "\x1b[Z",
      "\x1b[200~x\x1b[201~",
    ])
      expect(r.drops(s), JSON.stringify(s)).toBe(false);
  });
});
