# 被控端是纯 CLI，不安装系统服务，接受相应的平台限制

最初的设想是“桌面应用”，最终定为一个纯 CLI 二进制：一行命令下载即跑，没有托盘、没有 GUI、也不安装 launchd/Windows 服务。这样分发最简单，权限面最小，“Portal 随进程结束而关闭”的语义也最直观。

## Consequences

- macOS 的“屏幕录制 / 辅助功能”权限记在启动 Portal 的终端 App（Terminal、iTerm 等）名下；首次运行时提示用户去给终端授权。
- Windows 的 UAC 提示和锁屏属于安全桌面，无法截取或操作。
- Linux Wayland 通过 xdg-desktop-portal 获取屏幕和输入，首次需要本地确认（可用 restore token 减少重复确认）。
- 没有显示器的机器（服务器、容器）自动禁用 Desktop，只保留 Shell 和 Files。
- 无人值守、开机自启、远程重启后自动恢复都不在范围内。
