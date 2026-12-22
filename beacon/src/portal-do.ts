import { DurableObject } from "cloudflare:workers";
import { create, fromBinary, toBinary } from "@bufbuild/protobuf";
import {
  ControllerFrameSchema,
  DisconnectReason,
  type Envelope,
  EnvelopeSchema,
  type HostFrame,
  HostFrameSchema,
  type IceServers,
  IceServersSchema,
} from "@portal/proto/beacon";
import {
  type BeaconFrameInit,
  disconnect,
  rejectWebSocket,
  sendFrame,
} from "./frames";
import { hashesEqual, hashToken, newControllerId } from "./ids";
import { nameplateRegistry } from "./nameplate-registry";
import { quotaConfig, turnEgressBytes } from "./quota";
import {
  issueIceServers,
  revokeTurnCredentials,
  stunOnly,
  turnConfigured,
  turnTtlSeconds,
  turnUsernames,
} from "./turn";

/**
 * 未接纳的 Controller 与加入频率的上限：整个 Portal 一份，每个来源（见 ids.ts 的 clientSource）一份。
 * portalId 可以经 Join Code 编号得到，只有总量上限时一个人就能占满，把拿着有效链接的人挡在外面。
 */
export const MAX_PENDING_CONTROLLERS = 30;
export const MAX_PENDING_PER_SOURCE = 5;
export const MAX_JOINS_PER_MINUTE = 120;
export const MAX_JOINS_PER_SOURCE = 30;
/**
 * 未接纳的 Controller 最多停留多久（秒，可用 var PENDING_TTL_SECONDS 覆盖）。Host 会更早踢掉不发有效 Hello 的
 * 连接，这里兜底，要容得下 Host 断线宽限（60 秒）、Join（30 秒）和 Approval（60 秒）。
 */
const DEFAULT_PENDING_TTL_SECONDS = 180;
/** 超过该大小的帧直接丢弃。 */
export const MAX_FRAME_BYTES = 64 * 1024;
/** Host 在线时 Alarm 的巡检间隔，兜底处理未触发 close 事件的断线（例如 DO 重启）。 */
const WATCHDOG_MS = 10 * 60 * 1000;
/** TURN 凭证剩余有效期低于该值（且不超过 TTL 的一半）时续期。 */
const TURN_RENEW_BEFORE_MS = 60 * 60 * 1000;
/** 记录的 TURN username 上限（用于超额时吊销），超出时丢掉最早的。 */
const MAX_TURN_USERS = 500;

const HOST = "host";

type HostAttachment = { role: "host"; conn: string };
type ControllerAttachment = {
  role: "controller";
  id: string;
  country: string;
  region: string;
  city: string;
  admitted: boolean;
  joinedAt: number;
  /** 来源（IP 或 IPv6 /64），用于按来源限制未接纳的连接。 */
  source?: string;
  /** 发给它的 TURN 凭证的过期时间，没有 TURN 凭证时不设。 */
  iceExpiresAt?: number;
};
type Attachment = HostAttachment | ControllerAttachment;

/** Worker 转给 DO 的请求头：地区来自 request.cf，来源来自 CF-Connecting-IP，由 Worker 重建，客户端无法伪造。 */
export const DO_HEADER = {
  role: "x-portal-role",
  source: "x-portal-source",
  country: "x-portal-country",
  region: "x-portal-region",
  city: "x-portal-city",
} as const;

type Stored = {
  portalId: string;
  createdAt: number;
  hostTokenHash: string;
  /** 当前 Host 连接的代号；被新连接替换的旧连接据此忽略自己的 close 事件。 */
  hostConn?: string;
  /** Host 断线（或创建后尚未连上）的时间。 */
  hostLostAt?: number;
  nameplate?: string;
  /** Host 断线期间被解析的编号，重连后补发 NameplateResolved。 */
  resolvedWhileAway?: string;
  /** 最近一分钟的加入：时间与来源。 */
  joins?: { at: number; source: string }[];
  hostIce?: Uint8Array;
  /** 本 Portal 签发过的 TURN 凭证，超过配额时逐个吊销。 */
  turnUsers?: string[];
  /** TURN 流量已超过配额：凭证已吊销，不再签发。 */
  turnQuotaExceeded?: boolean;
};

