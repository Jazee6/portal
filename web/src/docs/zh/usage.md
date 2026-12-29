# 使用

## 运行

在要开放的机器上执行一行命令：

```sh
# macOS / Linux
curl -fsSL {origin}/run | sh

# Windows（PowerShell）
irm {origin}/run.ps1 | iex
```

带参数运行：

```sh
curl -fsSL {origin}/run | sh -s -- --no-desktop
```

```powershell
& ([scriptblock]::Create((irm {origin}/run.ps1))) --no-desktop
```

脚本把 Host 下载到缓存目录（`~/.cache/portal/`，Windows 为 `%LOCALAPPDATA%\portal\`），对照 Release 的 `checksums.txt` 校验后运行。已经下载过的版本不会重复下载，下载新版本时删除旧版本。

也可以从 [GitHub Releases](https://github.com/Jazee6/portal/releases) 手动下载对应平台的文件。macOS / Linux 上解压后要加上执行权限：

```sh
gunzip portal-darwin-arm64.gz && chmod +x portal-darwin-arm64
./portal-darwin-arm64
```

Host 不写配置、日志或凭据：链接、Join Code 和 Host token 只在内存里，退出后失效。

## 连接

终端会显示一条链接、二维码和一个 Join Code（如 `42-718305`）。对方打开链接，或者在首页输入 Join Code，就能进入。第一次进入时要填写显示名，之后沿用，可以在设置里修改。Join Code 只能使用一次，用过后自动换新码。

终端里的快捷键：

| 按键 | 作用 |
|---|---|
| `r` | Rotation：作废当前链接和 Join Code，换新的；已连接的人不受影响 |
| `k` / `K` | 踢出选中的人 / 踢出所有人 |
| `l` | 切换选中的人的 Access Level（View / Full） |
| `d` | 收回输入权并锁定，再按一次解除 |
| `g` | 把输入权交给选中的人 |
| `j` | Join Code 连续猜错 5 次被暂停后，重新启用 |
| `Ctrl+C` | 关闭 Portal，断开所有人，结束所有 Shell |

## 参数

| 参数 | 作用 |
|---|---|
| `--no-desktop` / `--no-shell` / `--no-files` | 禁用对应能力 |
| `--no-join-code` | 不提供 Join Code，只能通过链接进入 |
| `--root <dir>` | 只分享这个目录（同时禁用 Shell 和 Desktop） |
| `--access view` / `--access full` | 进入者的 Access Level，默认 `full` |
| `--approve` | 每个来访都要在终端批准，并核对 Verification Code（需要交互式终端） |
| `--one-time` | 每有一人进入就自动 Rotation，链接变成一次性的 |
| `--beacon <url>` | 使用自部署的 Beacon，也可以设置环境变量 `PORTAL_BEACON`，见[自部署](/docs/self-host) |
| `--no-openh264` | 不下载、不使用 OpenH264 软件编码 |
| `--no-audio` | 不转发 System Audio |
| `--lang zh` / `--lang en` | 终端界面的语言 |
| `--version` | 打印版本号 |
| `--licenses` | 打印许可信息（含 OpenH264 与第三方模块） |

## Access Level

- **Full**：可以操作桌面、使用 Shell、浏览和传输文件，等同于运行 Portal 的系统用户。
- **View**：只能观看桌面画面。

同一时刻只有一个人能操作桌面（输入权）。第一个以 Full 进入的人自动获得输入权，其他人可以申请。

## 画质与模式

操作桌面的人（有输入权的人）可以在工具栏的画质菜单里调整，对所有观看者生效。

| 画质 | 说明 |
|---|---|
| 自动（默认） | 跟随网速，在 2560×1600 和 1920×1080 之间切换 |
| 原生 | 不缩放，最清楚，需要较好的网络 |
| 清晰 | 最高 2560×1600 |
| 流畅 | 最高 1920×1080，网络较差时更稳 |

模式决定延迟和画质怎么取舍：

| 模式 | 说明 |
|---|---|
| 均衡（默认） | 60 fps，延迟与画质兼顾 |
| 低延迟（实验） | 最高 120 fps，画面变化时更模糊 |
| 高画质（实验） | 码率翻倍；带宽不足时保持分辨率、降低帧率 |

“自定义…”会打开“设置 → Desktop”，可以逐项调整。编码默认自动选择，画面显示不正常时，可以改成“仅 H.264”。

## System Audio

在 macOS 和 Windows 上，观看桌面的人（包括 View）也能听到 Host 的 System Audio，可以在工具栏里静音。终端会显示 System Audio 是否正在转发，Host 本机照常出声。

## 输入法

用物理键盘时，默认使用 Host 的输入法：按键原样发给 Host，候选窗出现在 Host 上的输入框旁边。这时请把本机的输入法切到英文，在 Host 上用它自己的快捷键切换中英文。也可以在“设置 → Desktop”里改为使用本机输入法：本机组合好的文字直接发给 Host。触屏总是使用本机输入法。

## macOS

第一次运行时，系统会请求两项权限。在“系统设置 → 隐私与安全性”中允许运行 Portal 的终端：

- **屏幕与系统录音**：用于采集画面和 System Audio。授权后需要重启终端。
- **辅助功能**：用于键鼠操作。授权后立即生效；没有这项权限时，对方只能观看。

权限记在终端 App 的名下，而不是 Portal 名下。这意味着在同一个终端里运行的其他程序也能截屏、操作键鼠。介意的话，用完后在系统设置里关掉。

用 `curl` 下载的文件不会被 Gatekeeper 拦截。如果是从浏览器下载的二进制，第一次打开会被拦下，需要在“系统设置 → 隐私与安全性”底部点“仍要打开”，或者执行：

```sh
xattr -d com.apple.quarantine ./portal-darwin-arm64
```

## Windows

- 第一次运行时，Windows 防火墙会询问是否允许网络访问，允许“专用网络”即可。
- 以普通权限运行时，操作不了以管理员身份运行的窗口。需要时以管理员身份运行 PowerShell。
- UAC 弹窗和锁屏属于安全桌面，采集不到也操作不了。期间画面停住，回到普通桌面后自动恢复。
- Host 目前没有代码签名，SmartScreen 或 Defender 可能拦截或误报。
- 没有可用的 H.264 编码器时（如没有 Media Foundation 的 N 版），Host 会从 Cisco 下载 OpenH264（OpenH264 Video Codec provided by Cisco Systems, Inc.），校验哈希后放在缓存目录的 `openh264/` 下。

## Linux

Linux 上暂不支持 Desktop，Shell 和 Files 可以正常使用，无头服务器也能运行。

## 浏览器

支持最新的 Chrome、Edge、Firefox 和 Safari。以下功能只在 Chromium 系浏览器（Chrome、Edge）上可用：

- 全屏时捕获系统快捷键（Keyboard Lock）；
- 下载大文件时直接写入磁盘，并支持断点续传。

## 已知限制

- 不支持无人值守访问：Portal 只在终端里运行时可用，不会开机自启。
- Windows 的 UAC 弹窗和锁屏无法远程操作。
- Linux 暂不支持 Desktop。
- Shell 里执行的命令会照常记入 shell 历史，Files 中上传、删除的文件也是真实的改动。

## 许可信息

Portal 以 Apache-2.0 许可发布。Host 用到的第三方软件的许可声明用 `--licenses` 查看，网页用到的见 [{origin}/licenses.txt]({origin}/licenses.txt)。

## 清理

不再使用时，删除缓存目录即可：`~/.cache/portal/`（macOS / Linux）或 `%LOCALAPPDATA%\portal\`（Windows）。
