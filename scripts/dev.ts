// 本地开发：Vite（网页 HMR + workerd 中的 Beacon）与本地 Host。
const BEACON = "http://localhost:5173";

const web = Bun.spawn(["bun", "run", "--filter", "@portal/web", "dev"], {
  stdio: ["inherit", "inherit", "inherit"],
});
const host = Bun.spawn(
  [
    "go",
    "-C",
    "host",
    "run",
    "./cmd/portal",
    "--beacon",
    BEACON,
    ...process.argv.slice(2),
  ],
  {
    stdio: ["inherit", "inherit", "inherit"],
  },
);

const stop = () => {
  web.kill();
  host.kill();
};
process.on("SIGINT", stop);
process.on("SIGTERM", stop);

await Promise.all([web.exited, host.exited]);