/**
 * 每个 Portal 一个：按 to 转发 Envelope（不解密）、维护已接纳状态、签发 TURN 凭证、
 * 限制未接纳 Controller，以及 Host 断线宽限与清理。所有状态都放在 storage 和
 * WebSocket attachment 中，休眠后依然有效。
 */
export class PortalDO extends DurableObject<Env> {
  /** 进行中的续期和 Host 凭证签发：TURN API 是外部请求，等待期间会处理别的事件，合并成一次。 */
  private renewing: Promise<void> | null = null;
  private hostIssuing: Promise<IceServers> | null = null;

  private get graceMs(): number {
    return Number(this.env.HOST_GRACE_SECONDS) * 1000;
  }

  private async get<K extends keyof Stored>(
    key: K,
  ): Promise<Stored[K] | undefined> {
    return this.ctx.storage.get<Stored[K]>(key);
  }

  // ===== RPC（由 Worker 调用）=====

  /** 初始化新建的 Portal。portalId 碰撞（已存在）时返回 false。 */
  async init(portalId: string, hostTokenHash: string): Promise<boolean> {
    if (await this.get("portalId")) return false;
    const now = Date.now();
    await this.ctx.storage.put({
      portalId,
      hostTokenHash,
      createdAt: now,
      hostLostAt: now,
    });
    // Host 一直没连上时由 Alarm 清理。
    await this.ctx.storage.setAlarm(now + this.graceMs);
    return true;
  }

  /** 正在向 NameplateRegistry 申请编号的请求数，以及其间被解析、还没对上的编号。 */
  private allocating = 0;
  private readonly resolvedEarly = new Set<string>();

  /** NameplateRegistry 已解析 Host 持有的编号。 */
  async nameplateResolved(nameplate: string): Promise<void> {
    if ((await this.get("nameplate")) !== nameplate) {
      // 刚分配、还没记下来就被解析了：等 allocateNameplate 写入之后再通知。
      if (this.allocating) this.resolvedEarly.add(nameplate);
      return;
    }
    await this.ctx.storage.delete("nameplate");
    const host = await this.hostSocket();
    if (host) {
      sendFrame(host, { case: "nameplateResolved", value: { nameplate } });
    } else {
      // Host 处于断线宽限期：重连后补发。
      await this.ctx.storage.put("resolvedWhileAway", nameplate);
    }
  }

  // ===== WebSocket 接入 =====

  override async fetch(request: Request): Promise<Response> {
    if (request.headers.get("Upgrade") !== "websocket") {
      return new Response("Expected WebSocket", { status: 426 });
    }
    const role = request.headers.get(DO_HEADER.role);
    const hostTokenHash = await this.get("hostTokenHash");
    if (role === HOST) {
      if (!hostTokenHash)
        return new Response("Portal not found", { status: 404 });
      const token = /^Bearer (.+)$/.exec(
        request.headers.get("Authorization") ?? "",
      )?.[1];
      if (!token || !hashesEqual(await hashToken(token), hostTokenHash)) {
        return new Response("Unauthorized", { status: 401 });
      }
      return this.acceptHost();
    }
    if (!hostTokenHash)
      return rejectWebSocket(DisconnectReason.PORTAL_NOT_FOUND);
    return this.acceptController(request.headers);
  }

