// 网页产物（web/dist/client）的哈希：写出 SHA256SUMS（sha256sum 格式，按路径排序）与 build.json。
// build.json 的 sha256 是 SHA256SUMS 本身的 SHA-256，Beacon 经 /version.json 公布它和构建所用的提交。
// 用法：bun scripts/web-hash.ts <dist/client 目录>
import { createHash } from "node:crypto";
import { readFileSync, readdirSync, writeFileSync } from "node:fs";
import { join, relative, sep } from "node:path";

export const SUMS_FILE = "SHA256SUMS";
export const BUILD_FILE = "build.json";

type Ignore = (rel: string, dir: boolean) => boolean;

/**
 * 不参与哈希的文件：哈希结果本身、由平台读取而不对外提供的 _headers，以及 .assetsignore 里不会上传的文件。
 * .assetsignore 与 wrangler 一样按 .gitignore 规则读：# 注释、! 取反、/ 开头锚定根目录、
 * / 结尾只匹配目录、不含 / 的模式匹配任意层级，后面的规则覆盖前面的。
 */
export function ignored(dir: string): Ignore {
  const fixed = new Set([SUMS_FILE, BUILD_FILE, ".assetsignore", "_headers"]);
  let text = "";
  try {
    text = readFileSync(join(dir, ".assetsignore"), "utf8");
  } catch {
    // 没有 .assetsignore
  }
  const rules = parseIgnore(text);
  return (rel, isDir) => {
    if (fixed.has(rel)) return true;
    let hit = false;
    for (const r of rules) {
      if (r.dirOnly && !isDir) continue;
      if (r.glob.match(rel)) hit = !r.negate;
    }
    return hit;
  };
}

export function parseIgnore(text: string) {
  const rules: { negate: boolean; dirOnly: boolean; glob: Bun.Glob }[] = [];
  for (const raw of text.split("\n")) {
    let p = raw.trim();
    if (!p || p.startsWith("#")) continue;
    const negate = p.startsWith("!");
    if (negate) p = p.slice(1);
    const dirOnly = p.endsWith("/");
    p = p.replace(/\/+$/, "");
    // 中间或开头带 / 的模式相对根目录，否则匹配任意层级。
    const anchored = p.includes("/");
    p = p.replace(/^\/+/, "");
    if (!p) continue;
    rules.push({
      negate,
      dirOnly,
      glob: new Bun.Glob(anchored ? p : `**/${p}`),
    });
  }
  return rules;
}

function walk(dir: string, root: string, skip: Ignore, out: string[]) {
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    const rel = relative(root, path).split(sep).join("/");
    if (skip(rel, entry.isDirectory())) continue;
    if (entry.isDirectory()) walk(path, root, skip, out);
    else if (entry.isFile()) out.push(rel);
    // 符号链接等会被 wrangler 照样处理或拒绝，哈希里不能悄悄漏掉。
    else throw new Error(`不支持的文件类型：${rel}`);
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
