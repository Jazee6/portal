import { execFileSync } from "node:child_process";
import { mkdirSync } from "node:fs";
import { fileURLToPath } from "node:url";

// 用 wrangler 打包 Worker（与部署时同一套打包逻辑），供 Miniflare 加载。
export const BUILD_DIR = fileURLToPath(
  new URL("../.wrangler/test-build", import.meta.url),
);

export default function setup() {
  const cwd = fileURLToPath(new URL("..", import.meta.url));
  // wrangler.jsonc 的 assets.directory 由 Vite 插件提供，这里给一个空目录。
  const assets = fileURLToPath(
    new URL("../.wrangler/test-assets", import.meta.url),
  );
  mkdirSync(assets, { recursive: true });
  execFileSync(
    "wrangler",
    [
      "deploy",
      "--dry-run",
      "-c",
      "../wrangler.jsonc",
      "--outdir",
      BUILD_DIR,
      "--assets",
      assets,
    ],
    {
      cwd,
      stdio: "pipe",
      env: { ...process.env, WRANGLER_SEND_METRICS: "false" },
    },
  );
}
