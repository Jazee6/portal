import { create } from "@bufbuild/protobuf";
import { type IceServers, IceServersSchema } from "@portal/proto/beacon";
import { type IceServer, IceServerSchema } from "@portal/proto/common";

const STUN: IceServer = create(IceServerSchema, {
  urls: ["stun:stun.cloudflare.com:3478"],
});

// 凭证 TTL 的默认值。TURN 分配的 refresh 用同一份凭证，Portal 存续超过 TTL 时要换凭证并做 ICE restart
// （见 architecture.md §5.5）。可用 var TURN_TTL_SECONDS 覆盖。
const DEFAULT_TTL_SECONDS = 24 * 60 * 60;

export function turnTtlSeconds(env: Env): number {
  const s = Number((env as { TURN_TTL_SECONDS?: string }).TURN_TTL_SECONDS);
  return Number.isFinite(s) && s > 0 ? s : DEFAULT_TTL_SECONDS;
}

/** 是否配置了 TURN 密钥。 */
export function turnConfigured(env: Env): boolean {
  return Boolean(env.TURN_KEY_ID && env.TURN_KEY_API_TOKEN);
}

const TURN_API = "https://rtc.live.cloudflare.com/v1/turn/keys";

type TurnResponse = {
  iceServers?: {
    urls?: string | string[];
    username?: string;
    credential?: string;
  }[];
};

/**
 * 签发 STUN + TURN（customIdentifier = portalId）。未配置 TURN 密钥或 API 出错时只返回 STUN。
 */
export function stunOnly(): IceServers {
  return create(IceServersSchema, { servers: [STUN], expiresAtUnixMs: 0n });
}

/** IceServers 中 TURN 凭证的 username（去重）。 */
export function turnUsernames(ice: IceServers): string[] {
  return [...new Set(ice.servers.map((s) => s.username).filter(Boolean))];
}

export async function issueIceServers(
  env: Env,
  portalId: string,
): Promise<IceServers> {
  if (!turnConfigured(env)) return stunOnly();

  const ttl = turnTtlSeconds(env);
  const issuedAt = Date.now();
  let body: TurnResponse;
  try {
    const res = await fetch(
      `${TURN_API}/${encodeURIComponent(env.TURN_KEY_ID)}/credentials/generate-ice-servers`,
      {
        method: "POST",
        headers: {
          Authorization: `Bearer ${env.TURN_KEY_API_TOKEN}`,
          "Content-Type": "application/json",
        },
        body: JSON.stringify({
          ttl,
          customIdentifier: portalId,
        }),
      },
    );
    if (!res.ok) {
      console.error("TURN API error", res.status, await res.text());
      return stunOnly();
    }
    body = await res.json();
  } catch (err) {
    console.error("TURN API request failed", err);
    return stunOnly();
  }

  const servers = (body.iceServers ?? []).map((s) =>
    create(IceServerSchema, {
      // 浏览器会拦截 53 端口，这些地址只会拖慢 ICE。
      urls: [s.urls ?? []].flat().filter((u) => !/:53(\?|$)/.test(u)),
      username: s.username ?? "",
      credential: s.credential ?? "",
    }),
  );
  if (servers.length === 0) return stunOnly();
  return create(IceServersSchema, {
    servers,
    expiresAtUnixMs: BigInt(issuedAt + ttl * 1000),
  });
}

/** 吊销 TURN 凭证，已经过期或不存在的凭证（404）视为成功。返回未能吊销的 username。 */
export async function revokeTurnCredentials(
  env: Env,
  usernames: string[],
): Promise<string[]> {
  const failed: string[] = [];
  await Promise.all(
    usernames.map(async (u) => {
      try {
        const res = await fetch(
          `${TURN_API}/${encodeURIComponent(env.TURN_KEY_ID)}/credentials/${encodeURIComponent(u)}/revoke`,
          {
            method: "POST",
            headers: { Authorization: `Bearer ${env.TURN_KEY_API_TOKEN}` },
          },
        );
        if (!res.ok && res.status !== 404) {
          console.error("TURN revoke error", res.status, await res.text());
          failed.push(u);
        }
      } catch (err) {
        console.error("TURN revoke failed", err);
        failed.push(u);
      }
    }),
  );
  return failed;
}
