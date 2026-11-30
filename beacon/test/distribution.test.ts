import { execFile, execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { type Server, createServer } from "node:http";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { gzipSync } from "node:zlib";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { ORIGIN, startBeacon } from "./beacon";

const { mf } = startBeacon();
beforeAll(() => mf.ready);
afterAll(() => mf.dispose());

const get = (path: string) =>
  mf.dispatchFetch(`${ORIGIN}${path}`, { redirect: "manual" });

describe("/run 与 /run.ps1", () => {
  for (const path of ["/run", "/run.ps1"]) {
    it(`${path} 代入版本号与源站`, async () => {
      const res = await get(path);
      expect(res.status).toBe(200);
      expect(res.headers.get("Content-Type")).toMatch(/^text\/plain/);
      const body = await res.text();
      expect(body).not.toContain("__PORTAL_");
      expect(body).toMatch(/PORTAL_VERSION="1\.2\.3"|\$version = '1\.2\.3'/);
      expect(body).toMatch(
        /PORTAL_ORIGIN="https:\/\/beacon\.test"|\$origin = 'https:\/\/beacon\.test'/,
      );
    });
  }
});

describe("/dl", () => {
  it.each([
    ["/dl/1.2.3/linux/amd64", "download/v1.2.3/portal-linux-amd64.gz"],
    ["/dl/1.2.3/darwin/arm64", "download/v1.2.3/portal-darwin-arm64.gz"],
    ["/dl/1.2.3/windows/arm64", "download/v1.2.3/portal-windows-arm64.exe.gz"],
    [
      "/dl/0.1.0-rc.1/linux/arm64",
      "download/v0.1.0-rc.1/portal-linux-arm64.gz",
    ],
    ["/dl/latest/windows/amd64", "latest/download/portal-windows-amd64.exe.gz"],
    ["/dl/1.2.3/checksums.txt", "download/v1.2.3/checksums.txt"],
    ["/dl/latest/checksums.txt", "latest/download/checksums.txt"],
  ])("%s 重定向到 GitHub Releases", async (path, target) => {
    const res = await get(path);
    expect(res.status).toBe(302);
    expect(res.headers.get("Location")).toBe(
      `https://github.com/acme/portal/releases/${target}`,
    );
  });

  it.each([
    "/dl/1.2/linux/amd64",
    "/dl/v1.2.3/linux/amd64",
    "/dl/1.2.3/freebsd/amd64",
    "/dl/1.2.3/linux/386",
    "/dl/1.2.3/linux/amd64/extra",
    "/dl/..%2F..%2Fx/checksums.txt",
  ])("%s 返回 404", async (path) => {
    expect((await get(path)).status).toBe(404);
  });
});

// 用真实的 sh + curl 执行 /run：Beacon 通过 Miniflare 的 HTTP 服务访问，Release 由本地服务器模拟。
describe.skipIf(process.platform === "win32")("run.sh", () => {
  const fake = '#!/bin/sh\nprintf "%s\\n" "beacon=$PORTAL_BEACON" "$@"\n';
  const fakeGz = gzipSync(fake);
  const sha = createHash("sha256").update(fakeGz).digest("hex");
  const requests: string[] = [];
  let badChecksum = false;
  let release: Server;
  let beacon: ReturnType<typeof startBeacon>;
  let beaconUrl: string;
  const tmp = mkdtempSync(join(tmpdir(), "portal-run-"));

  beforeAll(async () => {
    release = createServer((req, res) => {
      requests.push(req.url ?? "");
      if (req.url === "/download/v1.2.3/checksums.txt") {
        const names = ["darwin", "linux"].flatMap((os) =>
          ["amd64", "arm64"].map((arch) => `portal-${os}-${arch}.gz`),
        );
        const hash = badChecksum ? "0".repeat(64) : sha;
        res.end(names.map((n) => `${hash}  ${n}\n`).join(""));
      } else if (req.url?.startsWith("/download/v1.2.3/portal-")) {
        res.end(fakeGz);
      } else {
        res.statusCode = 404;
        res.end();
      }
    });
    await new Promise<void>((r) => release.listen(0, "127.0.0.1", r));
    const { port } = release.address() as AddressInfo;
    beacon = startBeacon({ releaseUrl: `http://127.0.0.1:${port}` });
    beaconUrl = (await beacon.mf.ready).origin;
  });
  afterAll(async () => {
    await beacon?.mf.dispose();
    release?.close();
    rmSync(tmp, { recursive: true, force: true });
  });

  /** 相当于 curl -fsSL <beacon>/run | sh -s -- args。 */
  function run(
    cache: string,
    args: string[],
    env: Record<string, string> = {},
  ) {
    return new Promise<{ code: number; stdout: string; stderr: string }>(
      (resolve) => {
        const cmd = 'curl -fsSL "$BEACON/run" | sh -s -- "$@"';
        const e: Record<string, string> = {
          PATH: process.env.PATH ?? "",
          HOME: tmp,
          XDG_CACHE_HOME: join(tmp, cache),
          BEACON: beaconUrl,
          ...env,
        };
        execFile(
          "sh",
          ["-c", cmd, "sh", ...args],
          { env: e },
          (err, stdout, stderr) =>
            resolve({ code: err ? (err.code as number) : 0, stdout, stderr }),
        );
      },
    );
  }

  it("下载、校验、缓存并透传参数，默认连接提供脚本的 Beacon", async () => {
    const r = await run("c1", ["--no-desktop", "a b"]);
    expect(r.stderr).toContain("downloading 1.2.3");
    expect(r.code).toBe(0);
    expect(r.stdout).toBe(`beacon=${beaconUrl}\n--no-desktop\na b\n`);
    expect(existsSync(join(tmp, "c1/portal/1.2.3/portal"))).toBe(true);

    // 已缓存时不再下载。
    const n = requests.length;
    const again = await run("c1", [], { PORTAL_BEACON: "https://my.beacon" });
    expect(again.code).toBe(0);
    expect(again.stdout).toBe("beacon=https://my.beacon\n");
    expect(requests.length).toBe(n);
  });

  it("下载新版本后删除其他版本的缓存，不动其他目录", async () => {
    const root = join(tmp, "c3/portal");
    for (const d of ["1.0.0", "1.2.2-rc.1", "notes"]) {
      mkdirSync(join(root, d), { recursive: true });
      writeFileSync(join(root, d, "portal"), "old");
    }
    const r = await run("c3", []);
    expect(r.code).toBe(0);
    expect(execFileSync("ls", [root]).toString()).toBe("1.2.3\nnotes\n");
  });

  it("校验和不符时报错且不留下缓存", async () => {
    badChecksum = true;
    try {
      const r = await run("c2", []);
      expect(r.code).not.toBe(0);
      expect(r.stderr).toContain("checksum mismatch");
      expect(existsSync(join(tmp, "c2/portal/1.2.3/portal"))).toBe(false);
      expect(
        execFileSync("ls", ["-A", join(tmp, "c2/portal/1.2.3")]).toString(),
      ).toBe("");
    } finally {
      badChecksum = false;
    }
  });

  it("Beacon 没有配置有效的 HOST_VERSION 时提示并退出", async () => {
    const dev = startBeacon({ hostVersion: "dev" });
    try {
      const script = await (await dev.mf.dispatchFetch(`${ORIGIN}/run`)).text();
      const r = await new Promise<{ code: number; stderr: string }>(
        (resolve) => {
          const child = execFile("sh", ["-s"], (err, _out, stderr) =>
            resolve({ code: err ? (err.code as number) : 0, stderr }),
          );
          child.stdin?.end(script);
        },
      );
      expect(r.code).toBe(1);
      expect(r.stderr).toContain("no Host release configured");
    } finally {
      await dev.mf.dispose();
    }
  });
});

// 有 pwsh 时（如 CI 的 ubuntu runner）检查 run.ps1 的语法。
const hasPwsh = (() => {
  try {
    execFileSync("pwsh", ["-NoProfile", "-Command", "exit 0"], {
      stdio: "ignore",
    });
    return true;
  } catch {
    return false;
  }
})();

describe.skipIf(!hasPwsh)("run.ps1", () => {
  it("能被 PowerShell 解析", async () => {
    const script = await (await get("/run.ps1")).text();
    const out = execFileSync(
      "pwsh",
      [
        "-NoProfile",
        "-Command",
        "$errs = $null; [void][System.Management.Automation.Language.Parser]::ParseInput([Console]::In.ReadToEnd(), [ref]$null, [ref]$errs); $errs.Count",
      ],
      { input: script },
    );
    expect(out.toString().trim()).toBe("0");
  });
});
