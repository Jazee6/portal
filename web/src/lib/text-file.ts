// 文本文件的解码与编码：判断是不是 UTF-8 文本，并在保存时还原原来的换行符与 BOM。
// 编辑器内部一律用 "\n"。

export interface TextFile {
  text: string;
  eol: "\n" | "\r\n";
  bom: boolean;
  // 换行符混用时的原文（未统一换行），保存时让没改过的行保持原样。
  mixed?: string;
}

const BOM = [0xef, 0xbb, 0xbf];

// decodeText 把字节解码为文本；含 NUL 或不是合法 UTF-8 时返回 null（当作二进制）。
export function decodeText(bytes: Uint8Array): TextFile | null {
  if (bytes.includes(0)) return null;
  const bom = BOM.every((b, i) => bytes[i] === b);
  let text: string;
  try {
    text = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(
      bom ? bytes.subarray(3) : bytes,
    );
  } catch {
    return null;
  }
  // 逐个查找计数：split 会为 5 MiB 的文本一次分配出巨大的数组。
  const crlf = count(text, "\r\n");
  const lf = count(text, "\n") - crlf;
  const eol = crlf > 0 && crlf >= lf ? "\r\n" : "\n";
  const f: TextFile = { text: text.replace(/\r\n/g, "\n"), eol, bom };
  if (crlf > 0 && lf > 0) f.mixed = text;
  return f;
}

// restoreEols 给换行符混用的文件还原换行符：开头与结尾没改过的行用原来的，中间改过的用占多数的那种。
function restoreEols(text: string, mixed: string, eol: string): string {
  const lines = text.split("\n");
  const old = mixed.split("\n").map((l, i, all) => {
    const cr = i < all.length - 1 && l.endsWith("\r");
    return { text: cr ? l.slice(0, -1) : l, eol: cr ? "\r\n" : "\n" };
  });
  const n = Math.min(lines.length, old.length);
  let head = 0;
  while (head < n && lines[head] === old[head].text) head++;
  let tail = 0;
  while (
    tail < n - head &&
    lines[lines.length - 1 - tail] === old[old.length - 1 - tail].text
  )
    tail++;
  const shift = old.length - lines.length;
  let out = "";
  for (const [i, line] of lines.entries()) {
    out += line;
    if (i === lines.length - 1) break;
    if (i < head) out += old[i].eol;
    else if (i >= lines.length - tail) out += old[i + shift].eol;
    // 行数没变：同一行就是原来那行。
    else out += shift === 0 ? old[i].eol : eol;
  }
  return out;
}

// encodeText 把编辑器里的文本（"\n" 换行）按原来的换行符与 BOM 编码。
export function encodeText(
  text: string,
  f: Pick<TextFile, "eol" | "bom" | "mixed">,
) {
  let content = text;
  if (f.mixed !== undefined) content = restoreEols(text, f.mixed, f.eol);
  else if (f.eol !== "\n") content = text.replace(/\n/g, f.eol);
  const body = new TextEncoder().encode(content);
  if (!f.bom) return body;
  const out = new Uint8Array(body.length + 3);
  out.set(BOM);
  out.set(body, 3);
  return out;
}

function count(s: string, sub: string): number {
  let n = 0;
  for (let i = s.indexOf(sub); i !== -1; i = s.indexOf(sub, i + sub.length))
    n++;
  return n;
}
