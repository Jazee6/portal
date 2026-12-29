// PortalClient：框架无关的 Controller 端，负责 Beacon 连接、加密信令、CPace、RTCPeerConnection 与续连。
// 线上格式见 docs/protocol.md。React 通过 useSyncExternalStore 订阅 state。
import {
  create,
  fromBinary,
  type MessageInitShape,
  toBinary,
} from "@bufbuild/protobuf";
import {
  BeaconFrameSchema,
  ControllerFrameSchema,
  DisconnectReason,
  EnvelopeKind,
  type IceServers,
} from "@portal/proto/beacon";
import { AccessLevel, type Capability, ErrorCode } from "@portal/proto/common";
import {
  ControlHostMessageSchema,
  ControlRequestSchema,
  type ControlResponse,
} from "@portal/proto/control";
import {
  PROTOCOL_MAJOR,
  PROTOCOL_MIN_MAJOR,
  PROTOCOL_MINOR,
} from "@portal/proto/protocol";
import {
  HelloReplySchema,
  HelloSchema,
  JoinGrantSchema,
  JoinMessageSchema,
  SdpType,
  type SignalMessage,
  SignalMessageSchema,
} from "@portal/proto/signal";
import { type Bytes, copy } from "./bytes";
import { inboundVideoCodec } from "./codecs";
import { Initiator, InvalidShareError } from "./cpace";
import {
  aad,
  deriveSession,
  type Ephemeral,
  HOST_ID,
  helloKey,
  joinGrantAad,
  joinKey,
  joinParams,
  newEphemeral,
  open,
  seal,
  type Session,
} from "./crypto";
import * as storage from "./storage";

export const WEB_VERSION: string = import.meta.env.VITE_WEB_VERSION ?? "dev";

// 结束原因，界面据此展示对应的状态页。
export type CloseReason =
  | "linkInvalid" // 链接不完整，或 Host 解不开 Hello（没有回复）
  | "linkRotated"
  | "resumeInvalid"
  | "superseded" // 同一份续连凭据在别的标签页里用上了（复制标签页）
  | "hostOutdated"
  | "webOutdated"
  | "approvalDenied"
  | "approvalTimeout"
  | "kicked"
  | "portalClosed"
  | "hostLost"
  | "portalNotFound"
  | "portalBusy"
  | "rateLimited"
  | "joinInvalid"
  | "joinPaused"
  | "joinWrong"
  | "network"
  | "connectionLost"
  | "turnQuota"; // 连不上，且 Beacon 已因配额吊销 TURN（无法中继）

export type Route = "direct" | "relay";

// 输入权（Driver）的状态，来自 Host 推送的 DriverChanged。
export interface DriverState {
  you: boolean;
  hasDriver: boolean;
  // 当前 Driver 的显示名。
  name: string;
  // Host 已收回并锁定输入权，申请只能由 Host 分配。
  hostLocked: boolean;
  // Host 无法注入输入（如 macOS 未授予辅助功能权限），Driver 只能观看。
  inputUnavailable: boolean;
}

export type State =
  | { phase: "idle" }
  | { phase: "connecting"; hostOnline: boolean }
  | { phase: "approval"; verificationCode: string; timeoutSeconds: number }
  | {
      phase: "admitted";
      access: AccessLevel;
      capabilities: Capability[];
      hostVersion: string;
      // Host 的操作系统（GOOS），旧版 Host 为空。
      hostOs: string;
      rtc: "connecting" | "connected" | "reconnecting";
      // rtc 还是 connected，但已经收不到对方的包（PeerConnection 为 disconnected）：可能自己恢复，也可能十来秒后才判定断线。
      // 只用来提示，不重建连接。
      stalled: boolean;
      route: Route | null;
      // Desktop 未开放或尚未收到时为 null。
      driver: DriverState | null;
      // Beacon 已吊销本 Portal 的 TURN 凭证（流量超过配额），只能直连。
      turnQuotaExceeded: boolean;
    }
  | { phase: "closed"; reason: CloseReason; hostVersion?: string };

export interface JoinCode {
  nameplate: string;
  password: string;
}

// 可替换的环境依赖（测试中注入）。
export interface Env {
  WebSocket: typeof WebSocket;
  RTCPeerConnection: typeof RTCPeerConnection;
  fetch: typeof fetch;
}

export interface Options {
  // Beacon 的 origin，默认为当前页面。
  base?: string;
  env?: Partial<Env>;
  // 等待 Host 下一步（HelloReply、JoinResponse、Admitted）的时长（毫秒）。Hello 没有得到回复时换连接再试一次。
  replyTimeoutMs?: number;
  // 建立 PeerConnection 后等待 control 通道打开的时长（毫秒），超时按断线续连。
  connectTimeoutMs?: number;
}

type ControlListener = (
  m: ReturnType<typeof fromBinary<typeof ControlHostMessageSchema>>,
) => void;

const RESUME_WINDOW_MS = 60_000;
const RESUME_RETRY_MS = 1000;
// 续连时 Beacon 报名额已满或限流，每次等待加倍，最多这么久：来源的频率限制按分钟算，一直每秒重试只会耗尽它。
const RESUME_BACKOFF_MAX_MS = 10_000;
// WebSocket.OPEN（测试里的 WebSocket 是替身，不用它的静态常量）。
const WS_OPEN = 1;
const REQUEST_TIMEOUT_MS = 10_000;
const MAX_OFFERS = 64;
const MAX_MESSAGE = 64 << 10;

// control 请求没有得到响应：超时，或连接在响应之前断开。
export class RequestError extends Error {
  constructor(readonly reason: "timeout" | "disconnected") {
    super(`control request ${reason}`);
    this.name = "RequestError";
  }
}

interface ControlRequestInit {
  request: MessageInitShape<typeof ControlRequestSchema>["request"];
}

interface PendingRequest {
  resolve: (r: ControlResponse) => void;
  reject: (e: RequestError) => void;
  timer: ReturnType<typeof setTimeout>;
}

function defaultEnv(): Env {
  return {
    WebSocket: globalThis.WebSocket,
    RTCPeerConnection: globalThis.RTCPeerConnection,
    fetch: globalThis.fetch.bind(globalThis),
  };
}

