# Self-hosting

The Beacon serves the web page, relays encrypted signaling and issues TURN credentials. If you don't want to depend on the official instance, deploy it to your own Cloudflare account. The Workers free plan is enough.

First create a TURN Key under **Realtime → TURN** in the Cloudflare dashboard and note its Key ID and API Token.

## Deploy with the button

[![Deploy to Cloudflare](https://deploy.workers.cloudflare.com/button)](https://deploy.workers.cloudflare.com/?url=https://github.com/Jazee6/portal)

The button copies the repository to your GitHub account, creates the Worker and Durable Objects, and connects Workers Builds, so every push to that repository deploys. On the setup page:

- fill in `TURN_KEY_ID` and `TURN_KEY_API_TOKEN`;
- leave the build command `bun run build` and deploy command `bun run deploy` as they are.

The Host version stays at the `HOST_VERSION` you copied. To pick up new versions, use **Sync fork** on GitHub; the push redeploys automatically.

## Deploy from the command line

From the repository root:

```sh
bun install
bunx wrangler secret put TURN_KEY_ID
bunx wrangler secret put TURN_KEY_API_TOKEN
bun run build
bun run deploy
```

## Configuration

Both ways use `wrangler.jsonc` in the repository root:

| Field | Purpose |
|---|---|
| `name` | Worker name |
| `ratelimits` | Per-IP rate limits. `namespace_id` must be unique within the account; change it to another integer on conflict |
| `vars.HOST_VERSION` | Host version downloaded by `/run` and `/run.ps1` |
| `vars.RELEASE_URL` | GitHub Releases that hosts the Host binaries; change it if you publish from your fork |
| `vars.HOST_GRACE_SECONDS` | Seconds a Portal is kept after its Host disconnects; 60 by default |
| `vars.TURN_TTL_SECONDS` | Lifetime of TURN credentials, 24 hours by default; they are renewed before they expire |

You can also set a soft quota on each Portal's TURN relay traffic (off by default); see [beacon/README.md](https://github.com/Jazee6/portal/blob/main/beacon/README.md).

## Connect to your Beacon

Start the Host with the command from your own instance and it connects there:

```sh
curl -fsSL https://<your-domain>/run | sh
```

When running the binary directly, pass `--beacon https://<your-domain>` or set `PORTAL_BEACON`.

People then open links on your domain. Since you control the web origin, you no longer have to trust the official instance; see [Security](/docs/security).
