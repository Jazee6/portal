import { cloudflare } from "@cloudflare/vite-plugin";
import { paraglideVitePlugin } from "@inlang/paraglide-js";
import tailwindcss from "@tailwindcss/vite";
import { tanstackRouter } from "@tanstack/router-plugin/vite";
import react from "@vitejs/plugin-react";
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { defineConfig, type Plugin } from "vite";

// Beacon 以文本导入 scripts/ 下的 run 脚本；wrangler 打包时由 wrangler.jsonc 的 rules 处理。
function textScripts(): Plugin {
  return {
    name: "portal:text-scripts",
    enforce: "pre",
    load(id) {
      if (/\.(sh|ps1)$/.test(id)) {
        return `export default ${JSON.stringify(readFileSync(id, "utf8"))};`;
      }
    },
  };
}

function git(args: string[]): string {
  try {
    return execFileSync("git", args, {
      encoding: "utf8",
      stdio: "pipe",
    }).trim();
  } catch {
    return "";
  }
}

/**
 * 构建产物里的 WEB_VERSION：构建所用提交的前 12 位，取法与 scripts/web-hash.ts 写进 build.json 的一致
 * （CI 给出的环境变量优先，本地取 HEAD，工作区有改动时加 -dirty），同一提交的构建仍逐字节一致。
 */
function webVersion(): string {
  const env = process.env.WORKERS_CI_COMMIT_SHA || process.env.GITHUB_SHA;
  if (env) return env.slice(0, 12);
  const head = git(["rev-parse", "HEAD"]);
  if (!head) return "dev";
  return git(["status", "--porcelain"])
    ? `${head.slice(0, 12)}-dirty`
    : head.slice(0, 12);
}

// 网页与 Beacon Worker 同在一个 Vite 开发服务器中运行（workerd），构建产物供 Beacon 托管。
export default defineConfig(({ command }) => ({
  define:
    command === "build" && !process.env.VITE_WEB_VERSION
      ? { "import.meta.env.VITE_WEB_VERSION": JSON.stringify(webVersion()) }
      : {},
  plugins: [
    textScripts(),
    tanstackRouter({ target: "react", autoCodeSplitting: true }),
    react(),
    tailwindcss(),
    paraglideVitePlugin({
      project: "./project.inlang",
      outdir: "./src/paraglide",
      strategy: ["localStorage", "preferredLanguage", "baseLocale"],
    }),
    cloudflare({ configPath: "../wrangler.jsonc" }),
  ],
  // 网页打包的第三方代码的许可声明，随网页发布在 /licenses.txt。Worker 不分发给用户，不需要。
  environments: {
    client: { build: { license: { fileName: "licenses.txt" } } },
  },
  resolve: {
    alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) },
  },
}));
