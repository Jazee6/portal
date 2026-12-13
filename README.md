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
- 链接里 `#` 后面的部分是密钥，不会发送给任何服务器。
- Full 等级的人拥有你当前系统用户的全部权限。
- 你需要信任提供网页的源站（官方或你自部署的 Beacon），详见 [ADR-0003](docs/adr/0003-fragment-key-approval-trust-model.md)。

## 文档

- [术语表](GLOSSARY.md)
- [架构决策记录](docs/adr/)

## 许可证

Apache-2.0
