# Beacon

Portal 的 Cloudflare 后端：托管 Controller 网页，转发端到端加密的信令，分配 Join Code 编号，签发 TURN 凭证。
Beacon 不保存任何持久的业务数据：每个 Portal 一个 `PortalDO`，Portal 关闭后状态全部清空；全局一个 `NameplateRegistry` 维护 Join Code 编号。

## 路由

| 路由 | 说明 |
|---|---|
| `GET /`、`GET /p/:portalId` | Controller 网页（静态资源，SPA） |
| `GET /version.json` | 网页版本与协议版本范围 |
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
   - `vars.HOST_GRACE_SECONDS`：Host 断线后保留 Portal 的秒数（默认 60）。
4. 构建网页并部署：

   ```sh
   bun install
   bun run --filter @portal/beacon deploy
   ```

5. Host 用 `--beacon https://<你的域名>` 或环境变量 `PORTAL_BEACON` 指向自部署实例。

## 开发与测试

- `bun run dev`（仓库根目录）：Vite 同时运行网页和 workerd 中的 Beacon。本地需要 TURN 时，把 `.dev.vars.example` 复制为 `.dev.vars` 并填写。
- `bun run --filter @portal/beacon test`：`src/**/*.test.ts` 为纯逻辑单测；`test/**/*.test.ts` 先用 `wrangler deploy --dry-run` 打包，再用 Miniflare 在 workerd 中运行 Worker，通过真实的 WebSocket 测试 PortalDO 与 NameplateRegistry。TURN API 由 Miniflare 的 `outboundService` 模拟。
