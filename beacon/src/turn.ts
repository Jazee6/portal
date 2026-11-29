import { create } from "@bufbuild/protobuf";
import { type IceServers, IceServersSchema } from "@portal/proto/beacon";
import { type IceServer, IceServerSchema } from "@portal/proto/common";

const STUN: IceServer = create(IceServerSchema, {
  urls: ["stun:stun.cloudflare.com:3478"],
});

// 凭证 TTL。TURN 分配的 refresh 用同一份凭证，所以要长于最长的 Portal（见 architecture.md §5.5）。
export const TURN_TTL_SECONDS = 24 * 60 * 60;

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
export async function issueIceServers(
  env: Env,
  portalId: string,
): Promise<IceServers> {
  const stunOnly = create(IceServersSchema, {
    servers: [STUN],
    expiresAtUnixMs: 0n,
  });
  if (!env.TURN_KEY_ID || !env.TURN_KEY_API_TOKEN) return stunOnly;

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
          ttl: TURN_TTL_SECONDS,
          customIdentifier: portalId,
        }),
      },
    );
    if (!res.ok) {
      console.error("TURN API error", res.status, await res.text());
      return stunOnly;
    }
    body = await res.json();
  } catch (err) {
    console.error("TURN API request failed", err);
    return stunOnly;
  }

  const servers = (body.iceServers ?? []).map((s) =>
    create(IceServerSchema, {
      // 浏览器会拦截 53 端口，这些地址只会拖慢 ICE。
      urls: [s.urls ?? []].flat().filter((u) => !/:53(\?|$)/.test(u)),
      username: s.username ?? "",
      credential: s.credential ?? "",
    }),
  );
  if (servers.length === 0) return stunOnly;
  return create(IceServersSchema, {
    servers,
    expiresAtUnixMs: BigInt(issuedAt + TURN_TTL_SECONDS * 1000),
  });
}
