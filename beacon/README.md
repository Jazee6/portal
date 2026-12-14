# Beacon

Portal 的 Cloudflare 后端：托管 Controller 网页，转发端到端加密的信令，分配 Join Code 编号，签发 TURN 凭证。
Beacon 不保存任何持久的业务数据：每个 Portal 一个 `PortalDO`，Portal 关闭后状态全部清空；全局一个 `NameplateRegistry` 维护 Join Code 编号。

## 路由

| 路由 | 说明 |
|---|---|
| `GET /`、`GET /p/:portalId` | Controller 网页（静态资源，SPA） |
| `GET /version.json` | 网页版本、协议版本范围、网页构建的提交与哈希（取自构建写出的 `/build.json`） |
| `GET /run`、`GET /run.ps1` | 免安装运行脚本（`scripts/run.sh`、`scripts/run.ps1`），代入 `HOST_VERSION` 与本站源站 |
| `GET /dl/:version/:os/:arch`、`GET /dl/:version/checksums.txt` | 302 重定向到 `RELEASE_URL` 下对应的 Release 产物；`version` 为 `X.Y.Z[-pre]` 或 `latest` |
| `POST /api/portals` | 创建 Portal，返回 `portalId`、`hostToken`（按 IP 限流） |
| `POST /api/join/:nameplate` | 一次性解析 Join Code 编号，返回 `portalId`（按 IP 限流） |
| `GET /api/portals/:id/ws?role=host\|controller` | WebSocket；Host 以 `Authorization: Bearer <hostToken>` 认证 |

帧格式见 `proto/portal/v1/beacon.proto`。

## 自部署

需要一个 Cloudflare 账号（Workers 免费版即可使用 Durable Objects 的 SQLite 存储），先在控制台 **Realtime → TURN** 创建一个 TURN Key，记下 Key ID 和 API Token。

### 用 Deploy to Cloudflare 按钮

[![Deploy to Cloudflare](https://deploy.workers.cloudflare.com/button)](https://deploy.workers.cloudflare.com/?url=https://github.com/Jazee6/portal)

按钮会把整个仓库复制到你的 GitHub 账号，创建 Worker 和 Durable Object，并连接 Workers Builds：之后推送到这个仓库就会自动部署。设置页上：

- 填写 `TURN_KEY_ID`、`TURN_KEY_API_TOKEN`；
- 构建命令 `bun run build`、部署命令 `bun run deploy` 来自根目录的 `package.json`，保持不变。

部署完成后，Host 版本固定在复制时的 `vars.HOST_VERSION`。要跟进新版本，从上游同步这个仓库（GitHub 的 **Sync fork**，或合并上游的 main），推送后自动重新部署。

### 用命令行

1. 配置 secret（在仓库根目录）：

   ```sh
   bun install
   bunx wrangler secret put TURN_KEY_ID
   bunx wrangler secret put TURN_KEY_API_TOKEN
   ```

   `wrangler.jsonc` 的 `secrets.required` 列出了这两项，缺少时 `wrangler deploy` 会直接失败。（本地开发未配置时只给出警告，Beacon 只下发 STUN。）

2. 构建网页并部署：

   ```sh
   bun run build
   bun run deploy
   ```

   `deploy` 部署的是 Vite 生成的 `web/dist/portal_beacon/wrangler.json`（包含网页资源），所以要先 `build`。

### 配置

两种方式共用根目录的 `wrangler.jsonc`，按需修改：

- `name`：Worker 名称；
- `ratelimits`：按 IP 的限流参数。`namespace_id` 在同一账号内须唯一，有冲突时改成其他整数；
- `vars.HOST_GRACE_SECONDS`：Host 断线后保留 Portal 的秒数（默认 60）；
- `vars.HOST_VERSION`：`/run`、`/run.ps1` 下载的 Host 版本（如 `0.1.0`）。不是有效版本号时脚本提示后退出；
- `vars.RELEASE_URL`：Host 二进制所在的 GitHub Releases（默认官方仓库），用自己的 fork 发布时改掉。

TURN 软配额默认关闭，见下一节。

用自部署实例的 `/run`（`curl -fsSL https://<你的域名>/run | sh`）启动的 Host 会自动连接该实例；已安装的 Host 用 `--beacon https://<你的域名>` 或环境变量 `PORTAL_BEACON` 指定。

## TURN 软配额（可选）

Cloudflare 不支持给单个 TURN 凭证设流量上限，所以 Beacon 自己做软配额：Host 在线期间，`PortalDO` 的 Alarm 每 `vars.TURN_QUOTA_CHECK_SECONDS` 秒（默认 300）向 GraphQL Analytics 查一次这个 Portal 的 TURN 用量（`callsTurnUsageAdaptiveGroups`，按 `customIdentifier = portalId` 汇总 `egressBytes`，也就是计费的流量）。超过阈值后：

- 吊销这个 Portal 签发过的全部 TURN 凭证，之后只下发 STUN。经 TURN 中继的连接会断开，P2P 直连不受影响；
- 向 Host 和已接纳的 Controller 发 `TurnQuotaExceeded`，两端提示可以自部署 Beacon 解除限制。

只有签发过 TURN 凭证的 Portal 才会查询。Analytics 的数据有延迟，实际截断会晚于超额的时刻。GraphQL 的限额是每个账号 5 分钟 300 次，按默认间隔，同时在用 TURN 的 Portal 超过约 300 个时部分查询会失败，下次 Alarm 再查。

启用时配置三个 secret（三个都有才启用；用 secret 是为了不被下一次部署覆盖）：

```sh
bunx wrangler secret put TURN_QUOTA_BYTES       # 每个 Portal 的配额（字节），如 2147483648
bunx wrangler secret put TURN_QUOTA_ACCOUNT_ID  # TURN Key 所在的 Cloudflare 账号 ID
bunx wrangler secret put TURN_QUOTA_API_TOKEN   # 具有 Account → Account Analytics → Read 权限的 API 令牌
```

`TURN_QUOTA_API_TOKEN` 是 Cloudflare 的 API 令牌，与 TURN Key 的 `TURN_KEY_API_TOKEN` 不是一回事。

## TURN 凭证续期

TURN 凭证的有效期是 `vars.TURN_TTL_SECONDS`（默认 24 小时）。中继分配的 refresh 用的是同一份凭证，所以 Portal 存续超过 TTL 时，Beacon 会在 Host 或任一已接纳 Controller 的凭证剩余不到 1 小时时，给所有人一起换新凭证；Host 收到后对经 TURN 中继的连接做 ICE restart，画面会短暂卡顿。超出配额后不再续期。

## 开发与测试

- `bun run dev`（仓库根目录）：Vite 同时运行网页和 workerd 中的 Beacon。本地需要 TURN 时，把根目录的 `.dev.vars.example` 复制为 `.dev.vars` 并填写。
- `bun run --filter @portal/beacon test`：`src/**/*.test.ts` 为纯逻辑单测；`test/**/*.test.ts` 先用 `wrangler deploy --dry-run` 打包，再用 Miniflare 在 workerd 中运行 Worker，通过真实的 WebSocket 测试 PortalDO 与 NameplateRegistry。TURN API 由 Miniflare 的 `outboundService` 模拟。