// 解析 Join Code 的编号：成功返回 portalId。
export async function resolveNameplate(
  nameplate: string,
  options: Options = {},
): Promise<{ portalId: string } | { error: CloseReason }> {
  const env = { ...defaultEnv(), ...options.env };
  const base = options.base ?? location.origin;
  let res: Response;
  try {
    res = await env.fetch(`${base}/api/join/${encodeURIComponent(nameplate)}`, {
      method: "POST",
    });
  } catch {
    return { error: "network" };
  }
  if (res.status === 429) return { error: "rateLimited" };
  if (res.status === 404 || res.status === 400) return { error: "joinInvalid" };
  if (!res.ok) return { error: "network" };
  // 代理、WAF 或认证门户可能返回 200 的 HTML。
  let body: { portalId?: unknown };
  try {
    body = (await res.json()) as { portalId?: unknown };
  } catch {
    return { error: "network" };
  }
  return typeof body.portalId === "string" && validPortalId(body.portalId)
    ? { portalId: body.portalId }
    : { error: "network" };
}

// 与 Beacon 生成的 portalId 一致（beacon/src/ids.ts）。地址栏里的值不能原样拼进 URL 路径。
export function validPortalId(id: string): boolean {
  return /^[0-9a-hjkmnp-tv-z]{10}$/.test(id);
}

// 与 Host 的校验一致：1–64 个字母、数字、_ 或 -，不能是 Host 自己的 ID。
export function validControllerId(id: string): boolean {
  return /^[A-Za-z0-9_-]{1,64}$/.test(id) && id !== HOST_ID;
}

export class PortalClient {
  readonly portalId: string;
  private readonly env: Env;
  private readonly base: string;
  private readonly replyTimeoutMs: number;
  private readonly connectTimeoutMs: number;
  private connectTimer: ReturnType<typeof setTimeout> | undefined;

  private state: State = { phase: "idle" };
  private listeners = new Set<() => void>();
  private controlListeners = new Set<ControlListener>();

  private displayName = "";
  private portalKey: Bytes | null = null;
  private resumeToken: Bytes | null = null;

  // 当前这一次连接（WebSocket 与 Hello 之后的状态）。
  private ws: WebSocket | null = null;
  private controllerId = "";
  private pendingJoin: JoinCode | null = null;
  private cpace: Initiator | null = null;
  private ephemeral: Ephemeral | null = null;
  private helloSent = false;
  // 这次进入已因没有回复换过一次连接。
  private retried = false;
  // Approval 最多等多久（毫秒）：Host 的时限加上等待回复的时长。
  private approvalWaitMs = 0;
  // 本条信令连接上已收到 Admitted（teardown 时清除）：之后重放的 Admitted / ApprovalPending / Rejected 一律忽略。
  private admitted = false;
  // startJoin 的第一个 await 之前就占住，防止 HostStatus 重复到达时并发发出两份 JoinRequest。
  private joinStarted = false;
  private session: Session | null = null;
  private replyTimer: ReturnType<typeof setTimeout> | undefined;
  private inbound: Promise<void> = Promise.resolve();

  // WebRTC。
  private pc: RTCPeerConnection | null = null;
  private control: RTCDataChannel | null = null;
  private nextRequestId = 1;
  private requests = new Map<number, PendingRequest>();
  private iceServers: IceServers | null = null;
  private turnQuotaExceeded = false;
  private earlySignals: SignalMessage[] = [];
  private remoteCandidates: RTCIceCandidateInit[] = [];
  // 处理过的 offer（按到达顺序，最多 MAX_OFFERS 个）与最近的一个，见 replayedOffer。
  private offers = new Set<string>();
  private lastOffer: { pc: RTCPeerConnection; sdp: string } | null = null;
  private capabilities: Capability[] = [];
  private hostVersion = "";
  private hostOs = "";
  // Host 发来的桌面视频轨（P2P 连通后才有）。
  private video: MediaStream | null = null;
  private jitterTarget: number | null = null;
  private videoListeners = new Set<() => void>();
  // Host 发来的 System Audio 音频轨（Hello.audio，新版 Host 且 Desktop 开放时才有）。
  private audio: MediaStream | null = null;
  private audioListeners = new Set<() => void>();

  // 续连。
  private resumeDeadline = 0;
  // 续连中连续被 Beacon 以名额已满或限流拒绝的次数（见 RESUME_BACKOFF_MAX_MS）。
  private resumeRefused = 0;
  private resumeTimer: ReturnType<typeof setTimeout> | undefined;
  private disposed = false;
  private hostOnline = false;
  private disposeListeners = new Set<() => void>();

  constructor(portalId: string, options: Options = {}) {
    this.portalId = portalId;
    this.env = { ...defaultEnv(), ...options.env };
    this.base = options.base ?? location.origin;
    this.replyTimeoutMs = options.replyTimeoutMs ?? 10_000;
    this.connectTimeoutMs = options.connectTimeoutMs ?? 15_000;
  }

