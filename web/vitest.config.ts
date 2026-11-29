import { fileURLToPath } from "node:url";
import { defineConfig } from "vitest/config";

// 单测不加载 Cloudflare 插件。
export default defineConfig({
  test: { environment: "node" },
  resolve: {
    alias: { "@": fileURLToPath(new URL("./src", import.meta.url)) },
  },
});
