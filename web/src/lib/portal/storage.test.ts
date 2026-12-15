import { beforeEach, describe, expect, test, vi } from "vitest";
import { randomBytes } from "./bytes";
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