  private async acceptHost(): Promise<Response> {
    const wasConnected = !!(await this.hostSocket());
    for (const old of this.ctx.getWebSockets(HOST))
      disconnect(old, DisconnectReason.REPLACED);

    const { 0: client, 1: server } = new WebSocketPair();
    const conn = crypto.randomUUID();
    this.ctx.acceptWebSocket(server, [HOST]);
    server.serializeAttachment({ role: "host", conn } satisfies HostAttachment);
    await this.ctx.storage.put("hostConn", conn);
    await this.ctx.storage.delete("hostLostAt");
    // 断线宽限的 Alarm 作废，换成巡检。
    await this.ctx.storage.deleteAlarm();
    await this.scheduleWatchdog();

    // 第一帧：当前在线的完整名单，Host 据此替换本地列表。
    const controllers = this.controllers();
    sendFrame(server, {
      case: "controllerRoster",
      value: {
        controllers: controllers.map(({ att }) => ({
          controllerId: att.id,
          country: att.country,
          region: att.region,
          city: att.city,
        })),
        nameplate: (await this.get("nameplate")) ?? "",
      },
    });
    const resolved = await this.get("resolvedWhileAway");
    if (resolved) {
      sendFrame(server, {
        case: "nameplateResolved",
        value: { nameplate: resolved },
      });
      await this.ctx.storage.delete("resolvedWhileAway");
    }
    if (await this.get("turnQuotaExceeded")) {
      sendFrame(server, {
        case: "turnQuotaExceeded",
        value: this.quotaFrame(),
      });
    }
    if (!wasConnected) {
      for (const { ws } of controllers)
        sendFrame(ws, { case: "hostStatus", value: { connected: true } });
    }
    return new Response(null, { status: 101, webSocket: client });
  }

  private async acceptController(headers: Headers): Promise<Response> {
    const source = headers.get(DO_HEADER.source) ?? "";
    const fromSource = (x: { source?: string }) => x.source === source;
    const pending = this.pending().map(({ att }) => att);
    if (
      pending.length >= MAX_PENDING_CONTROLLERS ||
      pending.filter(fromSource).length >= MAX_PENDING_PER_SOURCE
    )
      return rejectWebSocket(DisconnectReason.PORTAL_BUSY);

    const now = Date.now();
    const recent = ((await this.get("joins")) ?? []).filter(
      (j) => j.at > now - 60_000,
    );
    if (
      recent.length >= MAX_JOINS_PER_MINUTE ||
      recent.filter(fromSource).length >= MAX_JOINS_PER_SOURCE
    )
      return rejectWebSocket(DisconnectReason.RATE_LIMITED);
    recent.push({ at: now, source });
    await this.ctx.storage.put("joins", recent);

    const att: ControllerAttachment = {
      role: "controller",
      id: newControllerId(),
      country: headers.get(DO_HEADER.country) ?? "",
      region: headers.get(DO_HEADER.region) ?? "",
      city: headers.get(DO_HEADER.city) ?? "",
      admitted: false,
      joinedAt: now,
      source,
    };
    const { 0: client, 1: server } = new WebSocketPair();
    this.ctx.acceptWebSocket(server, [att.id]);
    server.serializeAttachment(att);

    const host = await this.hostSocket();
    sendFrame(server, {
      case: "welcome",
      value: { controllerId: att.id, hostConnected: !!host },
    });
    if (host) {
      sendFrame(host, {
        case: "controllerJoined",
        value: {
          controllerId: att.id,
          country: att.country,
          region: att.region,
          city: att.city,
        },
      });
      // Host 不在线时 Alarm 留给断线宽限，Host 重连后再安排。
      await this.scheduleWatchdog();
    }
    return new Response(null, { status: 101, webSocket: client });
  }

  // ===== WebSocket 事件（Hibernation）=====

  override async webSocketMessage(
    ws: WebSocket,
    message: string | ArrayBuffer,
  ): Promise<void> {
    if (typeof message === "string" || message.byteLength > MAX_FRAME_BYTES)
      return;
    const att = ws.deserializeAttachment() as Attachment;
    try {
      if (att.role === HOST) {
        if ((await this.get("hostConn")) !== att.conn) return;
        await this.onHostFrame(
          fromBinary(HostFrameSchema, new Uint8Array(message)),
        );
      } else {
        const frame = fromBinary(
          ControllerFrameSchema,
          new Uint8Array(message),
        );
        if (frame.frame.case === "envelope")
          await this.onControllerEnvelope(att, frame.frame.value);
      }
    } catch (err) {
      // 格式错误的帧直接丢弃。
      console.warn("bad frame", err);
    }
  }

