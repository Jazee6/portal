import { beforeEach, describe, expect, test, vi } from "vitest";
import { randomBytes, toBase64Url } from "./bytes";
import * as storage from "./storage";

class ThrowingStorage {
  getItem(): string | null {
    throw new DOMException("denied", "SecurityError");
  }
  setItem() {
    throw new DOMException("full", "QuotaExceededError");
  }
  removeItem() {
    throw new DOMException("denied", "SecurityError");
  }
}

describe("storage", () => {
  beforeEach(() => {
    vi.stubGlobal("sessionStorage", new ThrowingStorage());
  });

  test("sessionStorage 不可用时退回内存，不抛错", () => {
    const key = randomBytes(32);
    storage.save("p1", { portalKey: key, displayName: "Alice" });
    expect(storage.load("p1")).toEqual({
      portalKey: key,
      displayName: "Alice",
      resumeToken: undefined,
    });
    storage.update("p1", { resumeToken: new Uint8Array([1, 2]) });
    expect(storage.load("p1")?.resumeToken).toEqual(new Uint8Array([1, 2]));
    storage.forget("p1");
    expect(storage.load("p1")).toBeNull();
  });
});

describe("takeFragment", () => {
  beforeEach(() => {
    vi.stubGlobal("sessionStorage", new ThrowingStorage());
    vi.stubGlobal("history", { state: null, replaceState: vi.fn() });
  });

  test("同一 portalKey 保留续连凭据，新 key 作废它", () => {
    const key = randomBytes(32);
    storage.save("p2", {
      portalKey: key,
      displayName: "A",
      resumeToken: new Uint8Array([9]),
    });
    vi.stubGlobal("location", {
      hash: "#" + toBase64Url(key),
      pathname: "/p/p2",
      search: "",
    });
    expect(storage.takeFragment("p2")).toBe(true);
    expect(storage.load("p2")?.resumeToken).toEqual(new Uint8Array([9]));

    const next = randomBytes(32);
    vi.stubGlobal("location", {
      hash: "#" + toBase64Url(next),
      pathname: "/p/p2",
      search: "",
    });
    storage.takeFragment("p2");
    expect(storage.load("p2")).toEqual({
      portalKey: next,
      displayName: "A",
      resumeToken: undefined,
    });

    vi.stubGlobal("location", {
      hash: "#too-short",
      pathname: "/p/p2",
      search: "",
    });
    expect(storage.takeFragment("p2")).toBe(false);
    expect(storage.load("p2")?.portalKey).toEqual(next);
  });
});
