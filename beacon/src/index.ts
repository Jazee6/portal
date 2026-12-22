import { create, toJson } from "@bufbuild/protobuf";
import {
  CreatePortalResponseSchema,
  DisconnectReason,
  ResolveNameplateResponseSchema,
  VersionInfoSchema,
} from "@portal/proto/beacon";
import { ErrorCode, ErrorSchema } from "@portal/proto/common";
import {
  PROTOCOL_MAJOR,
  PROTOCOL_MIN_MAJOR,
  PROTOCOL_MINOR,
} from "@portal/proto/protocol";
import { type Context, Hono } from "hono";
import type { ContentfulStatusCode } from "hono/utils/http-status";
import {
  PLATFORMS,
  assetName,
  isVersion,
  releaseUrl,
  renderScript,
  runScripts,
} from "./distribution";
import { rejectWebSocket } from "./frames";
import {
  clientSource,
  hashToken,
  isPortalId,
  newHostToken,
  newPortalId,
} from "./ids";
import { nameplateRegistry } from "./nameplate-registry";
import { NAMEPLATE_RE } from "./nameplates";
import { DO_HEADER } from "./portal-do";

export { NameplateRegistry } from "./nameplate-registry";
export { PortalDO } from "./portal-do";

type Ctx = Context<{ Bindings: Env }>;

const app = new Hono<{ Bindings: Env }>();

function apiError(
  c: Ctx,
  status: ContentfulStatusCode,
  code: ErrorCode,
  message: string,
) {
  return c.json(
    toJson(ErrorSchema, create(ErrorSchema, { code, message })),
    status,
  );
}

/** 按 IP 限流的键。 */
function source(c: Ctx): string {
  return clientSource(c.req.header("CF-Connecting-IP"));
}

type WebBuild = { commit: string; sha256: string };

// 静态资源随部署固定，每个 isolate 只读一次。
let webBuildCache: Promise<WebBuild> | undefined;

/** 构建时由 scripts/web-hash.ts 写入的 /build.json；读不到（本地开发、测试）时为空，下次请求再读。 */
async function webBuild(env: Env): Promise<WebBuild> {
  const cached = (webBuildCache ??= readWebBuild(env));
  const build = await cached;
  if (!build.sha256 && webBuildCache === cached) webBuildCache = undefined;
  return build;
}

async function readWebBuild(env: Env): Promise<WebBuild> {
  const empty = { commit: "", sha256: "" };
  if (!env.ASSETS) return empty;
  try {
    // SPA 回落会把不存在的路径返回成 index.html，所以要核对内容。
    const res = await env.ASSETS.fetch("https://assets.local/build.json");
    if (!res.ok) return empty;
    const j: unknown = await res.json();
    const { commit, sha256 } = (j ?? {}) as Record<string, unknown>;
    if (typeof sha256 !== "string" || !/^[0-9a-f]{64}$/.test(sha256)) {
      return empty;
    }
    return { commit: typeof commit === "string" ? commit : "", sha256 };
  } catch {
    return empty;
  }
}

app.get("/version.json", async (c) => {
  const build = await webBuild(c.env);
  return c.json(
    toJson(
      VersionInfoSchema,
      create(VersionInfoSchema, {
        // 与网页里显示的版本取法一致（见 web/vite.config.ts）。
        webVersion:
          build.commit.replace(/^([0-9a-f]{12})[0-9a-f]*/, "$1") ||
          c.env.WEB_VERSION,
        protocolMin: { major: PROTOCOL_MIN_MAJOR, minor: 0 },
        protocolMax: { major: PROTOCOL_MAJOR, minor: PROTOCOL_MINOR },
        webBuildSha256: build.sha256,
        webCommit: build.commit,
      }),
    ),
  );
});

app.get("/run", (c) => renderScript(c, runScripts.sh));
app.get("/run.ps1", (c) => renderScript(c, runScripts.ps1));

// /dl 只做重定向，GitHub Releases 是唯一的二进制来源。
app.get("/dl/:version/checksums.txt", (c) => {
  const version = c.req.param("version");
  if (!isVersion(version)) return c.text("not found", 404);
  return c.redirect(releaseUrl(c.env, version, "checksums.txt"), 302);
});