  override async webSocketClose(ws: WebSocket): Promise<void> {
    await this.onSocketGone(ws);
  }

  override async webSocketError(ws: WebSocket): Promise<void> {
    await this.onSocketGone(ws);
  }

  private async onSocketGone(ws: WebSocket): Promise<void> {
    const att = ws.deserializeAttachment() as Attachment | null;
    if (!att || !(await this.get("portalId"))) return;
    if (att.role === "controller") {
      await this.sendToHost({
        case: "controllerLeft",
        value: { controllerId: att.id },
      });
      return;
    }
    // 被新连接替换的旧 Host 连接：不算断线。
    if ((await this.get("hostConn")) !== att.conn) return;
    await this.ctx.storage.delete("hostConn");
    await this.hostLost();
  }

  private async hostLost(): Promise<void> {
    const now = Date.now();
    await this.ctx.storage.put("hostLostAt", now);
    await this.ctx.storage.setAlarm(now + this.graceMs);
    for (const { ws } of this.controllers()) {
      sendFrame(ws, { case: "hostStatus", value: { connected: false } });
    }
  }

  override async alarm(): Promise<void> {
    if (!(await this.get("portalId"))) {
      await this.ctx.storage.deleteAll();
      return;
    }
    const now = Date.now();
    if (await this.hostSocket()) {
      for (const { ws, att } of this.pending()) {
        if (now >= att.joinedAt + this.pendingTtlMs)
          disconnect(ws, DisconnectReason.PORTAL_BUSY);
      }
      try {
        await this.checkTurnQuota();
        if (await this.renewalDue()) await this.renewTurn();
      } finally {
        await this.scheduleWatchdog();
      }
      return;
    }
    const lostAt = await this.get("hostLostAt");
    if (lostAt === undefined) {
      // Host 连接已消失却没有收到 close 事件。
      await this.ctx.storage.delete("hostConn");
      await this.hostLost();
      return;
    }
    if (now >= lostAt + this.graceMs) {
      await this.closePortal(DisconnectReason.HOST_LOST);
    } else {
      await this.ctx.storage.setAlarm(lostAt + this.graceMs);
    }
  }

  private get pendingTtlMs(): number {
    const s = Number(
      (this.env as { PENDING_TTL_SECONDS?: string }).PENDING_TTL_SECONDS,
    );
    return (s > 0 ? s : DEFAULT_PENDING_TTL_SECONDS) * 1000;
  }

  /** Host 在线时安排下一次 Alarm：巡检，或最早一个未接纳的 Controller 到期。 */
  private async scheduleWatchdog(): Promise<void> {
    const now = Date.now();
    const expiries = this.pending().map(
      ({ att }) => att.joinedAt + this.pendingTtlMs,
    );
    // 至少隔 1 秒，避免连续触发。
    const expiry = Math.max(now + 1000, Math.min(...expiries));
    const at = Math.min(now + this.watchdogMs, expiry);
    // 已有更早的巡检时保留：否则不断有人加入会把它一直往后推。
    const current = await this.ctx.storage.getAlarm();
    if (current === null || current > at) await this.ctx.storage.setAlarm(at);
  }

  // ===== 帧处理 =====

