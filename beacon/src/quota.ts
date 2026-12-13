// TURN 软配额（见 architecture.md §5.5）。Cloudflare 不支持按凭证设流量上限，
// 所以由 PortalDO 的 Alarm 定期按 customIdentifier（= portalId）查 GraphQL Analytics，
// 超过阈值后吊销该 Portal 签发过的全部凭证。

const GRAPHQL_API = "https://api.cloudflare.com/client/v4/graphql";

/**
 * 配额相关的 secret，三个都配置了才启用（自部署默认关闭）。用 secret 而不是 vars，
 * 这样在 Dashboard 或 `wrangler secret put` 中设置的值不会被下一次部署覆盖。
 */
export interface QuotaEnv {
  /** 每个 Portal 的配额，单位字节，按 TURN 服务器发出的流量（egressBytes，即计费的流量）计。 */
  TURN_QUOTA_BYTES?: string;
  /** TURN 密钥所在的 Cloudflare 账号 ID。 */
  TURN_QUOTA_ACCOUNT_ID?: string;
  /** 具有 Account Analytics Read 权限的 Cloudflare API 令牌（与 TURN_KEY_API_TOKEN 不同）。 */
  TURN_QUOTA_API_TOKEN?: string;
}

export type QuotaConfig = {
  bytes: number;
  accountId: string;
  token: string;
  /** Alarm 查询用量的间隔。 */
  intervalMs: number;
};

export function quotaConfig(env: Env): QuotaConfig | null {
  const q = env as Env & QuotaEnv;
  const bytes = Number(q.TURN_QUOTA_BYTES);
  if (!q.TURN_KEY_ID || !q.TURN_KEY_API_TOKEN) return null;
  if (!(bytes > 0) || !q.TURN_QUOTA_ACCOUNT_ID || !q.TURN_QUOTA_API_TOKEN)
    return null;
  const seconds = Number(env.TURN_QUOTA_CHECK_SECONDS);
  return {
    bytes,
    accountId: q.TURN_QUOTA_ACCOUNT_ID,
    token: q.TURN_QUOTA_API_TOKEN,
    intervalMs: (seconds > 0 ? seconds : 300) * 1000,
  };
}

type UsageResponse = {
  data?: {
    viewer?: {
      accounts?: {
        callsTurnUsageAdaptiveGroups?: { sum?: { egressBytes?: number } }[];
      }[];
    };
  } | null;
  errors?: { message?: string }[] | null;
};

/**
 * 查询 portalId 自 since（Unix 毫秒）以来经 TURN 发出的字节数；查询失败时返回 null。
 * 按单个 customIdentifier 汇总（limit 1），避免与其他 Portal 的数据一起被采样。
 */
export async function turnEgressBytes(
  cfg: QuotaConfig,
  portalId: string,
  since: number,
): Promise<number | null> {
  // GraphQL 字符串与 JSON 字符串的转义规则兼容，直接内联，不依赖变量的类型名。
  const from = JSON.stringify(
    new Date(since - 60_000).toISOString().replace(/\.\d{3}Z$/, "Z"),
  );
  const query = `{
  viewer {
    accounts(filter: { accountTag: ${JSON.stringify(cfg.accountId)} }) {
      callsTurnUsageAdaptiveGroups(
        filter: { customIdentifier: ${JSON.stringify(portalId)}, datetimeMinute_geq: ${from} }
        limit: 1
        orderBy: [customIdentifier_ASC]
      ) {
        dimensions { customIdentifier }
        sum { egressBytes }
      }
    }
  }
}`;
  try {
    const res = await fetch(GRAPHQL_API, {
      method: "POST",
      headers: {
        Authorization: `Bearer ${cfg.token}`,
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ query }),
    });
    if (!res.ok) {
      console.error("TURN usage query error", res.status, await res.text());
      return null;
    }
    const body: UsageResponse = await res.json();
    if (body.errors?.length) {
      // 包括超过 GraphQL 限额（每账号 300 次 / 5 分钟）：下一次 Alarm 再查。
      console.error("TURN usage query error", JSON.stringify(body.errors));
      return null;
    }
    const groups =
      body.data?.viewer?.accounts?.[0]?.callsTurnUsageAdaptiveGroups;
    if (!groups) return null;
    return groups.reduce((n, g) => n + (g.sum?.egressBytes ?? 0), 0);
  } catch (err) {
    console.error("TURN usage query failed", err);
    return null;
  }
}
