// 文本文件的解码与编码：判断是不是 UTF-8 文本，并在保存时还原原来的换行符与 BOM。
// 编辑器内部一律用 "\n"。

export interface TextFile {
  text: string;
  eol: "\n" | "\r\n";
  bom: boolean;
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
  return { text: text.replace(/\r\n/g, "\n"), eol, bom };
}

// encodeText 把编辑器里的文本（"\n" 换行）按原来的换行符与 BOM 编码。
export function encodeText(text: string, f: Pick<TextFile, "eol" | "bom">) {
  const body = new TextEncoder().encode(
    f.eol === "\n" ? text : text.replace(/\n/g, f.eol),
  );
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