  private async onHostFrame({ frame }: HostFrame): Promise<void> {
    switch (frame.case) {
      case "envelope": {
        // 不按“已接纳”过滤：HelloReply、ApprovalPending 都发给尚未接纳的 Controller。
        const target = this.controller(frame.value.to);
        if (target)
          sendFrame(target.ws, {
            case: "envelope",
            value: { ...frame.value, from: HOST },
          });
        return;
      }
      case "admit":
        return this.admit(frame.value.controllerId);
      case "kick": {
        const target = this.controller(frame.value.controllerId);
        if (target) disconnect(target.ws, DisconnectReason.KICKED);
        return;
      }
      case "close":
        return this.closePortal(DisconnectReason.PORTAL_CLOSED);
      case "allocateNameplate": {
        const portalId = (await this.get("portalId"))!;
        this.allocating++;
        let nameplate: string | null;
        try {
          nameplate = await nameplateRegistry(this.env).allocate(portalId);
        } finally {
          this.allocating--;
        }
        const early = nameplate !== null && this.resolvedEarly.has(nameplate);
        if (!this.allocating) this.resolvedEarly.clear();
        if (nameplate === null) {
          console.error("nameplates exhausted");
          await this.ctx.storage.delete("nameplate");
          return;
        }
        await this.ctx.storage.put("nameplate", nameplate);
        await this.ctx.storage.delete("resolvedWhileAway");
        await this.sendToHost({
          case: "nameplateAllocated",
          value: { nameplate },
        });
        if (early) await this.nameplateResolved(nameplate);
        return;
      }
      case "releaseNameplate": {
        const portalId = (await this.get("portalId"))!;
        await nameplateRegistry(this.env).release(portalId);
        await this.ctx.storage.delete("nameplate");
        return;
      }
    }
  }

  private async onControllerEnvelope(
    att: ControllerAttachment,
    envelope: Envelope,
  ): Promise<void> {
    // Controller 只能与 Host 通信。
    if (envelope.to !== HOST) return;
    await this.sendToHost({
      case: "envelope",
      value: create(EnvelopeSchema, { ...envelope, from: att.id }),
    });
  }

  private async admit(controllerId: string): Promise<void> {
    const target = this.controller(controllerId);
    if (!target || target.att.admitted) return;
    target.ws.serializeAttachment({
      ...target.att,
      admitted: true,
    } satisfies ControllerAttachment);

    const portalId = (await this.get("portalId"))!;
    if (await this.get("turnQuotaExceeded")) {
      sendFrame(target.ws, { case: "iceServers", value: stunOnly() });
      sendFrame(target.ws, {
        case: "turnQuotaExceeded",
        value: this.quotaFrame(),
      });
      await this.sendToHost({ case: "iceServers", value: stunOnly() });
      return;
    }
    // 正在续期：等它结束，它可能已经包含了这个 Controller。
    if (this.renewing) await this.renewing;
    if (this.controller(controllerId)?.att.iceExpiresAt !== undefined) return;
    // Host 的凭证临近过期：连同其他人一起续期，新来的 Controller 也在其中。
    if (await this.renewalDue()) return this.renewTurn(controllerId);
    const [controllerIce, hostIce] = await Promise.all([
      issueIceServers(this.env, portalId),
      this.hostIceServers(portalId),
    ]);
    const c = this.controller(controllerId);
    if (!c) return;
    await this.sendControllerIce(c, controllerIce);
    await this.sendToHost({ case: "iceServers", value: hostIce });
  }

  /** Host 的 TURN 凭证在多个 Controller 之间复用；没有缓存时签发。 */
  private async hostIceServers(portalId: string): Promise<IceServers> {
    const cached = await this.get("hostIce");
    if (cached) return fromBinary(IceServersSchema, cached);
    return this.issueHostIce(portalId);
  }

  private issueHostIce(portalId: string): Promise<IceServers> {
    this.hostIssuing ??= (async () => {
      const ice = await issueIceServers(this.env, portalId);
      if (ice.expiresAtUnixMs > 0n) {
        await this.ctx.storage.put("hostIce", toBinary(IceServersSchema, ice));
        await this.recordTurnUsers(ice);
      }
      return ice;
    })().finally(() => {
      this.hostIssuing = null;
    });
    return this.hostIssuing;
  }

