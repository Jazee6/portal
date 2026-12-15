// 信令的密钥派生与 Envelope 加解密，格式见 docs/protocol.md §2、§3、§5。
// 只用 WebCrypto 标准原语：HKDF-SHA256、AES-256-GCM、X25519。
import { EnvelopeKind } from "@portal/proto/beacon";
import {
  type Bytes,
  concat,
  copy,
  fromBase64Url,
  randomBytes,
  utf8,
} from "./bytes";
import { lvCat, type Params } from "./cpace";

export const HOST_ID = "host";
export const KEY_SIZE = 32;
export const NONCE_SIZE = 12;

export class DecryptError extends Error {
  constructor() {
    super("crypto: decryption failed");
  }
}

export class BadPublicKeyError extends Error {
  constructor() {
    super("crypto: invalid public key");
  }
}

async function hkdf(
  ikm: Bytes,
  salt: Bytes,
  info: string,
  length: number,
): Promise<Bytes> {
  const key = await crypto.subtle.importKey("raw", ikm, "HKDF", false, [
    "deriveBits",
  ]);
  const bits = await crypto.subtle.deriveBits(
    { name: "HKDF", hash: "SHA-256", salt, info: utf8(info) },
    key,
    length * 8,
  );
  return new Uint8Array(bits);
}

const none = new Uint8Array(0);

export function helloKey(portalKey: Bytes): Promise<Bytes> {
  return hkdf(portalKey, none, "portal/hello", KEY_SIZE);
}

export function aad(kind: EnvelopeKind, from: string, to: string): Bytes {
  return utf8(`portal/v1|${kind}|${from}|${to}`);
}

function aesKey(key: Bytes, usage: KeyUsage) {
  return crypto.subtle.importKey("raw", key, "AES-GCM", false, [usage]);
}

// nonce ‖ 密文 ‖ tag。
export async function seal(
  key: Bytes,
  plaintext: Bytes,
  additionalData: Bytes,
  nonce: Bytes = randomBytes(NONCE_SIZE),
): Promise<Bytes> {
  const ct = await crypto.subtle.encrypt(
    { name: "AES-GCM", iv: nonce, additionalData },
    await aesKey(key, "encrypt"),
    plaintext,
  );
  return concat(nonce, new Uint8Array(ct));
}

export async function open(
  key: Bytes,
  sealed: Uint8Array,
  additionalData: Bytes,
): Promise<Bytes> {
  if (sealed.length < NONCE_SIZE + 16) throw new DecryptError();
  try {
    const pt = await crypto.subtle.decrypt(
      {
        name: "AES-GCM",
        iv: copy(sealed.subarray(0, NONCE_SIZE)),
        additionalData,
      },
      await aesKey(key, "decrypt"),
      copy(sealed.subarray(NONCE_SIZE)),
    );
    return new Uint8Array(pt);
  } catch {
    throw new DecryptError();
  }
}

export interface Ephemeral {
  privateKey: CryptoKey;
  publicKey: Bytes;
}

export async function newEphemeral(): Promise<Ephemeral> {
  const pair = (await crypto.subtle.generateKey({ name: "X25519" }, false, [
    "deriveBits",
  ])) as CryptoKeyPair;
  return {
    privateKey: pair.privateKey,
    publicKey: new Uint8Array(
      await crypto.subtle.exportKey("raw", pair.publicKey),
    ),
  };
}

// 由原始 32 字节私钥导入（仅用于测试向量）。
export async function ephemeralFromPrivate(raw: Bytes): Promise<Ephemeral> {
  const pkcs8 = concat(
    Uint8Array.from([
      0x30, 0x2e, 0x02, 0x01, 0x00, 0x30, 0x05, 0x06, 0x03, 0x2b, 0x65, 0x6e,
      0x04, 0x22, 0x04, 0x20,
    ]),
    raw,
  );
  const privateKey = await crypto.subtle.importKey(
    "pkcs8",
    pkcs8,
    { name: "X25519" },
    true,
    ["deriveBits"],
  );
  const jwk = await crypto.subtle.exportKey("jwk", privateKey);
  return { privateKey, publicKey: fromBase64Url(jwk.x!)! };
}

export interface Session {
  c2h: Bytes;
  h2c: Bytes;
  verificationCode: string;
}

// 由 portalKey、自己的临时私钥与对方的临时公钥派生信令密钥。ownIsHost 只在测试中为 true。
export async function deriveSession(
  portalKey: Bytes,
  own: Ephemeral,
  peerPublic: Uint8Array,
  ownIsHost = false,
): Promise<Session> {
  let s: Bytes;
  try {
    const peer = await crypto.subtle.importKey(
      "raw",
      copy(peerPublic),
      { name: "X25519" },
      false,
      [],
    );
    s = new Uint8Array(
      await crypto.subtle.deriveBits(
        { name: "X25519", public: peer },
        own.privateKey,
        256,
      ),
    );
  } catch {
    throw new BadPublicKeyError();
  }
  if (s.every((v) => v === 0)) throw new BadPublicKeyError();
  const [cPub, hPub] = ownIsHost
    ? [peerPublic, own.publicKey]
    : [own.publicKey, peerPublic];
  const salt = new Uint8Array(
    await crypto.subtle.digest("SHA-256", concat(cPub, hPub)),
  );
  const ikm = concat(portalKey, s);
  let c2h: Bytes, h2c: Bytes, vc: Bytes;
  try {
    [c2h, h2c, vc] = await Promise.all([
      hkdf(ikm, salt, "portal/signal/c2h", KEY_SIZE),
      hkdf(ikm, salt, "portal/signal/h2c", KEY_SIZE),
      hkdf(ikm, salt, "portal/vc", 4),
    ]);
  } finally {
    // 尽力清零：共享秘密与 ikm 用完即弃。
    s.fill(0);
    ikm.fill(0);
  }
  const code = new DataView(vc.buffer).getUint32(0) % 10000;
  return { c2h, h2c, verificationCode: String(code).padStart(4, "0") };
}

export function joinParams(
  password: string,
  portalId: string,
  nameplate: string,
  controllerId: string,
): Params {
  return {
    prs: utf8(password),
    ci: lvCat(utf8("portal/v1/join"), utf8(portalId), utf8(nameplate)),
    sid: utf8(controllerId),
  };
}

export function joinKey(isk: Bytes): Promise<Bytes> {
  return hkdf(isk, none, "portal/join", KEY_SIZE);
}

export function joinGrantAad(controllerId: string): Bytes {
  return aad(EnvelopeKind.JOIN, HOST_ID, controllerId);
}
