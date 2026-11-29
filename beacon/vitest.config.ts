import { defineConfig } from "vitest/config";

// src/**/*.test.ts：纯逻辑单测（Node）。
// test/**/*.test.ts：用 Miniflare 在 workerd 中运行打包后的 Worker 做集成测试，打包在 globalSetup 中完成。
export default defineConfig({
  test: {
    environment: "node",
    include: ["src/**/*.test.ts", "test/**/*.test.ts"],
    globalSetup: ["./test/global-setup.ts"],
    testTimeout: 20_000,
    hookTimeout: 60_000,
  },
});
