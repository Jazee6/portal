import { expect, test, vi } from "vitest";
import { getClient, retain } from "./registry";

vi.stubGlobal("location", new URL("https://portal.test/"));

const tick = () => new Promise((r) => setTimeout(r, 0));

test("页面卸载后释放实例；StrictMode 式的卸载再挂载不释放", async () => {
  const a = getClient("p1");
  const release = retain("p1");
  release();
  const again = retain("p1");
  await tick();
  expect(getClient("p1")).toBe(a);
  let disposed = false;
  a.onDispose(() => (disposed = true));
  again();
  await tick();
  expect(disposed).toBe(true);
  expect(getClient("p1")).not.toBe(a);
});