  // ===== 订阅 =====

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  };

  getState = (): State => this.state;

  onControl(listener: ControlListener): () => void {
    this.controlListeners.add(listener);
    return () => this.controlListeners.delete(listener);
  }

  private set(state: State) {
    this.state = state;
    for (const l of this.listeners) l();
  }

  private patchAdmitted(patch: Partial<Extract<State, { phase: "admitted" }>>) {
    if (this.state.phase === "admitted") this.set({ ...this.state, ...patch });
  }

  // ===== 入口 =====

  // 用链接（sessionStorage 中的 portalKey）进入；存有 resumeToken 时直接续连。
  enter(displayName: string): void {
    if (this.disposed) return;
    // 手动重试：续连窗口与 TURN 配额状态从头算。
    clearTimeout(this.resumeTimer);
    this.resumeTimer = undefined;
    this.resumeDeadline = 0;
    this.resumeRefused = 0;
    this.retried = false;
    this.turnQuotaExceeded = false;
    const stored = storage.load(this.portalId);
    if (!stored) return this.close("linkInvalid");
    this.displayName = displayName;
    this.portalKey = stored.portalKey;
    this.resumeToken = stored.resumeToken ?? null;
    storage.save(this.portalId, { ...stored, displayName });
    storage.rememberDisplayName(displayName);
    this.connect(null);
  }

  // 用 Join Code 进入：在同一条连接上先完成 CPace，再发 Hello。
  join(code: JoinCode, displayName: string): void {
    // 同一标签页里可能先用过旧链接或被踢出：Join Code 换来的是全新的凭据。
    clearTimeout(this.resumeTimer);
    this.resumeTimer = undefined;
    this.portalKey = null;
    this.resumeToken = null;
    this.resumeDeadline = 0;
    this.resumeRefused = 0;
    this.retried = false;
    this.turnQuotaExceeded = false;
    // 旧链接留下的凭据已经作废：Join 失败后的“重试”不能拿它去连。
    storage.forget(this.portalId);
    this.capabilities = [];
    this.hostVersion = "";
    this.hostOs = "";
    this.displayName = displayName;
    storage.rememberDisplayName(displayName);
    this.connect(code);
  }

  // 主动离开（或离开页面后释放）。
  dispose(): void {
    if (this.disposed) return;
    this.disposed = true;
    clearTimeout(this.resumeTimer);
    this.resumeTimer = undefined;
    this.teardown();
    // 只断开引用，不清零：这些数组可能与 storage 或下一个实例共享。
    this.portalKey = null;
    this.resumeToken = null;
    this.listeners.clear();
    this.controlListeners.clear();
    this.videoListeners.clear();
    this.audioListeners.clear();
    const fns = [...this.disposeListeners];
    this.disposeListeners.clear();
    for (const fn of fns) {
      try {
        fn();
      } catch (e) {
        console.warn("dispose listener failed:", e);
      }
    }
  }

  // 依附于这个实例的模块（Desktop、WebCodecs worker、光标缓存……）在 dispose 时释放全局资源。
  onDispose(fn: () => void): void {
    if (this.disposed) fn();
    else this.disposeListeners.add(fn);
  }

  // ===== Beacon 连接 =====

  private wsUrl(): string {
    const u = new URL(
      `/api/portals/${encodeURIComponent(this.portalId)}/ws`,
      this.base,
    );
    u.protocol = u.protocol === "https:" ? "wss:" : "ws:";
    u.searchParams.set("role", "controller");
    return u.toString();
  }

  private connect(join: JoinCode | null) {
    if (!validPortalId(this.portalId)) return this.close("linkInvalid");
    this.teardown();
    this.pendingJoin = join;
    if (this.state.phase !== "admitted") {
      this.set({ phase: "connecting", hostOnline: false });
    }
    let ws: WebSocket;
    try {
      ws = new this.env.WebSocket(this.wsUrl());
    } catch {
      return this.lost("network");
    }
    ws.binaryType = "arraybuffer";
    this.ws = ws;
    ws.addEventListener("message", (e) => {
      if (this.ws !== ws || !(e.data instanceof ArrayBuffer)) return;
      const data = new Uint8Array(e.data);
      // 逐帧顺序处理（解密是异步的）。
      this.inbound = this.inbound
        .then(() => (this.ws === ws ? this.onFrame(data) : undefined))
        .catch(() => undefined);
    });
    ws.addEventListener("close", () => {
      if (this.ws !== ws) return;
      // 先处理完已收到的帧（其中可能有 Disconnected）。
      void this.inbound.then(() => {
        if (this.ws === ws) this.onSocketLost();
      });
    });
  }

  private send(kind: EnvelopeKind, payload: Bytes) {
    // CONNECTING 时 send 会抛错，CLOSING / CLOSED 时数据被丢弃。
    if (this.ws?.readyState !== WS_OPEN) return;
    this.ws.send(
      toBinary(
        ControllerFrameSchema,
        create(ControllerFrameSchema, {
          frame: { case: "envelope", value: { to: HOST_ID, kind, payload } },
        }),
      ),
    );
  }

  private async onFrame(data: Uint8Array) {
    let frame;
    try {
      frame = fromBinary(BeaconFrameSchema, data);
    } catch {
      return;
    }
    switch (frame.frame.case) {
      case "welcome":
        // 每条连接只有一个 Welcome：重复的会换掉 controllerId，之后的 AAD 全部对不上。
        if (this.controllerId) return;
        // controllerId 进入 AAD（"portal/v1|kind|from|to"）：分隔符或 "host" 会让身份混淆。
        if (!validControllerId(frame.frame.value.controllerId))
          return this.close("network");
        this.controllerId = frame.frame.value.controllerId;
        return this.setHostOnline(frame.frame.value.hostConnected);
      case "hostStatus":
        return this.setHostOnline(frame.frame.value.connected);
      case "iceServers":
        return this.onIceServers(frame.frame.value);
      case "turnQuotaExceeded":
        this.turnQuotaExceeded = true;
        if (this.state.phase === "admitted")
          this.patchAdmitted({ turnQuotaExceeded: true });
        return;
      case "disconnected":
        return this.onDisconnected(frame.frame.value.reason);
      case "envelope": {
        const env = frame.frame.value;
        if (env.from !== HOST_ID || !this.controllerId) return;
        if (env.kind === EnvelopeKind.JOIN) return this.onJoin(env.payload);
        if (env.kind === EnvelopeKind.HELLO)
          return this.onHelloReply(env.payload);
        if (env.kind === EnvelopeKind.SIGNAL) return this.onSignal(env.payload);
      }
    }
  }

  private async setHostOnline(online: boolean) {
    this.hostOnline = online;
    if (this.state.phase === "connecting") {
      this.set({ phase: "connecting", hostOnline: online });
    }
    if (!online || !this.controllerId) {
      clearTimeout(this.replyTimer);
      return;
    }
    if (this.pendingJoin && !this.joinStarted)
      return this.startJoin(this.pendingJoin);
    if (!this.pendingJoin && !this.helloSent) return this.sendHello();
    // Host 断线又恢复时，重新计算等待回复的时限。
    this.armReplyTimer();
  }

  private onDisconnected(reason: DisconnectReason) {
    const map: Partial<Record<DisconnectReason, CloseReason>> = {
      [DisconnectReason.PORTAL_CLOSED]: "portalClosed",
      [DisconnectReason.HOST_LOST]: "hostLost",
      [DisconnectReason.KICKED]: "kicked",
      [DisconnectReason.RATE_LIMITED]: "rateLimited",
      [DisconnectReason.PORTAL_BUSY]: "portalBusy",
      [DisconnectReason.PORTAL_NOT_FOUND]: "portalNotFound",
    };
    // 被拒绝后 Host 也会踢出连接；此时已展示更具体的原因。
    if (this.state.phase === "closed") return;
    if (reason === DisconnectReason.KICKED) {
      this.resumeToken = null;
      storage.update(this.portalId, { resumeToken: undefined });
    }
    // 续连时 Portal 已不存在：说明它已被关闭。
    if (reason === DisconnectReason.PORTAL_NOT_FOUND && this.resumeToken) {
      return this.close("portalClosed");
    }
    const mapped = map[reason] ?? "network";
    // 续连时名额已满或限流多半是暂时的：在续连窗口内退避重试，不丢掉页面上的状态（如未保存的编辑）。
    if (
      (reason === DisconnectReason.PORTAL_BUSY ||
        reason === DisconnectReason.RATE_LIMITED) &&
      this.state.phase === "admitted" &&
      this.state.rtc !== "connected"
    ) {
      const delay = Math.min(
        RESUME_RETRY_MS * 2 ** this.resumeRefused++,
        RESUME_BACKOFF_MAX_MS,
      );
      return this.lost(mapped, delay);
    }
    this.close(mapped);
  }

  // WebSocket 意外断开。
  private onSocketLost() {
    this.ws = null;
    const s = this.state;
    // WebRTC 已连通时由 PeerConnection 决定去留，信令断开不影响使用。
    if (s.phase === "admitted" && s.rtc === "connected") return;
    if (s.phase === "admitted") return this.lost("connectionLost");
    this.close("network");
  }

  // 等待 Host 的下一步。从发出 JoinRequest / Hello 到开始建 PeerConnection，每一步都重新计时：
  // Host 与 Beacon 都不确认、不重发，任何一条消息丢了都不能一直停在“连接中”。
  private armReplyTimer() {
    clearTimeout(this.replyTimer);
    // Host 离线期间不计时（await 期间可能刚收到 HostStatus{connected: false}）。
    if (!this.hostOnline) return;
    // 已经在建 PeerConnection（由 connectTimer 计时），或已断线、等着续连。
    if (this.pc || this.resumeTimer !== undefined) return;
    let ms = this.replyTimeoutMs;
    if (this.state.phase === "approval") ms = this.approvalWaitMs;
    // 已接纳，等 IceServers。
    else if (this.admitted) ms = this.connectTimeoutMs;
    this.replyTimer = setTimeout(() => this.onReplyTimeout(), ms);
  }

  private onReplyTimeout() {
    // 续连时没有回复：按断线处理，在续连窗口内重试，而不是判定链接无效。
    if (this.state.phase === "admitted") return this.lost("connectionLost");
    if (this.state.phase === "approval") return this.close("approvalTimeout");
    if (this.pendingJoin) return this.close("joinInvalid");
    // Host 解不开 Hello 时不回复，但也可能只是消息丢了：换一条连接再试一次才下结论。
    if (!this.retried) {
      this.retried = true;
      return this.connect(null);
    }
    this.close(this.session ? "network" : "linkInvalid");
  }

  // ===== Join Code（CPace）=====

  private async startJoin(code: JoinCode) {
    this.joinStarted = true;
    const ws = this.ws;
    const a = await Initiator.start(
      joinParams(
        code.password,
        this.portalId,
        code.nameplate,
        this.controllerId,
      ),
    );
    if (this.stale(ws)) return;
    this.cpace = a;
    this.send(
      EnvelopeKind.JOIN,
      toBinary(
        JoinMessageSchema,
        create(JoinMessageSchema, {
          message: {
            case: "request",
            value: { nameplate: code.nameplate, share: a.share },
          },
        }),
      ),
    );
    this.armReplyTimer();
  }

  private async onJoin(payload: Uint8Array) {
    if (!this.cpace || !this.pendingJoin) return;
    let m;
    try {
      m = fromBinary(JoinMessageSchema, payload);
    } catch {
      return;
    }
    if (m.message.case === "failed") {
      const failed: Partial<Record<ErrorCode, CloseReason>> = {
        [ErrorCode.JOIN_CODE_PAUSED]: "joinPaused",
        // 失败次数已达上限，Join Code 未被消耗：稍后重试即可。
        [ErrorCode.RATE_LIMITED]: "rateLimited",
      };
      return this.close(failed[m.message.value.code] ?? "joinInvalid");
    }
    if (m.message.case !== "response") return;
    clearTimeout(this.replyTimer);
    const ws = this.ws;
    let portalKey: Bytes;
    try {
      const isk = await this.cpace.finish(m.message.value.share);
      const pt = await open(
        await joinKey(isk),
        m.message.value.sealedGrant,
        joinGrantAad(this.controllerId),
      );
      const grant = fromBinary(JoinGrantSchema, pt);
      if (grant.portalId !== this.portalId || grant.portalKey.length !== 32) {
        throw new Error("bad grant");
      }
      portalKey = copy(grant.portalKey);
    } catch (e) {
      if (this.stale(ws)) return;
      return this.close(
        e instanceof InvalidShareError ? "joinInvalid" : "joinWrong",
      );
    }
    // 解密期间离开了（或已重连）：不能把凭据写回已清除的 sessionStorage。
    if (this.stale(ws)) return;
    this.portalKey = portalKey;
    this.pendingJoin = null;
    storage.save(this.portalId, { portalKey, displayName: this.displayName });
    await this.sendHello();
  }

  // ===== Hello =====

  private async sendHello() {
    if (!this.portalKey) return;
    this.helloSent = true;
    const ws = this.ws;
    const portalKey = this.portalKey;
    const ephemeral = await newEphemeral();
    if (this.stale(ws)) return;
    this.ephemeral = ephemeral;
    const hello = create(HelloSchema, {
      protocol: { major: PROTOCOL_MAJOR, minor: PROTOCOL_MINOR },
      webVersion: WEB_VERSION,
      displayName: this.displayName,
      publicKey: ephemeral.publicKey,
      resumeToken: this.resumeToken ?? undefined,
      // 认得出主视频轨，Host 可以多带一个色度辅助视频段（4:4:4）。
      auxVideo: true,
      audio: true,
    });
    const sealed = await seal(
      await helloKey(portalKey),
      toBinary(HelloSchema, hello),
      aad(EnvelopeKind.HELLO, this.controllerId, HOST_ID),
    );
    if (this.stale(ws)) return;
    this.send(EnvelopeKind.HELLO, sealed);
    this.armReplyTimer();
  }

  private async onHelloReply(payload: Uint8Array) {
    if (!this.portalKey || !this.ephemeral || this.session) return;
    const ws = this.ws;
    let reply;
    try {
      reply = fromBinary(
        HelloReplySchema,
        await open(
          await helloKey(this.portalKey),
          payload,
          aad(EnvelopeKind.HELLO, HOST_ID, this.controllerId),
        ),
      );
    } catch {
      return;
    }
    if (this.stale(ws)) return;
    clearTimeout(this.replyTimer);
    if (reply.reply.case === "reject") {
      const r = reply.reply.value;
      this.hostVersion = r.hostVersion;
      switch (r.code) {
        case ErrorCode.LINK_ROTATED:
          return this.close("linkRotated");
        case ErrorCode.RESUME_INVALID:
          storage.update(this.portalId, { resumeToken: undefined });
          this.resumeToken = null;
          return this.close("resumeInvalid");
        default:
          return this.close(
            (r.protocol?.major ?? 0) > PROTOCOL_MAJOR
              ? "webOutdated"
              : "hostOutdated",
          );
      }
    }
    if (reply.reply.case !== "ack") return;
    const ack = reply.reply.value;
    this.hostVersion = ack.hostVersion;
    this.hostOs = ack.os;
    const major = ack.protocol?.major ?? 0;
    if (major > PROTOCOL_MAJOR) return this.close("webOutdated");
    if (major < PROTOCOL_MIN_MAJOR) return this.close("hostOutdated");
    let session: Session;
    try {
      session = await deriveSession(
        this.portalKey,
        this.ephemeral,
        ack.publicKey,
      );
    } catch {
      if (this.stale(ws)) return;
      return this.close("network");
    }
    if (this.stale(ws)) return;
    this.session = session;
    this.armReplyTimer();
    // 临时私钥只用于这一次派生。
    this.ephemeral = null;
    this.capabilities = ack.capabilities;
  }

  // ===== SIGNAL =====

  private async sendSignal(
    message: MessageInitShape<typeof SignalMessageSchema>["message"],
  ) {
    if (!this.session) return;
    const ws = this.ws;
    const session = this.session;
    const sealed = await seal(
      session.c2h,
      toBinary(SignalMessageSchema, create(SignalMessageSchema, { message })),
      aad(EnvelopeKind.SIGNAL, this.controllerId, HOST_ID),
    );
    // 加密期间重连了：旧会话的密文不能发到新连接上。
    if (this.stale(ws) || this.session !== session) return;
    this.send(EnvelopeKind.SIGNAL, sealed);
  }

  // 异步步骤 await 之后：已离开，或信令连接已换成另一条。
  private stale(ws: WebSocket | null): boolean {
    return this.disposed || this.ws !== ws;
  }

  private async onSignal(payload: Uint8Array) {
    if (!this.session) return;
    const ws = this.ws;
    let m: SignalMessage;
    try {
      m = fromBinary(
        SignalMessageSchema,
        await open(
          this.session.h2c,
          payload,
          aad(EnvelopeKind.SIGNAL, HOST_ID, this.controllerId),
        ),
      );
    } catch {
      return;
    }
    if (this.stale(ws)) return;
    // 威胁模型里 Beacon 不可信：它可以重放本次连接上更早的密文（docs/architecture.md §4.6）。
    // 接纳之后的 ApprovalPending / Admitted / Rejected 只能是重放。
    switch (m.message.case) {
      case "approvalPending":
        if (this.admitted) return;
        this.approvalWaitMs =
          m.message.value.timeoutSeconds * 1000 + this.replyTimeoutMs;
        this.set({
          phase: "approval",
          verificationCode: this.session.verificationCode,
          timeoutSeconds: m.message.value.timeoutSeconds,
        });
        return this.armReplyTimer();
      case "admitted":
        if (this.admitted) return;
        return this.onAdmitted(m.message.value);
      case "rejected":
        if (this.admitted) return;
        return this.close(
          m.message.value.code === ErrorCode.APPROVAL_TIMEOUT
            ? "approvalTimeout"
            : "approvalDenied",
        );
      case "kicked":
        this.resumeToken = null;
        storage.update(this.portalId, { resumeToken: undefined });
        return this.close("kicked");
      case "superseded":
        return this.close("superseded");
      case "description":
      case "iceCandidate":
        if (!this.pc) {
          this.earlySignals.push(m);
          return;
        }
        return this.onRtcSignal(m);
    }
  }

  private onAdmitted(a: { accessLevel: AccessLevel; resumeToken: Uint8Array }) {
    this.admitted = true;
    this.retried = false;
    this.resumeToken = copy(a.resumeToken);
    // 重新接纳不算恢复，续连期限要等 control 通道打开才清零：P2P 一直连不上时，窗口到期后结束。
    storage.update(this.portalId, { resumeToken: this.resumeToken });
    this.set({
      phase: "admitted",
      access: a.accessLevel,
      capabilities: this.capabilities,
      hostVersion: this.hostVersion,
      hostOs: this.hostOs,
      rtc: "connecting",
      stalled: false,
      route: null,
      driver: null,
      turnQuotaExceeded: this.turnQuotaExceeded,
    });
    // IceServers 可能先于 Admitted 被处理（两者经不同路径到达）。
    if (this.iceServers && !this.pc) return this.createPeer();
    this.armReplyTimer();
  }

  // ===== WebRTC =====

  private onIceServers(s: IceServers) {
    this.iceServers = s;
    if (this.pc) {
      try {
        this.pc.setConfiguration({ iceServers: toRtc(s) });
      } catch {
        // 连接正在关闭，或 ICE 服务器地址无效：沿用原来的配置。
      }
      return;
    }
    // 只在本条信令连接已被接纳时建连：续连等待期间（rtc: reconnecting）state 仍是 admitted，
    // 旧信令连接的 admitted 也还在，等它换成新连接后再建。
    if (this.admitted && this.resumeTimer === undefined)
      return this.createPeer();
  }

  private async createPeer() {
    clearTimeout(this.replyTimer);
    const pc = new this.env.RTCPeerConnection({
      iceServers: toRtc(this.iceServers!),
    });
    this.pc = pc;
    pc.onicecandidate = (e) => {
      if (this.pc !== pc || !e.candidate) return;
      const c = e.candidate.toJSON();
      void this.sendSignal({
        case: "iceCandidate",
        value: {
          candidate: c.candidate ?? "",
          sdpMid: c.sdpMid ?? undefined,
          sdpMLineIndex: c.sdpMLineIndex ?? undefined,
          usernameFragment: c.usernameFragment ?? undefined,
        },
      });
    };
    pc.ontrack = (e) => {
      if (this.pc !== pc) return;
      if (e.track.kind === "audio") {
        this.setAudio(new MediaStream([e.track]));
        return;
      }
      if (e.track.kind !== "video") return;
      // 第一个视频段是画面；之后的是 4:4:4 的色度辅助轨（Hello.auxVideo），只给接收路径 B 用。
      if (e.transceiver !== videoTransceivers(pc)[0]) {
        for (const l of this.videoListeners) l();
        return;
      }
      applyJitterTarget(e.receiver, this.jitterTarget);
      this.setVideo(e.streams[0] ?? new MediaStream([e.track]));
    };
    pc.ondatachannel = (e) => {
      if (this.pc !== pc || e.channel.label !== "control") return;
      this.attachControl(e.channel);
    };
    // Host 发起的 ICE Restart（TURN 升级到直连）不改变 connectionState，选中的候选对变了要重新判断。
    pc.oniceconnectionstatechange = () => {
      if (this.pc !== pc) return;
      const s = pc.iceConnectionState;
      if (s === "connected" || s === "completed") void this.updateRoute();
    };
    pc.onconnectionstatechange = () => {
      if (this.pc !== pc) return;
      this.patchAdmitted({ stalled: pc.connectionState === "disconnected" });
      if (pc.connectionState === "connected") void this.updateRoute();
      if (pc.connectionState === "failed" || pc.connectionState === "closed") {
        this.lost("connectionLost");
      }
    };
    // ICE 可能一直停在 checking 而不报 failed（如 Windows 防火墙的放行提示还没点、入站 UDP 被挡住）：
    // 限定时间内 control 通道没打开就按断线处理，重建 PeerConnection。
    clearTimeout(this.connectTimer);
    this.connectTimer = setTimeout(() => {
      if (this.pc === pc && this.control?.readyState !== "open") {
        this.lost("connectionLost");
      }
    }, this.connectTimeoutMs);
    // 在 inbound 链里按顺序处理完，之后到达的信令才轮到。
    const early = this.earlySignals;
    this.earlySignals = [];
    for (const m of early) {
      if (this.pc !== pc) break;
      await this.onRtcSignal(m);
    }
  }

  private attachControl(dc: RTCDataChannel) {
    dc.binaryType = "arraybuffer";
    this.control = dc;
    const opened = () => {
      if (this.control !== dc) return;
      clearTimeout(this.connectTimer);
      this.connectTimer = undefined;
      this.resumeDeadline = 0;
      this.resumeRefused = 0;
      this.patchAdmitted({ rtc: "connected" });
      void this.updateRoute();
    };
    dc.addEventListener("open", opened);
    dc.addEventListener("close", () => {
      if (this.control === dc) this.lost("connectionLost");
    });
    dc.addEventListener("message", (e) => {
      if (this.control !== dc || !(e.data instanceof ArrayBuffer)) return;
      let m;
      try {
        m = fromBinary(ControlHostMessageSchema, new Uint8Array(e.data));
      } catch {
        return;
      }
      if (m.message.case === "event") {
        const ev = m.message.value.event;
        if (ev.case === "accessLevelChanged") {
          this.patchAdmitted({ access: ev.value.accessLevel });
        } else if (ev.case === "superseded") {
          return this.close("superseded");
        } else if (ev.case === "driverChanged") {
          this.patchAdmitted({
            driver: {
              you: ev.value.you,
              hasDriver: ev.value.hasDriver,
              name: ev.value.driverDisplayName,
              hostLocked: ev.value.hostLocked,
              inputUnavailable: ev.value.inputUnavailable,
            },
          });
        }
      }
      if (m.message.case === "response") {
        const r = m.message.value;
        const pending = this.requests.get(r.id);
        if (pending) {
          this.requests.delete(r.id);
          clearTimeout(pending.timer);
          pending.resolve(r);
        }
      }
      for (const l of this.controlListeners) l(m);
    });
    if (dc.readyState === "open") opened();
  }

  // 在 control 通道上发送请求，按 id 等待响应。Host 返回的错误也作为响应交给调用方；
  // 只有超时或断线才 reject（RequestError）。
  request(
    request: ControlRequestInit,
    timeoutMs = REQUEST_TIMEOUT_MS,
  ): Promise<ControlResponse> {
    const dc = this.control;
    if (dc?.readyState !== "open") {
      return Promise.reject(new RequestError("disconnected"));
    }
    const id = this.nextRequestId;
    this.nextRequestId = id >= 0xffff_ffff ? 1 : id + 1;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.requests.delete(id);
        reject(new RequestError("timeout"));
      }, timeoutMs);
      this.requests.set(id, { resolve, reject, timer });
      try {
        dc.send(
          toBinary(
            ControlRequestSchema,
            create(ControlRequestSchema, { id, request: request.request }),
          ),
        );
      } catch {
        this.requests.delete(id);
        clearTimeout(timer);
        reject(new RequestError("disconnected"));
      }
    });
  }

  // 打开一条由 Controller 创建的 DataChannel（shell:<id>、fs、file:<id>、input、pointer），默认可靠有序。
  // Host 的 offer 已包含 application 段，无需重新协商。P2P 未连通时返回 null。
  openChannel(
    label: string,
    init: RTCDataChannelInit = { ordered: true },
  ): RTCDataChannel | null {
    if (
      !this.pc ||
      this.state.phase !== "admitted" ||
      this.state.rtc !== "connected"
    ) {
      return null;
    }
    const dc = this.pc.createDataChannel(label, init);
    dc.binaryType = "arraybuffer";
    return dc;
  }

  // 每条 DataChannel 消息的上限：64 KiB 与协商得到的 max-message-size 中较小者。
  maxMessageSize(): number {
    const n = this.pc?.sctp?.maxMessageSize ?? 0;
    return n > 0 ? Math.min(MAX_MESSAGE, n) : MAX_MESSAGE;
  }

  // 处理过的 offer 再次出现（Beacon 重放）：不能用它回退到旧的 ICE 凭证。
  // 同一连接上最近的那个除外：重新应答一次没有副作用。
  private replayedOffer(pc: RTCPeerConnection, sdp: string): boolean {
    const last = this.lastOffer;
    if (this.offers.has(sdp)) return last?.pc !== pc || last.sdp !== sdp;
    this.offers.add(sdp);
    if (this.offers.size > MAX_OFFERS)
      for (const old of this.offers) {
        this.offers.delete(old);
        break;
      }
    this.lastOffer = { pc, sdp };
    return false;
  }

  private async onRtcSignal(m: SignalMessage) {
    const pc = this.pc;
    if (!pc) return;
    try {
      if (m.message.case === "description") {
        const d = m.message.value;
        if (d.type !== SdpType.OFFER || this.replayedOffer(pc, d.sdp)) return;
        await pc.setRemoteDescription({ type: "offer", sdp: d.sdp });
        if (this.pc !== pc) return;
        const pending = this.remoteCandidates;
        this.remoteCandidates = [];
        // 个别候选被拒绝（地址族不支持等）不能耽误应答。
        for (const c of pending) await pc.addIceCandidate(c).catch(() => {});
        if (this.pc !== pc) return;
        const answer = await pc.createAnswer();
        if (this.pc !== pc) return;
        // 不加 stereo=1 时 Chrome 和 Safari 按单声道解码 System Audio（见 protocol.md §7 音频）。
        // 改过的 answer 被拒绝时用原样的，只是声音变成单声道，不能让连接失败。
        const sdp = answer.sdp ?? "";
        const stereo = enableOpusStereo(sdp);
        if (stereo === sdp) {
          await pc.setLocalDescription(answer);
        } else {
          try {
            await pc.setLocalDescription({ type: "answer", sdp: stereo });
          } catch {
            await pc.setLocalDescription(answer);
          }
        }
        if (this.pc !== pc) return;
        await this.sendSignal({
          case: "description",
          value: { type: SdpType.ANSWER, sdp: pc.localDescription?.sdp ?? "" },
        });
      } else if (m.message.case === "iceCandidate") {
        const c = m.message.value;
        if (!c.candidate) return;
        const init: RTCIceCandidateInit = {
          candidate: c.candidate,
          sdpMid: c.sdpMid ?? null,
          sdpMLineIndex: c.sdpMLineIndex ?? null,
          usernameFragment: c.usernameFragment ?? null,
        };
        if (!pc.remoteDescription) this.remoteCandidates.push(init);
        else await pc.addIceCandidate(init).catch(() => {});
      }
    } catch {
      // 无效的 SDP 或候选：等待连接失败后续连。
    }
  }

  // 直连还是经 TURN 中继。
  private async updateRoute() {
    const pc = this.pc;
    if (!pc) return;
    try {
      const stats = await pc.getStats();
      if (this.pc !== pc) return;
      let pairId: string | undefined;
      stats.forEach((s) => {
        if (s.type === "transport" && s.selectedCandidatePairId) {
          pairId = s.selectedCandidatePairId;
        }
      });
      if (!pairId) {
        // Firefox 没有 transport.selectedCandidatePairId：优先它标出的 selected，ICE Restart 后旧的 nominated 对可能还在。
        stats.forEach((s) => {
          if (s.type === "candidate-pair" && s.selected) pairId = s.id;
        });
        if (!pairId)
          stats.forEach((s) => {
            if (
              s.type === "candidate-pair" &&
              s.nominated &&
              s.state === "succeeded"
            ) {
              pairId = s.id;
            }
          });
      }
      const pair = pairId && stats.get(pairId);
      if (!pair) return;
      const local = stats.get(pair.localCandidateId);
      const remote = stats.get(pair.remoteCandidateId);
      const relay =
        local?.candidateType === "relay" || remote?.candidateType === "relay";
      this.patchAdmitted({ route: relay ? "relay" : "direct" });
    } catch {
      // getStats 不可用时不显示。
    }
  }

  // ===== 断线与续连 =====

  // 已接纳之后断线：凭 resumeToken 在 60 秒内重试，否则结束。
  private lost(reason: CloseReason, delayMs = RESUME_RETRY_MS) {
    if (this.disposed || this.state.phase === "closed") return;
    if (!this.resumeToken || !this.portalKey) return this.close(reason);
    const now = Date.now();
    if (!this.resumeDeadline) this.resumeDeadline = now + RESUME_WINDOW_MS;
    if (now >= this.resumeDeadline)
      return this.close(this.turnQuotaExceeded ? "turnQuota" : reason);
    // 先只关闭 PeerConnection：信令连接上可能还有 Disconnected（如 Portal 已关闭）尚未到达。
    this.closePeer();
    this.patchAdmitted({ rtc: "reconnecting", stalled: false, route: null });
    if (this.resumeTimer !== undefined) return;
    this.resumeTimer = setTimeout(() => {
      this.resumeTimer = undefined;
      if (!this.disposed && this.state.phase === "admitted") this.connect(null);
    }, delayMs);
  }

  private close(reason: CloseReason) {
    clearTimeout(this.resumeTimer);
    this.resumeTimer = undefined;
    this.teardown();
    this.set({
      phase: "closed",
      reason,
      hostVersion: this.hostVersion || undefined,
    });
  }

  private teardown() {
    clearTimeout(this.replyTimer);
    this.hostOnline = false;
    const ws = this.ws;
    this.ws = null;
    try {
      ws?.close();
    } catch {
      // 已关闭。
    }
    this.closePeer();
    this.controllerId = "";
    this.cpace = null;
    this.joinStarted = false;
    this.ephemeral = null;
    this.helloSent = false;
    this.admitted = false;
    this.session = null;
    this.iceServers = null;
    this.inbound = Promise.resolve();
  }

  private closePeer() {
    clearTimeout(this.connectTimer);
    this.connectTimer = undefined;
    const pc = this.pc;
    this.pc = null;
    this.control = null;
    const requests = [...this.requests.values()];
    this.requests.clear();
    for (const r of requests) {
      clearTimeout(r.timer);
      r.reject(new RequestError("disconnected"));
    }
    this.earlySignals = [];
    this.remoteCandidates = [];
    this.setVideo(null);
    this.setAudio(null);
    pc?.close();
  }

  // ===== 桌面视频 =====

  getVideo = (): MediaStream | null => this.video;

  // 当前连接的视频接收端（接收路径 B 在它上面挂 transform），没有视频时为 null。
  getVideoReceiver(): RTCRtpReceiver | null {
    return (this.pc && videoTransceivers(this.pc)[0]?.receiver) ?? null;
  }

  // 色度辅助轨的接收端（4:4:4，只有新版 Host 才带），没有时为 null。onVideo 在它到达时也会通知。
  getAuxReceiver(): RTCRtpReceiver | null {
    return (this.pc && videoTransceivers(this.pc)[1]?.receiver) ?? null;
  }

  // 主视频段的 mid（统计里按它找主视频轨的 inbound-rtp）。
  getVideoMid(): string | null {
    return (this.pc && videoTransceivers(this.pc)[0]?.mid) ?? null;
  }

  // 视频的抖动缓冲目标（毫秒），null 表示浏览器默认。之后新建的连接也沿用。
  setJitterBufferTarget(ms: number | null): void {
    this.jitterTarget = ms;
    for (const r of this.pc?.getReceivers() ?? []) {
      if (r.track.kind === "video") applyJitterTarget(r, ms);
    }
  }

  // 正在接收的视频编码（MIME 类型），没有视频或 getStats 不可用时为 null。
  async videoCodec(): Promise<string | null> {
    const stats = await this.stats();
    return stats
      ? inboundVideoCodec(
          stats,
          this.getAuxReceiver()?.track.id,
          this.getVideoMid(),
        )
      : null;
  }

  // 当前 PeerConnection 的统计；没有连接或 getStats 不可用时为 null。
  async stats(): Promise<RTCStatsReport | null> {
    const pc = this.pc;
    if (!pc) return null;
    try {
      return await pc.getStats();
    } catch {
      return null;
    }
  }

  // 调试面板用的连接状态，不含任何凭据。
  debugInfo(): {
    controllerId: string;
    signaling: boolean;
    connectionState: RTCPeerConnectionState | null;
    iceConnectionState: RTCIceConnectionState | null;
    // 视频接收端的 jitterBufferTarget（毫秒，null 为浏览器默认）；浏览器不支持时为 "unsupported"，没有视频时为 undefined。
    jitterBufferTarget: number | null | "unsupported" | undefined;
    // 应答里是否接受了 playout-delay 扩展头（还没协商时为 null）。
    playoutDelay: boolean | null;
  } {
    const pc = this.pc;
    const r = this.getVideoReceiver();
    const sdp = pc?.currentLocalDescription?.sdp;
    return {
      controllerId: this.controllerId,
      signaling: this.ws?.readyState === 1, // OPEN
      connectionState: pc?.connectionState ?? null,
      iceConnectionState: pc?.iceConnectionState ?? null,
      jitterBufferTarget: !r
        ? undefined
        : "jitterBufferTarget" in r
          ? (r as RTCRtpReceiver & { jitterBufferTarget: number | null })
              .jitterBufferTarget
          : "unsupported",
      playoutDelay: sdp ? sdp.includes(PLAYOUT_DELAY_URI) : null,
    };
  }

  onVideo = (listener: () => void): (() => void) => {
    this.videoListeners.add(listener);
    return () => this.videoListeners.delete(listener);
  };

  private setVideo(s: MediaStream | null) {
    if (this.video === s) return;
    this.video = s;
    for (const l of this.videoListeners) l();
  }

  // ===== System Audio =====

  getAudio = (): MediaStream | null => this.audio;

  onAudio = (listener: () => void): (() => void) => {
    this.audioListeners.add(listener);
    return () => this.audioListeners.delete(listener);
  };

  private setAudio(s: MediaStream | null) {
    if (this.audio === s) return;
    this.audio = s;
    for (const l of this.audioListeners) l();
  }
}

