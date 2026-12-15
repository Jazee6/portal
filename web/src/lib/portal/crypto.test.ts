import { fromBinary, toBinary } from "@bufbuild/protobuf";
import { EnvelopeKind } from "@portal/proto/beacon";
import { HelloSchema, JoinGrantSchema } from "@portal/proto/signal";
import { describe, expect, test } from "vitest";
import cpaceVectors from "../../../../testdata/vectors/cpace-ristretto255.json";
import portalVectors from "../../../../testdata/vectors/portal-v1.json";
import { fromHex as h, toHex } from "./bytes";
import {
  generator,
  generatorString,
  Initiator,
  InvalidShareError,
  isk,
  lvCat,
  oCat,
  respond,
  scalarFromBytes,
  scalarMultVfy,
  transcriptIR,
} from "./cpace";
import {
  aad,
  BadPublicKeyError,
  DecryptError,
  deriveSession,
  ephemeralFromPrivate,
  helloKey,
  joinGrantAad,
  joinKey,
  joinParams,
  newEphemeral,
  open,
  seal,
} from "./crypto";

describe("CPace 草案测试向量", () => {
  const v = cpaceVectors;
  const prs = h(v.PRS);
  const ci = h(v.CI);
  const sid = h(v.sid);

  test("lv_cat 与 o_cat", () => {
    expect(toHex(lvCat(...v.lvCat.args.map(h)))).toBe(v.lvCat.result);
    for (const o of v.oCat) expect(toHex(oCat(h(o.a), h(o.b)))).toBe(o.result);
  });

  test("生成元", async () => {
    expect(toHex(generatorString(prs, ci, sid))).toBe(v.generatorString);
    expect(toHex((await generator(prs, ci, sid)).toBytes())).toBe(v.g);
  });

  test("双方消息、K 与 ISK", async () => {
    const p = { prs, ci, sid, ada: h(v.ADa), adb: h(v.ADb) };
    const a = await Initiator.start(p, scalarFromBytes(h(v.ya)));
    expect(toHex(a.share)).toBe(v.Ya);
    const b = await respond(p, a.share, scalarFromBytes(h(v.yb)));
    expect(toHex(b.yb)).toBe(v.Yb);
    expect(toHex(scalarMultVfy(scalarFromBytes(h(v.ya)), b.yb))).toBe(v.K);
    expect(toHex(transcriptIR(a.share, p.ada, b.yb, p.adb))).toBe(
      v.transcriptIR,
    );
    expect(toHex(b.isk)).toBe(v.iskIR);
    expect(toHex(await a.finish(b.yb))).toBe(v.iskIR);
    expect(toHex(await isk(sid, h(v.K), h(v.transcriptIR)))).toBe(v.iskIR);
  });

  test("scalar_mult_vfy", () => {
    const s = scalarFromBytes(h(v.validScalarMult.s));
    expect(toHex(scalarMultVfy(s, h(v.validScalarMult.X)))).toBe(
      v.validScalarMult.result,
    );
    for (const x of v.invalidPoints) {
      expect(() => scalarMultVfy(s, h(x))).toThrow(InvalidShareError);
    }
  });
});

