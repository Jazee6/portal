// 收集 Host 二进制链接的全部第三方模块（含 Go 标准库）的许可声明，写出 host/cmd/portal/third_party_licenses.txt，
// 由 `portal --licenses` 打印。增减依赖或许可正文变化后要重新生成，CI 用 --check 核对。
// 用法：bun scripts/licenses.ts [--check]
import { existsSync, readFileSync, readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const ROOT = join(import.meta.dir, "..");
const HOST = join(ROOT, "host");
const OUT = join(HOST, "cmd/portal/third_party_licenses.txt");

// 与 .github/workflows/release.yml 的构建目标一致：不同平台链接的模块不同。
const TARGETS = [
  "darwin/arm64",
  "darwin/amd64",
  "linux/amd64",
  "linux/arm64",
  "windows/amd64",
  "windows/arm64",
];

function go(args: string[], env: Record<string, string> = {}): string {
  const r = Bun.spawnSync(["go", ...args], {
    cwd: HOST,
    env: { ...process.env, ...env },
    stderr: "inherit",
  });
  if (r.exitCode !== 0) throw new Error(`go ${args.join(" ")} 失败`);
  return r.stdout.toString().trim();
}

/** 模块路径 → 源码目录。 */
function modules(): Map<string, string> {
  const format =
    "{{with .Module}}{{if not .Main}}{{.Path}}\t{{if .Replace}}{{.Replace.Dir}}{{else}}{{.Dir}}{{end}}{{end}}{{end}}";
  const mods = new Map<string, string>();
  for (const target of TARGETS) {
    const [GOOS = "", GOARCH = ""] = target.split("/");
    const out = go(["list", "-deps", "-f", format, "./cmd/portal"], {
      GOOS,
      GOARCH,
      CGO_ENABLED: "0",
    });
    for (const line of out.split("\n")) {
      const [path, dir] = line.split("\t");
      if (path && dir) mods.set(path, dir);
    }
  }
  return mods;
}

/** 目录下的许可与声明文件的正文。找不到许可文件时报错，不能悄悄漏掉。 */
function licenseText(name: string, dir: string): string {
  const files = readdirSync(dir, { withFileTypes: true })
    .filter((e) => e.isFile())
    .map((e) => e.name)
    .toSorted();
  const licenses = files.filter((f) => /^(licen[sc]e|copying)/i.test(f));
  if (licenses.length === 0) throw new Error(`${name} 没有许可文件：${dir}`);
  const notices = files.filter((f) => /^notice/i.test(f));
  return [...licenses, ...notices]
    .map((f) =>
      readFileSync(join(dir, f), "utf8")
        .replaceAll("\r\n", "\n")
        .replace(/[ \t]+$/gm, "")
        .replace(/^\n+|\n+$/g, ""),
    )
    .join("\n\n");
}

function render(): string {
  // 正文相同的模块合在一起，只印一遍。
  const groups = new Map<string, string[]>();
  const add = (name: string, dir: string) => {
    const text = licenseText(name, dir);
    groups.set(text, [...(groups.get(text) ?? []), name]);
  };
  add("Go standard library", go(["env", "GOROOT"]));
  for (const [path, dir] of modules()) add(path, dir);

  const rule = "-".repeat(72);
  const sections = [...groups]
    .map(([text, names]) => ({ text, names: names.toSorted() }))
    .toSorted((a, b) => (a.names[0]! < b.names[0]! ? -1 : 1))
    .map(
      ({ text, names }) => `${rule}\n${names.join("\n")}\n${rule}\n\n${text}\n`,
    );
  return (
    "Portal includes the following third-party software.\n\n" +
    sections.join("\n")
  );
}

// Host 嵌入了这个文件，不存在时 go list 会报错。
if (!existsSync(OUT)) writeFileSync(OUT, "");
const text = render();
if (process.argv.includes("--check")) {
  if (readFileSync(OUT, "utf8") !== text) {
    console.error(
      "third_party_licenses.txt 已过期，请运行 bun run gen:licenses",
    );
    process.exit(1);
  }
} else {
  writeFileSync(OUT, text);
}
