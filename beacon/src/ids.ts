// 标识与令牌：portalId、controllerId、hostToken。

// Crockford base32（小写），去掉了易混淆的 i、l、o、u。
const ALPHABET = "0123456789abcdefghjkmnpqrstvwxyz";

function randomBase32(length: number): string {
  const bytes = crypto.getRandomValues(new Uint8Array(length));
  let out = "";
  for (const b of bytes) out += ALPHABET[b & 31];
  return out;
}

/** portalId：50 bit 随机数，10 个 base32 字符。 */
export function newPortalId(): string {
  return randomBase32(10);
}

const PORTAL_ID_RE = /^[0-9a-hjkmnp-tv-z]{10}$/;

export function isPortalId(value: string): boolean {
  return PORTAL_ID_RE.test(value);
}

/** controllerId：65 bit 随机数，13 个 base32 字符，不会与 "host" 冲突。 */
export function newControllerId(): string {
  return randomBase32(13);
}

/**
 * 限流用的来源：IPv4 用整个地址，IPv6 用 /64 前缀（一个用户通常拿到整个 /64，换地址不算换人）。
 */
export function clientSource(ip: string | undefined): string {
  if (!ip) return "unknown";
  if (!ip.includes(":")) return ip;
  // IPv4 映射地址（::ffff:a.b.c.d）按 IPv4 算。
  const v4 = /^::ffff:(\d+\.\d+\.\d+\.\d+)$/i.exec(ip)?.[1];
  if (v4) return v4;
  const [head = "", tail] = ip.toLowerCase().split("::");
  const left = head ? head.split(":") : [];
  const right = tail ? tail.split(":") : [];
  const zeros = tail === undefined ? 0 : 8 - left.length - right.length;
  const groups = [
    ...left,
    ...Array<string>(Math.max(0, zeros)).fill("0"),
    ...right,
  ];
  const prefix = groups.slice(0, 4).map((g) => g.replace(/^0+(?=.)/, ""));
  return `${prefix.join(":")}::/64`;
}

/** hostToken：256 bit 随机数，base64url 编码。 */
export function newHostToken(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(32));
  return btoa(String.fromCharCode(...bytes))
    .replaceAll("+", "-")
    .replaceAll("/", "_")
    .replace(/=+$/, "");
}

/** Beacon 只保存 hostToken 的 SHA-256（十六进制）。 */
export async function hashToken(token: string): Promise<string> {
  const digest = await crypto.subtle.digest(
    "SHA-256",
    new TextEncoder().encode(token),
  );
  return [...new Uint8Array(digest)]
    .map((b) => b.toString(16).padStart(2, "0"))
    .join("");
}

/** 以常数时间比较两个等长的哈希。 */
export function hashesEqual(a: string, b: string): boolean {
  const ea = new TextEncoder().encode(a);
  const eb = new TextEncoder().encode(b);
  if (ea.byteLength !== eb.byteLength) return false;
  return crypto.subtle.timingSafeEqual(ea, eb);
}
