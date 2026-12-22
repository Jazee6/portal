// 触屏按键条发给终端的内容：xterm 只在收到真实的键盘事件时才换算，这里按 xterm 的规则自己换算。

export interface ShellMods {
  ctrl: boolean;
  alt: boolean;
}

// 给单个字符加上 Ctrl / Alt。Ctrl 没有对应控制字符的字符保持原样。
export function withMods(ch: string, { ctrl, alt }: ShellMods): string {
  let out = ch;
  if (ctrl) {
    if (/^[a-z@[\\\]^_]$/i.test(ch))
      out = String.fromCharCode(ch.toUpperCase().charCodeAt(0) & 0x1f);
    else if (ch === " ") out = "\0";
    else if (ch === "/" || ch === "-") out = "\x1f";
    else if (ch === "?") out = "\x7f";
  }
  return alt ? `\x1b${out}` : out;
}

export type Arrow = "up" | "down" | "right" | "left";
const FINAL: Record<Arrow, string> = {
  up: "A",
  down: "B",
  right: "C",
  left: "D",
};

// 方向键。application 为终端的应用光标键模式（vim、less 等会打开）。
export function arrowSequence(
  arrow: Arrow,
  { ctrl, alt }: ShellMods,
  application: boolean,
): string {
  const mod = 1 + (alt ? 2 : 0) + (ctrl ? 4 : 0);
  if (mod > 1) return `\x1b[1;${mod}${FINAL[arrow]}`;
  return `\x1b${application ? "O" : "["}${FINAL[arrow]}`;
}