// enableOpusStereo 在 answer 的 Opus fmtp 里加上 stereo=1（浏览器按自己 answer 里的这一项决定是否按立体声解码）。
// 没有 Opus 或已经有 stereo 时原样返回。
export function enableOpusStereo(sdp: string): string {
  const eol = sdp.includes("\r\n") ? "\r\n" : "\n";
  // Payload Type 只在各自的 m= 段内有意义：只改音频段，视频段可能复用同一个编号。
  const sections: string[][] = [[]];
  for (const l of sdp.split(eol)) {
    if (l.startsWith("m=")) sections.push([]);
    sections.at(-1)!.push(l);
  }
  return sections
    .flatMap((s) => (s[0]?.startsWith("m=audio") ? stereoSection(s) : s))
    .join(eol);
}

function stereoSection(lines: string[]): string[] {
  const pts = new Set<string>();
  for (const l of lines) {
    const m = /^a=rtpmap:(\d+) opus\/48000\/2$/i.exec(l);
    if (m) pts.add(m[1]);
  }
  if (pts.size === 0) return lines;
  const out: string[] = [];
  const hasFmtp = new Set<string>();
  for (const l of lines) {
    const m = /^a=fmtp:(\d+) (.*)$/.exec(l);
    if (m && pts.has(m[1])) {
      hasFmtp.add(m[1]);
      out.push(
        /(^|;)\s*stereo=/.test(m[2]) ? l : `${l.replace(/;\s*$/, "")};stereo=1`,
      );
      continue;
    }
    out.push(l);
  }
  // 没有 fmtp 行的 Opus：紧跟 rtpmap 补一行。
  for (const pt of pts) {
    if (hasFmtp.has(pt)) continue;
    const i = out.findIndex(
      (l) => l.toLowerCase() === `a=rtpmap:${pt} opus/48000/2`,
    );
    out.splice(i + 1, 0, `a=fmtp:${pt} stereo=1`);
  }
  return out;
}