  private async sendControllerIce(
    c: { ws: WebSocket; att: ControllerAttachment },
    ice: IceServers,
  ): Promise<void> {
    await this.recordTurnUsers(ice);
    const expires = Number(ice.expiresAtUnixMs);
    c.ws.serializeAttachment({
      ...c.att,
      admitted: true,
      iceExpiresAt: expires > 0 ? expires : undefined,
    } satisfies ControllerAttachment);
    sendFrame(c.ws, { case: "iceServers", value: ice });
  }

  // ===== TURN 凭证续期 =====

  /** 剩余有效期低于该值时续期：默认 1 小时，TTL 很短时取一半。 */
  private get renewBeforeMs(): number {
    return Math.min(
      TURN_RENEW_BEFORE_MS,
      (turnTtlSeconds(this.env) * 1000) / 2,
    );
  }

  /** Host 或任一已接纳 Controller 的 TURN 凭证临近过期。 */
  private async renewalDue(): Promise<boolean> {
    if (!turnConfigured(this.env) || (await this.get("turnQuotaExceeded")))
      return false;
    const admitted = this.controllers().filter((c) => c.att.admitted);
    if (admitted.length === 0) return false;
    const deadline = Date.now() + this.renewBeforeMs;
    const cached = await this.get("hostIce");
    if (cached) {
      const exp = fromBinary(IceServersSchema, cached).expiresAtUnixMs;
      if (exp > 0n && exp < BigInt(deadline)) return true;
    }
    return admitted.some(
      (c) => c.att.iceExpiresAt !== undefined && c.att.iceExpiresAt < deadline,
    );
  }

  /**
   * 给 Host 和所有已接纳的 Controller 换新凭证。Host 收到新凭证后对走中继的连接做 ICE restart，
   * 所以一起换：每个 TTL 周期只中断一次，Host 的 restart offer 到达时 Controller 也已经换好配置。
   * newcomer 是正在接纳的 Controller，签发失败也要给它下发（只有 STUN）。
   */
  private renewTurn(newcomer?: string): Promise<void> {
    this.renewing ??= this.doRenewTurn(newcomer).finally(() => {
      this.renewing = null;
    });
    return this.renewing;
  }

  private async doRenewTurn(newcomer?: string): Promise<void> {
    const portalId = (await this.get("portalId"))!;
    const ids = this.controllers()
      .filter((c) => c.att.admitted)
      .map((c) => c.att.id);
    const [hostIce, ...controllerIce] = await Promise.all([
      this.issueHostIce(portalId),
      ...ids.map(() => issueIceServers(this.env, portalId)),
    ]);
    // 先发给 Controller：Host 的 restart offer 经 Beacon 转发，同一条 WebSocket 上排在新配置之后。
    // 签发期间可能有人离开，按 id 重新取连接。
    for (const [i, id] of ids.entries()) {
      const c = this.controller(id);
      const ice = controllerIce[i]!;
      if (c && (ice.expiresAtUnixMs > 0n || id === newcomer))
        await this.sendControllerIce(c, ice);
    }
    if (hostIce.expiresAtUnixMs > 0n) {
      await this.sendToHost({ case: "iceServers", value: hostIce });
    } else if (newcomer) {
      // 签发失败：沿用旧凭证（过期时间不变，Host 不会 restart），等下次巡检重试。
      const cached = await this.get("hostIce");
      await this.sendToHost({
        case: "iceServers",
        value: cached ? fromBinary(IceServersSchema, cached) : hostIce,
      });
    }
  }

  // ===== TURN 软配额 =====

  /** 巡检间隔：不长于 WATCHDOG_MS、配额查询间隔和续期提前量的一半。 */
  private get watchdogMs(): number {
    const cfg = quotaConfig(this.env);
    return Math.min(
      WATCHDOG_MS,
      cfg?.intervalMs ?? Infinity,
      this.renewBeforeMs / 2,
    );
  }

  private quotaFrame() {
    return { quotaBytes: BigInt(quotaConfig(this.env)?.bytes ?? 0) };
  }

