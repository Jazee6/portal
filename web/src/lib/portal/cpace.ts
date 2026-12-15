// CPace（draft-irtf-cfrg-cpace-21）的 ristretto255 + SHA-512 套件，发起方 / 响应方模式。
// 与 Host 的 host/internal/crypto/cpace 逐项对应，参数取法见 docs/protocol.md §5。
import { ristretto255, ristretto255_hasher } from "@noble/curves/ed25519.js";
import { type Bytes, concat, copy, randomBytes, utf8 } from "./bytes";

const Point = ristretto255.Point;
const ORDER = Point.Fn.ORDER;

export const DSI = "CPaceRistretto255";
const S_IN_BYTES = 128;

export class InvalidShareError extends Error {
  constructor() {
    super("cpace: invalid share");
  }
}

// LEB128 长度前缀。
export function prependLen(data: Uint8Array): Bytes {
  const len: number[] = [];
  let n = data.length;
  do {
    len.push(n < 128 ? n : (n & 0x7f) | 0x80);
    n >>>= 7;
  } while (n > 0);
  return concat(Uint8Array.from(len), data);
}

export function lvCat(...args: Uint8Array[]): Bytes {
  return concat(...args.map(prependLen));
}

// 有序拼接：字典序较大者在前，前缀 "oc"。
export function oCat(a: Uint8Array, b: Uint8Array): Bytes {
  return compare(a, b) > 0
    ? concat(utf8("oc"), a, b)
    : concat(utf8("oc"), b, a);
}

function compare(a: Uint8Array, b: Uint8Array): number {
  for (let i = 0; i < Math.min(a.length, b.length); i++) {
    if (a[i] !== b[i]) return a[i]! - b[i]!;
  }
  return a.length - b.length;
}

export function generatorString(
  prs: Uint8Array,
  ci: Uint8Array,
  sid: Uint8Array,
): Bytes {
  const zpad = Math.max(
    0,
    S_IN_BYTES - 1 - prependLen(prs).length - prependLen(utf8(DSI)).length,
  );
  return lvCat(utf8(DSI), prs, new Uint8Array(zpad), ci, sid);
}

async function sha512(data: Bytes): Promise<Bytes> {
  return new Uint8Array(await crypto.subtle.digest("SHA-512", data));
}

export async function generator(
  prs: Uint8Array,
  ci: Uint8Array,
  sid: Uint8Array,
) {
  // deriveToCurve 是 RFC 9496 的元素派生（与 Host 的 SetUniformBytes 相同）。
  return ristretto255_hasher.deriveToCurve!(
    await sha512(generatorString(prs, ci, sid)),
  );
}

export function transcriptIR(
  ya: Uint8Array,
  ada: Uint8Array,
  yb: Uint8Array,
  adb: Uint8Array,
): Bytes {
  return concat(lvCat(ya, ada), lvCat(yb, adb));
}

export function isk(
  sid: Uint8Array,
  k: Uint8Array,
  transcript: Uint8Array,
): Promise<Bytes> {
  return sha512(concat(lvCat(utf8(DSI + "_ISK"), sid, k), transcript));
}

// 标量以小端序字节表示。
export function scalarFromBytes(b: Uint8Array): bigint {
  let n = 0n;
  for (let i = b.length - 1; i >= 0; i--) n = (n << 8n) | BigInt(b[i]!);
  return n % ORDER;
}

// 解码 x 并乘以 y；x 无法解码或结果为单位元时抛出 InvalidShareError。
export function scalarMultVfy(y: bigint, x: Uint8Array): Bytes {
  let p;
  try {
    p = Point.fromBytes(x);
  } catch {
    throw new InvalidShareError();
  }
  if (p.is0()) throw new InvalidShareError();
  const k = p.multiply(y);
  if (k.is0()) throw new InvalidShareError();
  return copy(k.toBytes());
}

// 均匀随机的非零标量。
export function sampleScalar(): bigint {
  for (;;) {
    const s = scalarFromBytes(randomBytes(64));
    if (s !== 0n) return s;
  }
}

export interface Params {
  prs: Uint8Array;
  ci: Uint8Array;
  sid: Uint8Array;
  ada?: Uint8Array;
  adb?: Uint8Array;
}

const empty = new Uint8Array(0);

// 发起方 A。
export class Initiator {
  private constructor(
    private readonly p: Params,
    private readonly y: bigint,
    readonly share: Bytes,
  ) {}

  static async start(p: Params, y: bigint = sampleScalar()) {
    const g = await generator(p.prs, p.ci, p.sid);
    return new Initiator(p, y, copy(g.multiply(y).toBytes()));
  }

  // 收到响应方的 Yb 后计算 ISK。
  async finish(yb: Uint8Array): Promise<Bytes> {
    const k = scalarMultVfy(this.y, yb);
    return isk(
      this.p.sid,
      k,
      transcriptIR(this.share, this.p.ada ?? empty, yb, this.p.adb ?? empty),
    );
  }
}

// 响应方 B（网页端只在测试中用到）。
export async function respond(
  p: Params,
  ya: Uint8Array,
  y: bigint = sampleScalar(),
): Promise<{ yb: Bytes; isk: Bytes }> {
  const k = scalarMultVfy(y, ya);
  const g = await generator(p.prs, p.ci, p.sid);
  const yb = copy(g.multiply(y).toBytes());
  return {
    yb,
    isk: await isk(
      p.sid,
      k,
      transcriptIR(ya, p.ada ?? empty, yb, p.adb ?? empty),
    ),
  };
}
