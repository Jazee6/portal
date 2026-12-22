import { create, fromBinary, toBinary } from "@bufbuild/protobuf";
import {
  type BeaconFrame,
  BeaconFrameSchema,
  ControllerFrameSchema,
  type CreatePortalResponse,
  EnvelopeKind,
  HostFrameSchema,
} from "@portal/proto/beacon";
import type { MessageInitShape } from "@bufbuild/protobuf";
import { Miniflare, convertV4MiniflareOptions } from "miniflare";
import { readdirSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const BUILD = fileURLToPath(
  new URL("../.wrangler/test-build", import.meta.url),
);
const SCRIPT = join(BUILD, "index.js");

export const ORIGIN = "https://beacon.test";
export const CF = { country: "CN", region: "Shanghai", city: "Shanghai" };

export type TurnCall = { url: string; body: unknown };

/** TURN 软配额的模拟：egressBytes 为 GraphQL 返回的用量，调用记录在 queries / revoked 中。 */
export type QuotaMock = {
  egressBytes: number;
  queries: string[];
  revoked: string[];
};

/** 在 workerd 中启动 Beacon。TURN API 由 outboundService 模拟，调用记录在 turnCalls 中。 */
export function startBeacon(
  opts: {
    turn?: boolean;
    graceSeconds?: number;
    hostVersion?: string;
    releaseUrl?: string;
    /** 模拟静态资源绑定 ASSETS。 */
    assets?: (req: Request) => Response | Promise<Response>;
    /** 启用 TURN 软配额（需同时 turn: true），查询间隔 1 秒。 */
    quotaBytes?: number;
    /** 未接纳的 Controller 最多停留的秒数。 */
    pendingTtlSeconds?: number;
    /** TURN 凭证 TTL（秒），用来测试续期。 */
    ttlSeconds?: number;
  } = {},
) {
  const turnCalls: TurnCall[] = [];
  const quota: QuotaMock = { egressBytes: 0, queries: [], revoked: [] };
  // 用 v4 的扁平写法描述 Worker，再转换成 Miniflare 5 的配置结构。
  const options = convertV4MiniflareOptions({
    // wrangler 把 scripts/ 下的 run 脚本打包成单独的文本模块，与入口一起显式列出。
    modulesRoot: BUILD,
    modules: [
      { type: "ESModule", path: SCRIPT },
      ...readdirSync(BUILD)
        .filter((f) => /\.(sh|ps1)$/.test(f))
        .map((f) => ({ type: "Text" as const, path: join(BUILD, f) })),
    ],
    compatibilityDate: "2026-11-20",
    cf: CF,
    ...(opts.assets && { serviceBindings: { ASSETS: opts.assets } }),
    durableObjects: {
      PORTAL: { className: "PortalDO", useSQLite: true },
      NAMEPLATES: { className: "NameplateRegistry", useSQLite: true },
    },
    ratelimits: {
      CREATE_PORTAL_LIMITER: {
        namespace_id: "1",
        simple: { limit: 10, period: 60 },
      },
      JOIN_LIMITER: { namespace_id: "2", simple: { limit: 10, period: 60 } },
      CONNECT_LIMITER: {
        namespace_id: "3",
        simple: { limit: 60, period: 60 },
      },
    },
    bindings: {
      WEB_VERSION: "test",
      HOST_VERSION: opts.hostVersion ?? "1.2.3",
      RELEASE_URL: opts.releaseUrl ?? "https://github.com/acme/portal/releases",
      HOST_GRACE_SECONDS: String(opts.graceSeconds ?? 60),
      TURN_KEY_ID: opts.turn ? "key-id" : "",
      TURN_KEY_API_TOKEN: opts.turn ? "key-token" : "",
      TURN_QUOTA_CHECK_SECONDS: "1",
      ...(opts.pendingTtlSeconds && {
        PENDING_TTL_SECONDS: String(opts.pendingTtlSeconds),
      }),
      ...(opts.ttlSeconds && { TURN_TTL_SECONDS: String(opts.ttlSeconds) }),
      ...(opts.quotaBytes && {
        TURN_QUOTA_BYTES: String(opts.quotaBytes),
        TURN_QUOTA_ACCOUNT_ID: "account-id",
        TURN_QUOTA_API_TOKEN: "analytics-token",
      }),
    },
    outboundService: async (req) => {
      const url = new URL(req.url);
      if (url.hostname === "api.cloudflare.com") {
        const { query } = (await req.json()) as { query: string };
        quota.queries.push(query);
        return Response.json({
          data: {
            viewer: {
              accounts: [
                {
                  callsTurnUsageAdaptiveGroups: [
                    { sum: { egressBytes: quota.egressBytes } },
                  ],
                },
              ],
            },
          },
          errors: null,
        }) as never;
      }
      const revoke = /\/credentials\/([^/]+)\/revoke$/.exec(url.pathname);
      if (revoke) {
        quota.revoked.push(decodeURIComponent(revoke[1]!));
        return new Response(null, { status: 204 }) as never;
      }
      turnCalls.push({ url: req.url, body: await req.json() });
      return new Response(
        JSON.stringify({
          iceServers: [
            {
              urls: [
                "stun:stun.cloudflare.com:3478",
                "stun:stun.cloudflare.com:53",
              ],
            },
            {
              urls: [
                "turn:turn.cloudflare.com:3478?transport=udp",
                "turn:turn.cloudflare.com:53?transport=udp",
                "turns:turn.cloudflare.com:443?transport=tcp",
              ],
              username: `user-${turnCalls.length}`,
              credential: "secret",
            },
          ],
        }),
        { status: 201, headers: { "Content-Type": "application/json" } },
      ) as never;
    },
  });
  const mf = new Miniflare(options);
  return { mf, turnCalls, quota };
}

let ipCounter = 0;
/** 每次返回不同的客户端 IP，避免测试之间互相触发按 IP 限流。 */
export function freshIp(): string {
  ipCounter++;
  return `203.0.113.${ipCounter % 250}`;
}

export async function createPortal(
  mf: Miniflare,
  ip = freshIp(),
): Promise<CreatePortalResponse> {
  const res = await mf.dispatchFetch(`${ORIGIN}/api/portals`, {
    method: "POST",
    headers: { "CF-Connecting-IP": ip },
  });
  if (res.status !== 200) throw new Error(`create portal: ${res.status}`);
  return (await res.json()) as CreatePortalResponse;
}

/** 收集一条 WebSocket 连接上的 BeaconFrame。 */
export class Peer {
  private frames: BeaconFrame[] = [];
  private waiters: (() => void)[] = [];
  closed = false;

  constructor(
    readonly ws: NonNullable<
      Awaited<ReturnType<Miniflare["dispatchFetch"]>>["webSocket"]
    >,
  ) {
    ws.addEventListener("message", (e) => {
      const data = e.data as ArrayBuffer | string;
      if (typeof data === "string") return;
      this.frames.push(fromBinary(BeaconFrameSchema, new Uint8Array(data)));
      this.wake();
    });
    ws.addEventListener("close", () => {
      this.closed = true;
      this.wake();
    });
    ws.accept();
  }

  private wake() {
    for (const w of this.waiters.splice(0)) w();
  }

  /** 等待下一个 case 为 kind 的帧（跳过其他帧）。 */
  async next<K extends NonNullable<BeaconFrame["frame"]["case"]>>(
    kind: K,
    timeoutMs = 5000,
  ): Promise<Extract<BeaconFrame["frame"], { case: K }>["value"]> {
    const deadline = Date.now() + timeoutMs;
    for (;;) {
      const i = this.frames.findIndex((f) => f.frame.case === kind);
      if (i >= 0) {
        const [f] = this.frames.splice(i, 1);
        return f.frame.value as never;
      }
      const left = deadline - Date.now();
      if (left <= 0) {
        throw new Error(
          `timed out waiting for ${kind}; got ${this.frames.map((f) => f.frame.case)}`,
        );
      }
      await new Promise<void>((resolve) => {
        const t = setTimeout(resolve, left);
        this.waiters.push(() => {
          clearTimeout(t);
          resolve();
        });
      });
    }
  }

  /** 当前已收到但未取走的帧类型。 */
  pending(): (string | undefined)[] {
    return this.frames.map((f) => f.frame.case);
  }

  async waitClosed(timeoutMs = 5000): Promise<void> {
    const deadline = Date.now() + timeoutMs;
    while (!this.closed) {
      if (Date.now() > deadline) throw new Error("timed out waiting for close");
      await new Promise<void>((resolve) => {
        const t = setTimeout(resolve, 50);
        this.waiters.push(() => {
          clearTimeout(t);
          resolve();
        });
      });
    }
  }

  close() {
    this.ws.close(1000);
  }
}

export class HostPeer extends Peer {
  send(frame: MessageInitShape<typeof HostFrameSchema>["frame"]) {
    this.ws.send(toBinary(HostFrameSchema, create(HostFrameSchema, { frame })));
  }

  envelope(to: string, payload: Uint8Array, from = "host") {
    this.send({
      case: "envelope",
      value: { from, to, kind: EnvelopeKind.SIGNAL, payload },
    });
  }
}

export class ControllerPeer extends Peer {
  envelope(to: string, payload: Uint8Array, from = "spoofed") {
    this.ws.send(
      toBinary(
        ControllerFrameSchema,
        create(ControllerFrameSchema, {
          frame: {
            case: "envelope",
            value: { from, to, kind: EnvelopeKind.HELLO, payload },
          },
        }),
      ),
    );
  }
}

async function upgrade(
  mf: Miniflare,
  url: string,
  headers: Record<string, string> = {},
) {
  return mf.dispatchFetch(url, {
    headers: { Upgrade: "websocket", ...headers },
  });
}

export async function connectHost(
  mf: Miniflare,
  portal: CreatePortalResponse,
): Promise<HostPeer> {
  const res = await upgrade(
    mf,
    `${ORIGIN}/api/portals/${portal.portalId}/ws?role=host`,
    {
      Authorization: `Bearer ${portal.hostToken}`,
    },
  );
  if (!res.webSocket) throw new Error(`host upgrade: ${res.status}`);
  return new HostPeer(res.webSocket);
}

export async function hostUpgradeStatus(
  mf: Miniflare,
  portalId: string,
  token: string,
) {
  const res = await upgrade(
    mf,
    `${ORIGIN}/api/portals/${portalId}/ws?role=host`,
    {
      Authorization: `Bearer ${token}`,
    },
  );
  res.webSocket?.accept();
  res.webSocket?.close(1000);
  return res.status;
}

export async function connectController(
  mf: Miniflare,
  portalId: string,
  ip = freshIp(),
): Promise<ControllerPeer> {
  const res = await upgrade(
    mf,
    `${ORIGIN}/api/portals/${portalId}/ws?role=controller`,
    { "CF-Connecting-IP": ip },
  );
  if (!res.webSocket) throw new Error(`controller upgrade: ${res.status}`);
  return new ControllerPeer(res.webSocket);
}