  private async recordTurnUsers(ice: IceServers): Promise<void> {
    const added = turnUsernames(ice);
    if (added.length === 0) return;
    const users = [
      ...new Set([...((await this.get("turnUsers")) ?? []), ...added]),
    ];
    await this.ctx.storage.put("turnUsers", users.slice(-MAX_TURN_USERS));
  }

  /** 查询本 Portal 的 TURN 用量，超过配额时吊销全部凭证并通知 Host 和已接纳的 Controller。 */
  private async checkTurnQuota(): Promise<void> {
    const cfg = quotaConfig(this.env);
    if (!cfg) return;
    // 只有签发过 TURN 凭证才查询，纯 P2P 的 Portal 不消耗 GraphQL 限额；已超额时只需补吊销失败的凭证。
    if (!(await this.get("turnUsers"))?.length) return;
    if (!(await this.get("turnQuotaExceeded"))) {
      const portalId = (await this.get("portalId"))!;
      // 配额上线之前创建的 Portal 没有 createdAt：凭证 TTL 之前的流量不可能属于它。
      const since =
        (await this.get("createdAt")) ??
        Date.now() - turnTtlSeconds(this.env) * 1000;
      const used = await turnEgressBytes(cfg, portalId, since);
      if (used === null || used < cfg.bytes) return;
      console.log("TURN quota exceeded", portalId, used);
      await this.ctx.storage.put("turnQuotaExceeded", true);
      await this.ctx.storage.delete("hostIce");
      const frame = this.quotaFrame();
      await this.sendToHost({ case: "turnQuotaExceeded", value: frame });
      for (const { ws, att } of this.controllers()) {
        if (att.admitted)
          sendFrame(ws, { case: "turnQuotaExceeded", value: frame });
      }
    }
    // 查询期间可能又签发了凭证，超额标记写入后再读一次。
    const users = (await this.get("turnUsers")) ?? [];
    const failed = await revokeTurnCredentials(this.env, users);
    if (failed.length) await this.ctx.storage.put("turnUsers", failed);
    else await this.ctx.storage.delete("turnUsers");
  }

  /** 通知所有人、回收编号、清空状态。 */
  private async closePortal(reason: DisconnectReason): Promise<void> {
    const portalId = await this.get("portalId");
    for (const { ws } of this.controllers()) disconnect(ws, reason);
    for (const ws of this.ctx.getWebSockets(HOST)) {
      try {
        ws.close(1000, DisconnectReason[reason]);
      } catch {
        // 已关闭。
      }
    }
    if (portalId) await nameplateRegistry(this.env).release(portalId);
    await this.ctx.storage.deleteAlarm();
    await this.ctx.storage.deleteAll();
  }

  // ===== 连接查询 =====

  private async hostSocket(): Promise<WebSocket | undefined> {
    const conn = await this.get("hostConn");
    if (!conn) return undefined;
    return this.ctx
      .getWebSockets(HOST)
      .find(
        (ws) =>
          ws.readyState === WebSocket.OPEN &&
          (ws.deserializeAttachment() as HostAttachment).conn === conn,
      );
  }

  private async sendToHost(frame: BeaconFrameInit): Promise<void> {
    const host = await this.hostSocket();
    if (host) sendFrame(host, frame);
  }

  private controllers(): { ws: WebSocket; att: ControllerAttachment }[] {
    return this.ctx
      .getWebSockets()
      .filter((ws) => ws.readyState === WebSocket.OPEN)
      .map((ws) => ({ ws, att: ws.deserializeAttachment() as Attachment }))
      .filter(
        (c): c is { ws: WebSocket; att: ControllerAttachment } =>
          c.att?.role === "controller",
      );
  }

  /** 还没被 Host 接纳的 Controller。 */
  private pending() {
    return this.controllers().filter(({ att }) => !att.admitted);
  }

  private controller(
    id: string,
  ): { ws: WebSocket; att: ControllerAttachment } | undefined {
    if (id === HOST) return undefined;
    return this.controllers().find(({ att }) => att.id === id);
  }
}
