import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { ORIGIN, startBeacon } from "./beacon";

const SHA = "ab".repeat(32);
const COMMIT = "0123456789abcdef0123456789abcdef01234567";

const withBuild = startBeacon({
  assets: (req) =>
    new URL(req.url).pathname === "/build.json"
      ? Response.json({ commit: COMMIT, sha256: SHA })
      : new Response("not found", { status: 404 }),
});
// SPA 回落：不存在的 build.json 也返回 index.html。
const spaFallback = startBeacon({
  assets: () =>
    new Response("<!doctype html>", {
      headers: { "content-type": "text/html" },
    }),
});
const without = startBeacon();
const all = [withBuild, spaFallback, without];
beforeAll(() => Promise.all(all.map((b) => b.mf.ready)));
afterAll(() => Promise.all(all.map((b) => b.mf.dispose())));

const versionInfo = async (b: (typeof all)[number]) =>
  (await (await b.mf.dispatchFetch(`${ORIGIN}/version.json`)).json()) as Record<
    string,
    unknown
  >;

describe("GET /version.json 的网页哈希", () => {
  it("取自构建写出的 build.json", async () => {
    expect(await versionInfo(withBuild)).toMatchObject({
      webBuildSha256: SHA,
      webCommit: COMMIT,
    });
  });

  it("build.json 不存在（SPA 回落为 index.html）时为空", async () => {
    const body = await versionInfo(spaFallback);
    expect(body.webBuildSha256).toBeUndefined();
    expect(body.webCommit).toBeUndefined();
    expect(body.protocolMax).toMatchObject({ major: 1 });
  });

  it("没有静态资源绑定时为空", async () => {
    const body = await versionInfo(without);
    expect(body.webBuildSha256).toBeUndefined();
    expect(body.webCommit).toBeUndefined();
  });
});
