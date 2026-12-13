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

需要一个 Cloudflare 账号（Workers 免费版即可使用 Durable Objects 的 SQLite 存储）。

1. 在 Cloudflare 控制台 **Realtime → TURN** 创建一个 TURN Key，记下 Key ID 和 API Token。
2. 配置 secret：

   ```sh
   cd beacon
   bunx wrangler secret put TURN_KEY_ID
   bunx wrangler secret put TURN_KEY_API_TOKEN
   ```

   `wrangler.jsonc` 的 `secrets.required` 列出了这两项，缺少时 `wrangler deploy` 会直接失败。（本地开发未配置时只给出警告，Beacon 只下发 STUN。）

3. 按需修改 `wrangler.jsonc`：
   - `name`：Worker 名称；
   - `ratelimits`：按 IP 的限流参数。`namespace_id` 在同一账号内须唯一，有冲突时改成其他整数；
   - `vars.HOST_GRACE_SECONDS`：Host 断线后保留 Portal 的秒数（默认 60）；
   - `vars.HOST_VERSION`：`/run`、`/run.ps1` 下载的 Host 版本（如 `0.1.0`）。不是有效版本号时脚本提示后退出；
   - `vars.RELEASE_URL`：Host 二进制所在的 GitHub Releases（默认官方仓库），用自己的 fork 发布时改掉。
4. 构建网页并部署：

   ```sh
   bun install
   bun run --filter @portal/beacon deploy
   ```

5. 用自部署实例的 `/run`（`curl -fsSL https://<你的域名>/run | sh`）启动的 Host 会自动连接该实例；已安装的 Host 用 `--beacon https://<你的域名>` 或环境变量 `PORTAL_BEACON` 指定。

## 开发与测试

- `bun run dev`（仓库根目录）：Vite 同时运行网页和 workerd 中的 Beacon。本地需要 TURN 时，把 `.dev.vars.example` 复制为 `.dev.vars` 并填写。
- `bun run --filter @portal/beacon test`：`src/**/*.test.ts` 为纯逻辑单测；`test/**/*.test.ts` 先用 `wrangler deploy --dry-run` 打包，再用 Miniflare 在 workerd 中运行 Worker，通过真实的 WebSocket 测试 PortalDO 与 NameplateRegistry。TURN API 由 Miniflare 的 `outboundService` 模拟。