// videoTransceivers 按 m-line 顺序返回视频段：第一个是画面，第二个（有的话）是色度辅助轨。
function videoTransceivers(pc: RTCPeerConnection): RTCRtpTransceiver[] {
  return pc.getTransceivers().filter((t) => t.receiver.track.kind === "video");
}

// playout-delay RTP 扩展头（Host 在低延迟抖动缓冲时带上，见 host/internal/rtc/video.go）。
const PLAYOUT_DELAY_URI =
  "http://www.webrtc.org/experiments/rtp-hdrext/playout-delay";

// 设置接收端的抖动缓冲目标；不支持 jitterBufferTarget 的浏览器忽略。
function applyJitterTarget(r: RTCRtpReceiver, ms: number | null) {
  if (!("jitterBufferTarget" in r)) return;
  try {
    (
      r as RTCRtpReceiver & { jitterBufferTarget: number | null }
    ).jitterBufferTarget = ms;
  } catch {
    // 取值超出范围等：保持浏览器默认。
  }
}

function toRtc(s: IceServers): RTCIceServer[] {
  const servers = s.servers.map((x) => ({
    urls: x.urls,
    username: x.username || undefined,
    credential: x.credential || undefined,
  }));
  return servers.length ? servers : [{ urls: "stun:stun.cloudflare.com:3478" }];
}

export { AccessLevel };
