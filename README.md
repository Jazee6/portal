# Portal

一行命令，把这台机器开放给浏览器：远程桌面、终端、文件传输，端到端加密，没有账号。

```sh
# macOS / Linux
curl -fsSL https://portal.vuiki.com/run | sh

# Windows (PowerShell)
irm https://portal.vuiki.com/run.ps1 | iex
```

带参数运行：

```sh
curl -fsSL https://portal.vuiki.com/run | sh -s -- --no-desktop
```

```powershell
& ([scriptblock]::Create((irm https://portal.vuiki.com/run.ps1))) --no-desktop
```

脚本把 Host 下载到缓存目录（`~/.cache/portal/`，Windows 为 `%LOCALAPPDATA%\portal\`），对照 Release 的 `checksums.txt` 校验后运行。这一步只能发现下载损坏，不能证明文件来源可信：校验清单和二进制来自同一个 Release。

缓存目录只保留当前版本，下载新版本时删除旧版本。本机没有可用的 H.264 编码器时（如没有 Media Foundation 的 Windows N 版），Host 会从 Cisco 下载 OpenH264（OpenH264 Video Codec provided by Cisco Systems, Inc.），校验哈希后放在同一缓存目录的 `openh264/` 下；加 `--no-openh264` 则不下载、不使用。Host 本身不写配置、日志或凭据：链接、Join Code 和 Host token 只在内存里，退出后失效。不再使用时删除上面的缓存目录即可。注意 Shell 里执行的命令会照常记入你的 shell 历史，Files 中上传、删除的文件也是真实的改动。

终端会显示一条链接、二维码和一个 Join Code（如 `42-718305`）。对方打开链接，或者在 Portal 首页输入 Join Code，就能直接进入。Join Code 只能使用一次，用过就会自动换新码。按 `r` 作废当前链接和 Join Code、换新的（已连接的人不受影响），按 `K` 踢出所有人，按 Ctrl+C 关闭。

## 常用参数

| 参数 | 作用 |
|---|---|
| `--no-desktop` / `--no-shell` / `--no-files` | 禁用对应能力 |
| `--no-join-code` | 不提供 Join Code，只能通过链接连接 |
| `--root <dir>` | 只分享这个目录（同时禁用终端和桌面） |
| `--access view` / `--access full` | 进入者的权限等级（默认 full） |
| `--approve` | 每个来访都要在终端批准 |
| `--one-time` | 每有一人进入就自动换新链接 |
| `--beacon <url>` | 使用自部署的 Beacon（也可以设置 `PORTAL_BEACON` 环境变量） |
| `--no-openh264` | 不下载、不使用 OpenH264 软件编码（没有其他 H.264 编码器时 Desktop 不可用） |
| `--licenses` | 打印许可信息（含 OpenH264 的二进制许可） |

## 安全须知

- **链接和 Join Code 等同于密码**：拿到的人可以直接进入。怀疑泄露时按 `r` 换新，按 `K` 清场；不放心就用 `--approve` 或 `--one-time`。
- Full 等级的人拥有你当前系统用户的全部权限。
- 你需要信任提供网页的源站（官方或你自部署的 Beacon）。网页可以按下面的方法核对。

威胁模型和加密细节见[安全说明](https://portal.vuiki.com/docs/security)，报告漏洞见 [SECURITY.md](SECURITY.md)。

## 自部署 Beacon

不想依赖官方实例时，可以把 Beacon（网页、信令和 TURN 凭证签发）部署到自己的 Cloudflare 账号：

[![Deploy to Cloudflare](https://deploy.workers.cloudflare.com/button)](https://deploy.workers.cloudflare.com/?url=https://github.com/Jazee6/portal)

需要先在 Cloudflare 控制台创建一个 Realtime TURN Key。详细步骤和命令行部署见 [beacon/README.md](beacon/README.md#自部署)。

## 核对网页

网页构建是可复现的：同一个提交在任何机器上构建，产物都逐字节一致。构建时会写出 `SHA256SUMS`（逐文件的 SHA-256，按路径排序）和 `build.json`（构建所用的提交，以及 `SHA256SUMS` 本身的 SHA-256）。Beacon 在 `/version.json` 的 `webCommit`、`webBuildSha256` 中公布这两项；每个 Host Release 也附有同一提交的 `web-build.json` 和 `web-SHA256SUMS`。

```sh
curl -s https://portal.vuiki.com/version.json          # 记下 webCommit
git checkout <webCommit>
bun install --frozen-lockfile
bun run --filter @portal/web build                     # 输出本地的哈希
bun scripts/verify-web.ts https://portal.vuiki.com     # 逐个文件下载线上网页并核对
```

`verify-web.ts` 不只比较公布的哈希，还会下载清单里的每个文件，按线上实际返回的字节核对。

## 文档

- [使用说明](https://portal.vuiki.com/docs/usage)：参数、各平台权限、已知限制
- [自部署](https://portal.vuiki.com/docs/self-host)
- [安全说明](https://portal.vuiki.com/docs/security)
- [术语表](GLOSSARY.md)
- [架构决策记录](docs/adr/)

## 许可证

Apache-2.0
