import { describe, expect, it } from "vitest";
import {
  hashToken,
  isPortalId,
  newControllerId,
  newHostToken,
  newPortalId,
} from "./ids";

describe("ids", () => {
  it("portalId 为 10 个 Crockford base32 字符", () => {
    for (let i = 0; i < 100; i++) expect(isPortalId(newPortalId())).toBe(true);
    expect(isPortalId("abcdefghij")).toBe(false); // 含 i
    expect(isPortalId("ABCDEFGH12")).toBe(false);
    expect(isPortalId("012345678")).toBe(false);
  });

  it("controllerId 不会是 host", () => {
    expect(newControllerId()).toMatch(/^[0-9a-hjkmnp-tv-z]{13}$/);
  });

  it("hostToken 为 256 bit base64url，哈希为 SHA-256 十六进制", async () => {
    const token = newHostToken();
    expect(token).toMatch(/^[A-Za-z0-9_-]{43}$/);
    expect(await hashToken("abc")).toBe(
      "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
    );
  });
});
