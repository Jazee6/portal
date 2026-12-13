// 网页产物（web/dist/client）的哈希：写出 SHA256SUMS（sha256sum 格式，按路径排序）与 build.json。
// build.json 的 sha256 是 SHA256SUMS 本身的 SHA-256，Beacon 经 /version.json 公布它和构建所用的提交。
// 用法：bun scripts/web-hash.ts <dist/client 目录>
import { createHash } from "node:crypto";
import { readFileSync, readdirSync, writeFileSync } from "node:fs";
import { join, relative, sep } from "node:path";

export const SUMS_FILE = "SHA256SUMS";
export const BUILD_FILE = "build.json";

/** 不参与哈希的文件：哈希结果本身，以及 .assetsignore 里不会上传的文件。 */
function ignored(dir: string): Set<string> {
  const names = new Set([SUMS_FILE, BUILD_FILE, ".assetsignore"]);
  try {
    for (const line of readFileSync(join(dir, ".assetsignore"), "utf8").split(
      "\n",
    )) {
      const name = line.trim();
      if (name && !name.startsWith("#")) names.add(name);
    }
  } catch {
    // 没有 .assetsignore
  }
  return names;
}

function walk(dir: string, root: string, skip: Set<string>, out: string[]) {
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    const rel = relative(root, path).split(sep).join("/");
    if (skip.has(rel)) continue;
    if (entry.isDirectory()) walk(path, root, skip, out);
    else if (entry.isFile()) out.push(rel);
  }
}

const sha256 = (data: Uint8Array | string) =>
  createHash("sha256").update(data).digest("hex");

/** 按字节序排序的 "<hex>  <path>" 行，每行以 \n 结尾。 */
export function sums(dir: string): string {
  const files: string[] = [];
  walk(dir, dir, ignored(dir), files);
  files.sort((a, b) => Buffer.compare(Buffer.from(a), Buffer.from(b)));
  return files
    .map((f) => `${sha256(readFileSync(join(dir, f)))}  ${f}\n`)
    .join("");
}

function git(args: string[]): string {
  const r = Bun.spawnSync(["git", ...args], { stderr: "ignore" });
  return r.exitCode === 0 ? r.stdout.toString().trim() : "";
}

/** 构建所用的提交。Workers Builds 与 GitHub Actions 给出环境变量；本地取 HEAD，工作区有改动时加 -dirty。 */
function commit(): string {
  const env = process.env.WORKERS_CI_COMMIT_SHA || process.env.GITHUB_SHA;
  if (env) return env;
  const head = git(["rev-parse", "HEAD"]);
  if (!head) return "";
  return git(["status", "--porcelain"]) ? `${head}-dirty` : head;
}

if (import.meta.main) {
  const dir = process.argv[2];
  if (!dir) {
    console.error("用法：bun scripts/web-hash.ts <dist/client 目录>");
    process.exit(2);
  }
  const list = sums(dir);
  const build = { commit: commit(), sha256: sha256(list) };
  writeFileSync(join(dir, SUMS_FILE), list);
  writeFileSync(join(dir, BUILD_FILE), JSON.stringify(build) + "\n");
  console.log(`web ${build.sha256} (${build.commit || "unknown commit"})`);
}