app.get("/dl/:version/:os/:arch", (c) => {
  const { version, os, arch } = c.req.param();
  if (!isVersion(version) || !PLATFORMS[os]?.includes(arch)) {
    return c.text("not found", 404);
  }
  return c.redirect(releaseUrl(c.env, version, assetName(os, arch)), 302);
});

app.post("/api/portals", async (c) => {
  const { success } = await c.env.CREATE_PORTAL_LIMITER.limit({
    key: source(c),
  });
  if (!success)
    return apiError(c, 429, ErrorCode.RATE_LIMITED, "too many portals");

  // portalId 只有 50 bit，碰撞极少见，碰撞时重新生成。
  for (let attempt = 0; attempt < 3; attempt++) {
    const portalId = newPortalId();
    const hostToken = newHostToken();
    if (
      await c.env.PORTAL.getByName(portalId).init(
        portalId,
        await hashToken(hostToken),
      )
    ) {
      return c.json(
        toJson(
          CreatePortalResponseSchema,
          create(CreatePortalResponseSchema, { portalId, hostToken }),
        ),
      );
    }
  }
  return apiError(c, 500, ErrorCode.INTERNAL, "portal id collision");
});

app.post("/api/join/:nameplate", async (c) => {
  const nameplate = c.req.param("nameplate");
  if (!NAMEPLATE_RE.test(nameplate)) {
    return apiError(c, 400, ErrorCode.INVALID_ARGUMENT, "invalid nameplate");
  }
  const { success } = await c.env.JOIN_LIMITER.limit({ key: source(c) });
  if (!success)
    return apiError(c, 429, ErrorCode.RATE_LIMITED, "too many attempts");

  const portalId = await nameplateRegistry(c.env).resolve(nameplate);
  if (portalId === null)
    return apiError(c, 404, ErrorCode.JOIN_CODE_INVALID, "unknown nameplate");
  await c.env.PORTAL.getByName(portalId).nameplateResolved(nameplate);
  return c.json(
    toJson(
      ResolveNameplateResponseSchema,
      create(ResolveNameplateResponseSchema, { portalId }),
    ),
  );
});

app.get("/api/portals/:id/ws", async (c) => {
  const role = c.req.query("role");
  if (role !== "host" && role !== "controller") {
    return apiError(
      c,
      400,
      ErrorCode.INVALID_ARGUMENT,
      "role must be host or controller",
    );
  }
  if (c.req.header("Upgrade") !== "websocket") {
    return apiError(c, 426, ErrorCode.INVALID_ARGUMENT, "expected websocket");
  }
  const { success } = await c.env.CONNECT_LIMITER.limit({ key: source(c) });
  if (!success) {
    return role === "host"
      ? apiError(c, 429, ErrorCode.RATE_LIMITED, "too many connections")
      : rejectWebSocket(DisconnectReason.RATE_LIMITED);
  }
  const portalId = c.req.param("id");
  if (!isPortalId(portalId)) {
    return role === "host"
      ? apiError(c, 404, ErrorCode.PORTAL_NOT_FOUND, "portal not found")
      : rejectWebSocket(DisconnectReason.PORTAL_NOT_FOUND);
  }

  // 重建请求头：只带 DO 需要的内容，地区取自 request.cf，客户端无法伪造。
  const cf = c.req.raw.cf;
  const headers = new Headers({ Upgrade: "websocket", [DO_HEADER.role]: role });
  const auth = c.req.header("Authorization");
  if (role === "host" && auth) headers.set("Authorization", auth);
  if (role === "controller") {
    headers.set(DO_HEADER.source, source(c));
    headers.set(DO_HEADER.country, String(cf?.country ?? ""));
    headers.set(DO_HEADER.region, String(cf?.region ?? ""));
    headers.set(DO_HEADER.city, String(cf?.city ?? ""));
  }
  return c.env.PORTAL.getByName(portalId).fetch(
    new Request(c.req.url, { headers }),
  );
});

export default app;
