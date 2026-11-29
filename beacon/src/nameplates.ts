// Join Code 编号的选择规则（纯函数，供 NameplateRegistry 使用）。

export const MAX_NAMEPLATE_DIGITS = 4;

// 低位数的占用率达到该比例后扩展到下一位，保证随机选号能很快命中空闲编号。
const EXPAND_RATIO = 0.5;
const RANDOM_TRIES = 16;

export const NAMEPLATE_RE = /^[1-9][0-9]{0,3}$/;

/** digits 位编号的范围（不含前导零）：1 位为 1–9，2 位为 10–99，依此类推。 */
function range(digits: number): { lo: number; size: number } {
  const lo = digits === 1 ? 1 : 10 ** (digits - 1);
  return { lo, size: 10 ** digits - lo };
}

/**
 * 从当前位数中随机选一个空闲编号；占用率过高时扩展到下一位。全部占满时返回 null。
 * randomInt(n) 返回 [0, n) 中的整数。
 */
export function chooseNameplate(
  occupied: ReadonlySet<string>,
  randomInt: (n: number) => number,
): string | null {
  const used = Array.from({ length: MAX_NAMEPLATE_DIGITS + 1 }, () => 0);
  for (const n of occupied) used[n.length]++;
  for (let digits = 1; digits <= MAX_NAMEPLATE_DIGITS; digits++) {
    const { lo, size } = range(digits);
    const limit = digits === MAX_NAMEPLATE_DIGITS ? size : size * EXPAND_RATIO;
    if (used[digits] >= limit) continue;
    for (let i = 0; i < RANDOM_TRIES; i++) {
      const candidate = String(lo + randomInt(size));
      if (!occupied.has(candidate)) return candidate;
    }
    // 随机多次未命中（只会在最高位接近占满时发生）：从随机起点顺序找。
    const start = randomInt(size);
    for (let i = 0; i < size; i++) {
      const candidate = String(lo + ((start + i) % size));
      if (!occupied.has(candidate)) return candidate;
    }
  }
  return null;
}

export function secureRandomInt(n: number): number {
  // 拒绝采样，避免取模偏差。
  const limit = Math.floor(0x1_0000_0000 / n) * n;
  const buf = new Uint32Array(1);
  for (;;) {
    crypto.getRandomValues(buf);
    if (buf[0] < limit) return buf[0] % n;
  }
}
