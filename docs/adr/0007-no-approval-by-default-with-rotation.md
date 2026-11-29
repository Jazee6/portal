# 默认不需要 Approval，凭据泄露时用 Rotation 收回

修订了 [ADR-0003](./0003-fragment-key-approval-trust-model.md) 中“每个来访都要 Approval”的部分。持有有效的链接或 Join Code 即可直接进入，Access Level 由启动参数 `--access` 决定（默认 Full）。代价是“拿到凭据就等于拿到控制权”，所以提供 Rotation：Host 按 `r` 作废当前链接和 Join Code、换新的，已连接的 Controller 不受影响；`--one-time` 在每次有人进入后自动 Rotation。逐个批准降级为可选模式 `--approve`，Verification Code 只在该模式下出现。

做这个取舍，是因为最常见的场景是自己远程连自己的机器，或者给信任的人发链接。这时每次都要回到 Host 终端按键反而做不到，人通常不在 Host 旁边。

## Consequences

- 链接和 Join Code 都要按“等同于密码”对待；README 和启动提示要明确说明这一点。
- Join Code 猜中即可进入，安全性完全依赖 CPace、一次性和“连续 5 次失败后暂停”这三层把猜测次数限死。
- 默认模式不再要求 TTY，原来的 `--auto-approve` 参数取消。
