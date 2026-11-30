import type { Context } from "hono";
import runPs1 from "../../scripts/run.ps1";
import runSh from "../../scripts/run.sh";

type Ctx = Context<{ Bindings: Env }>;

/** Release 的版本号（不带 v 前缀）。 */
export const VERSION_RE = /^\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?$/;

export const PLATFORMS: Record<string, readonly string[]> = {
  darwin: ["amd64", "arm64"],
  linux: ["amd64", "arm64"],
  windows: ["amd64", "arm64"],
};

/** Release 中 gzip 压缩的二进制文件名，与 .github/workflows/release.yml 一致。 */
export function assetName(os: string, arch: string): string {
  return `portal-${os}-${arch}${os === "windows" ? ".exe" : ""}.gz`;
}

// 只接受形如 https://host[:port] 的源站，保证代入脚本的值不含引号等特殊字符。
const ORIGIN_RE = /^https?:\/\/[0-9A-Za-z.-]+(?::\d+)?$/;

/**
 * 代入版本号与源站。HOST_VERSION 无效时版本号为空，脚本会提示后退出。
 * 源站用作 /dl 的地址，并在用户没有设置 PORTAL_BEACON 时作为 Host 连接的 Beacon。
 */
export function renderScript(c: Ctx, template: string): Response {
  const origin = new URL(c.req.url).origin;
  if (!ORIGIN_RE.test(origin)) return c.text("invalid origin", 400);
  const version = VERSION_RE.test(c.env.HOST_VERSION) ? c.env.HOST_VERSION : "";
  const body = template
    .replaceAll("__PORTAL_VERSION__", version)
    .replaceAll("__PORTAL_ORIGIN__", origin);
  return c.text(body, 200, { "Cache-Control": "public, max-age=300" });
}

export const runScripts = { sh: runSh, ps1: runPs1 };

/** /dl 重定向的目标；version 为 latest 时指向最新的 Release。 */
export function releaseUrl(env: Env, version: string, file: string): string {
  const base = env.RELEASE_URL.replace(/\/+$/, "");
  return version === "latest"
    ? `${base}/latest/download/${file}`
    : `${base}/download/v${version}/${file}`;
}

export function isVersion(v: string): boolean {
  return v === "latest" || VERSION_RE.test(v);
}
