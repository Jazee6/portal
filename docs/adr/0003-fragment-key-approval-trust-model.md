---
status: 部分被 ADR-0007 修订（Approval 改为可选）
---

# 信任模型：#fragment 密钥 + Host 端 Approval，并信任网页源站

Portal 链接形如 `https://<beacon>/p/<portalId>#<key>`。密钥放在 URL fragment 里，浏览器不会把它发给服务器，所有信令都用它派生的密钥做端到端加密和认证，所以 Beacon 无法读取或篡改 SDP，也就无法在信令路径上做中间人。光有链接还不能操作：每个 Controller 都要在 Host 终端经过 Approval，并核对 Verification Code。（已修订：默认免 Approval，改用 Rotation 收回凭据，见 [ADR-0007](./0007-no-approval-by-default-with-rotation.md)。）没有账号体系，也不支持无人值守的长期访问。

## 已知边界（必须如实对外说明）

Controller 网页的 JS 由 Beacon 所在的源站下发，**谁控制网页源站，谁就能读到 fragment 里的密钥**。所以 Controller 必须信任网页源站（官方实例或自己部署的 Beacon）。缓解措施：网页做可复现构建，每个版本公布产物哈希供审计；对隐私敏感的用户自部署 Beacon。我们不宣称“官方服务被攻破也无法冒充”。

## Considered Options

- **链接 + 6 位口令（类向日葵）**：Host 端不用确认，但口令可以被暴力尝试，也没有逐个来访的控制。
- **短码**：后来作为补充入口加入（Join Code），用 CPace 防离线穷举，见 [ADR-0006](./0006-join-code-with-cpace.md)。
- **账号体系（OAuth）**：能支持无人值守，但要引入持久数据和账号运营，违背“一行命令、无状态”的定位。
