# 安全

## 链接和 Join Code 等同于密码

拿到链接或 Join Code 的人可以直接进入，权限是启动参数 `--access` 指定的 Access Level（默认 Full）。Full 等级拥有运行 Portal 的系统用户的全部权限：可以操作桌面、执行命令、读写文件。

- 怀疑泄露时，按 `r` 作废旧链接和 Join Code，按 `K` 踢出所有人。
- 每有新的人进入，终端会显示其显示名和所在地区。
- 需要更严格的控制时：
  - `--approve`：每个来访都要在终端批准，并核对对方网页上的 Verification Code；
  - `--one-time`：链接只能用一次；
  - `--access view`：只能观看；
  - `--root <dir>`：只分享一个目录。

## 加密

- 链接里 `#` 后面的部分是密钥，浏览器不会把它发送给任何服务器。
- Host 与浏览器之间的信令用这个密钥派生的密钥做端到端加密，Beacon 无法读取或篡改。
- 画面、输入、终端和文件都走 WebRTC，经 DTLS / SRTP 加密。经过 TURN 中继时，中继只能看到密文。
- 在对方被接纳之前，Host 不会交出自己的网络地址。
- Join Code 用 CPace 认证：密码不经过任何服务器，截获消息也无法离线穷举。每个码只能尝试一次，连续猜错 5 次后 Host 暂停 Join Code。

## Beacon 能看到什么

Beacon 只能看到元数据：Portal 编号、双方的 IP 地址、连接时间，以及哪些连接被接纳或踢出。显示名、Access Level 和所有业务内容都经过加密，Beacon 看不到。

## 必须信任网页源站

网页的代码由 Beacon 所在的源站下发。**控制网页源站的人可以读到链接里的密钥，从而冒充你进入。** 所以你需要信任提供网页的一方：官方实例，或者你自己[部署](/docs/self-host)的 Beacon。

为了让这一点可以检验，网页做了可复现构建：同一个提交在任何机器上构建，产物都逐字节一致。核对线上网页：

```sh
curl -s {origin}/version.json          # 记下 webCommit
git clone https://github.com/Jazee6/portal && cd portal
git checkout <webCommit>
bun install --frozen-lockfile
bun run --filter @portal/web build
bun scripts/verify-web.ts {origin}     # 逐个文件下载线上网页并核对
```

每个 Host Release 也附有同一提交的 `web-build.json` 和 `web-SHA256SUMS`。

## 威胁模型

| 威胁 | 结果 | 措施 |
|---|---|---|
| 链接或 Join Code 泄露 | 第三方可以直接进入 | 终端显示每个进入者；`r` 换新，`k` / `K` 踢人；`--approve`、`--one-time`、`--access view` |
| Beacon 被动窃听 | 只能看到元数据 | 信令端到端加密 |
| Beacon 篡改信令 | 无法得逞 | 消息认证；DTLS 指纹在加密信道中传递 |
| 网页源站被攻破或恶意 | 可以读取密钥并冒充 | 必须信任源站；可复现构建；自部署 |
| TURN 中继 | 只看到密文 | — |
| 猜测 Portal 编号 | 没有密钥无法进入 | 限流 |
| 猜测 Join Code | 每个码只能试一次，连续失败 5 次后暂停 | CPace；一次性；按 IP 限流 |
| Full 等级的进入者 | 拥有当前系统用户的全部权限 | `--access view`、`--no-*`、`--root` |

## 本机留下的痕迹

Host 不写配置、日志或凭据，退出后链接和 Join Code 全部失效。缓存目录里只有 Host 本身和按需下载的 OpenH264。Shell 里执行的命令会照常记入 shell 历史。

## 报告漏洞

请不要在公开的 Issue 中报告安全问题。通过 GitHub 的 [Private vulnerability reporting](https://github.com/Jazee6/portal/security/advisories/new) 私下提交，我们会尽快回复。
