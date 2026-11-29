import { cloudflare } from "@cloudflare/vite-plugin";
import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// 网页与 Beacon Worker 同在一个 Vite 开发服务器中运行（workerd），构建产物供 Beacon 托管。
export default defineConfig({
  plugins: [react(), cloudflare({ configPath: "../beacon/wrangler.jsonc" })],
});