describe("Portal 共享向量", () => {
  const { keys, helloEnvelope, signalEnvelope, join } = portalVectors;

  test("K_hello 与信令密钥", async () => {
    expect(toHex(await helloKey(h(keys.portalKey)))).toBe(keys.kHello);
    const own = await ephemeralFromPrivate(h(keys.controllerPrivate));
    expect(toHex(own.publicKey)).toBe(keys.controllerPublic);
    const s = await deriveSession(h(keys.portalKey), own, h(keys.hostPublic));
    expect(toHex(s.c2h)).toBe(keys.kC2H);
    expect(toHex(s.h2c)).toBe(keys.kH2C);
    expect(s.verificationCode).toBe(keys.verificationCode);
  });

  test("Hello Envelope", async () => {
    const e = helloEnvelope;
    const additional = aad(EnvelopeKind.HELLO, e.from, e.to);
    expect(toHex(additional)).toBe(e.aad);
    const key = h(keys.kHello);
    const sealed = await seal(key, h(e.plaintext), additional, h(e.nonce));
    expect(toHex(sealed)).toBe(e.payload);
    const hello = fromBinary(HelloSchema, await open(key, sealed, additional));
    expect(hello.displayName).toBe("Alice");
    expect(toHex(hello.publicKey)).toBe(keys.controllerPublic);
  });

  test("SIGNAL Envelope", async () => {
    const e = signalEnvelope;
    const additional = aad(EnvelopeKind.SIGNAL, e.from, e.to);
    expect(toHex(additional)).toBe(e.aad);
    expect(toHex(await open(h(keys.kH2C), h(e.payload), additional))).toBe(
      e.plaintext,
    );
    await expect(
      open(h(keys.kC2H), h(e.payload), additional),
    ).rejects.toThrow();
  });

  test("Join：CPace、K_join 与 sealed_grant", async () => {
    const p = joinParams(
      join.password,
      join.portalId,
      join.nameplate,
      join.controllerId,
    );
    expect(toHex(p.ci)).toBe(join.ci);
    expect(toHex(p.sid)).toBe(join.sid);
    const a = await Initiator.start(p, scalarFromBytes(h(join.ya)));
    expect(toHex(a.share)).toBe(join.Ya);
    const iskA = await a.finish(h(join.Yb));
    expect(toHex(iskA)).toBe(join.isk);
    const k = await joinKey(iskA);
    expect(toHex(k)).toBe(join.kJoin);
    const additional = joinGrantAad(join.controllerId);
    expect(toHex(additional)).toBe(join.grantAad);
    const grant = fromBinary(
      JoinGrantSchema,
      await open(k, h(join.sealedGrant), additional),
    );
    expect(grant.portalId).toBe(join.portalId);
    expect(toHex(toBinary(JoinGrantSchema, grant))).toBe(join.grant);
  });

  test("密码错误时解不开 sealed_grant", async () => {
    const p = joinParams(
      "000000",
      join.portalId,
      join.nameplate,
      join.controllerId,
    );
    const a = await Initiator.start(p, scalarFromBytes(h(join.ya)));
    const k = await joinKey(await a.finish(h(join.Yb)));
    await expect(
      open(k, h(join.sealedGrant), joinGrantAad(join.controllerId)),
    ).rejects.toThrow();
  });
});

describe("异常输入", () => {
  const join = portalVectors.join;

  test("Initiator.finish 遇到无效 Yb 返回 rejected Promise", async () => {
    const p = joinParams(
      join.password,
      join.portalId,
      join.nameplate,
      join.controllerId,
    );
    const a = await Initiator.start(p, scalarFromBytes(h(join.ya)));
    const r = a.finish(new Uint8Array(32));
    expect(r).toBeInstanceOf(Promise);
    await expect(r).rejects.toThrow(InvalidShareError);
  });

  test("deriveSession 拒绝全零与截断的 X25519 公钥", async () => {
    const own = await newEphemeral();
    const key = new Uint8Array(32).fill(7);
    await expect(deriveSession(key, own, new Uint8Array(32))).rejects.toThrow(
      BadPublicKeyError,
    );
    await expect(
      deriveSession(key, own, new Uint8Array(31).fill(9)),
    ).rejects.toThrow(BadPublicKeyError);
  });

  test("截断密文与篡改 AAD 解不开", async () => {
    const k = new Uint8Array(32).fill(3);
    const ad = aad(EnvelopeKind.HELLO, "a", "b");
    const sealed = await seal(k, new Uint8Array([1, 2, 3]), ad);
    await expect(open(k, sealed.subarray(0, 10), ad)).rejects.toThrow(
      DecryptError,
    );
    await expect(
      open(k, sealed, aad(EnvelopeKind.HELLO, "a", "c")),
    ).rejects.toThrow(DecryptError);
  });
});
