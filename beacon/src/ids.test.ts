import { describe, expect, it } from "vitest";
import {
  clientSource,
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

  it("clientSource：IPv4 用整个地址，IPv6 用 /64", () => {
    expect(clientSource("203.0.113.7")).toBe("203.0.113.7");
    expect(clientSource("::ffff:203.0.113.7")).toBe("203.0.113.7");
    expect(clientSource(undefined)).toBe("unknown");
    const a = clientSource("2001:db8:1:2::1");
    expect(a).toBe("2001:db8:1:2::/64");
    expect(clientSource("2001:0DB8:0001:0002:ffff:1:2:3")).toBe(a);
    expect(clientSource("2001:db8:1:3::1")).not.toBe(a);
    expect(clientSource("2001:db8::1")).toBe("2001:db8:0:0::/64");
    expect(clientSource("::1")).toBe("0:0:0:0::/64");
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
