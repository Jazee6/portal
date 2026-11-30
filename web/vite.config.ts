import { cloudflare } from "@cloudflare/vite-plugin";
import { paraglideVitePlugin } from "@inlang/paraglide-js";
import tailwindcss from "@tailwindcss/vite";
import { tanstackRouter } from "@tanstack/router-plugin/vite";
import react from "@vitejs/plugin-react";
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

// 网页与 Beacon Worker 同在一个 Vite 开发服务器中运行（workerd），构建产物供 Beacon 托管。
export default defineConfig({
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
    cloudflare({ configPath: "../beacon/wrangler.jsonc" }),
  ],
  resolve: {
    alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) },
  },
});
