# 自部署

Beacon 负责提供网页、转发加密的信令、签发 TURN 凭证。不想依赖官方实例时，可以把它部署到自己的 Cloudflare 账号。Workers 免费版即可使用。

部署前，在 Cloudflare 控制台的 **Realtime → TURN** 创建一个 TURN Key，记下 Key ID 和 API Token。

## 用按钮部署

[![Deploy to Cloudflare](https://deploy.workers.cloudflare.com/button)](https://deploy.workers.cloudflare.com/?url=https://github.com/Jazee6/portal)

按钮会把仓库复制到你的 GitHub 账号，创建 Worker 和 Durable Object，并连接 Workers Builds：之后推送到这个仓库就会自动部署。在设置页上：

- 填写 `TURN_KEY_ID` 和 `TURN_KEY_API_TOKEN`；
- 构建命令 `bun run build` 和部署命令 `bun run deploy` 保持不变。

Host 版本固定在复制时的 `HOST_VERSION`。要跟进新版本，在 GitHub 上用 **Sync fork** 同步上游，推送后会自动重新部署。

## 用命令行部署

在仓库根目录执行：

```sh
bun install
bunx wrangler secret put TURN_KEY_ID
bunx wrangler secret put TURN_KEY_API_TOKEN
bun run build
bun run deploy
```

## 配置

两种方式都使用仓库根目录的 `wrangler.jsonc`：

| 字段 | 作用 |
|---|---|
| `name` | Worker 名称 |
| `ratelimits` | 按 IP 的限流。`namespace_id` 在同一账号内须唯一，有冲突时改成其他整数 |
| `vars.HOST_VERSION` | `/run`、`/run.ps1` 下载的 Host 版本 |
| `vars.RELEASE_URL` | Host 二进制所在的 GitHub Releases，用自己的 fork 发布时改掉 |
| `vars.HOST_GRACE_SECONDS` | Host 断线后保留 Portal 的秒数，默认 60 |
| `vars.TURN_TTL_SECONDS` | TURN 凭证的有效期，默认 24 小时；到期前自动续期 |

还可以给每个 Portal 的 TURN 中继流量设软配额（默认关闭），见 [beacon/README.md](https://github.com/Jazee6/portal/blob/main/beacon/README.md)。

## 连接到自部署的 Beacon

用自己实例上的命令启动，Host 会自动连接这个实例：

```sh
curl -fsSL https://<你的域名>/run | sh
```

直接运行二进制时，用 `--beacon https://<你的域名>` 或环境变量 `PORTAL_BEACON` 指定。

对方要从你的域名打开链接。网页源站由你自己控制，就不需要信任官方实例，见[安全](/docs/security)。
