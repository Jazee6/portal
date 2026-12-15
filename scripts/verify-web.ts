// 核对线上网页与本地构建是否逐字节一致。先在要核对的提交上本地构建：
//   git checkout <webCommit> && bun install --frozen-lockfile && bun run --filter @portal/web build
// 再运行：bun scripts/verify-web.ts [源站，默认 https://portal.vuiki.com]
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";

const DIST = join(import.meta.dir, "../web/dist/client");
const origin = (process.argv[2] ?? "https://portal.vuiki.com").replace(
  /\/+$/,
  "",
);

const sha256 = (data: Uint8Array | string) =>
  createHash("sha256").update(data).digest("hex");

let local: { commit: string; sha256: string };
let sums: string;
try {
  local = JSON.parse(readFileSync(join(DIST, "build.json"), "utf8"));
  sums = readFileSync(join(DIST, "SHA256SUMS"), "utf8");
} catch {
  console.error("没有找到本地构建，先运行 bun run --filter @portal/web build");
  process.exit(2);
}

async function get(path: string): Promise<Uint8Array> {
  const res = await fetch(origin + path, {
    headers: { "cache-control": "no-cache" },
  });
  if (!res.ok) throw new Error(`${path}: HTTP ${res.status}`);
  return new Uint8Array(await res.arrayBuffer());
}

let failed = false;
const fail = (msg: string) => {
  failed = true;
  console.log(`✗ ${msg}`);
};

const info = JSON.parse(new TextDecoder().decode(await get("/version.json")));
console.log(`本地  ${local.sha256}  ${local.commit}`);
console.log(
  `线上  ${info.webBuildSha256 ?? "(无)"}  ${info.webCommit ?? "(无)"}`,
);
if (info.webBuildSha256 !== local.sha256)
  fail("/version.json 公布的哈希与本地构建不同");
if (info.webCommit && info.webCommit !== local.commit.replace(/-dirty$/, "")) {
  console.log(
    "! 线上与本地不是同一个提交，哈希不同是正常的；切到线上的提交再构建",
  );
}
if (local.commit.endsWith("-dirty")) console.log("! 本地工作区有未提交的改动");

// 线上公布的清单与本地一致，再逐个文件按线上实际返回的字节核对（不只是相信清单）。
if (sha256(await get("/SHA256SUMS")) !== local.sha256)
  fail("线上 /SHA256SUMS 与本地不同");
const lines = sums.split("\n").filter(Boolean);
let ok = 0;
let next = 0;
// 8 个并发下载。
await Promise.all(
  Array.from({ length: 8 }, async () => {
    while (next < lines.length) {
      const line = lines[next++]!;
      const [hash, path] = [line.slice(0, 64), line.slice(66)];
      try {
        const got = sha256(await get(`/${path}`));
        if (got === hash) ok++;
        else fail(`${path}：线上 ${got}`);
      } catch (e) {
        fail(String((e as Error).message));
      }
    }
  }),
);
console.log(`${ok} / ${lines.length} 个文件一致`);
if (failed) process.exit(1);
console.log("✓ 线上网页与本地构建一致");
