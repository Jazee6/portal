# `--root` 自动隐含 `--no-shell` 和 `--no-desktop`

Files 默认不限制目录，范围与运行 Portal 的系统用户一致，因为 Full 等级本来就能通过 Shell 或桌面访问整台机器，单独限制文件面板只会给人虚假的安全感。传 `--root <dir>` 时，用户的意图是“只分享这个目录”，此时同时禁用 Shell 和 Desktop，隔离才是真的。
