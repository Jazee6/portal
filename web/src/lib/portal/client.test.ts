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
} from "@portal/proto/beacon";
import { AccessLevel, Capability, ErrorCode } from "@portal/proto/common";
import {
  ControlHostMessageSchema,
  ControlRequestSchema,
} from "@portal/proto/control";
import {
  HelloReplySchema,
  HelloSchema,
  JoinGrantSchema,
  JoinMessageSchema,
  SdpType,
  SignalMessageSchema,
} from "@portal/proto/signal";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { type Bytes, copy, randomBytes, toBase64Url } from "./bytes";
import { respond } from "./cpace";
import {
  aad,
  deriveSession,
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
import {
  enableOpusStereo,
  type Options,
  PortalClient,
  type State,
} from "./client";
import { ShellSessions } from "./shell";
import * as storage from "./storage";

class MemoryStorage {
  private m = new Map<string, string>();
  getItem(k: string) {
    return this.m.get(k) ?? null;
  }
  setItem(k: string, v: string) {
    this.m.set(k, v);
  }
  removeItem(k: string) {
    this.m.delete(k);
  }
}

const PORTAL_ID = "0123456789";
const CONTROLLER_ID = "c0123456789ab";

// 模拟 Beacon + Host：按 docs/protocol.md 回应网页端。
interface HostBehavior {
  portalKey: Bytes;
  hello: "ack" | "silent" | ErrorCode;
  approve?: boolean;
  password?: string;
  nameplate?: string;
}

let host: HostBehavior;
let sockets: FakeSocket[];
let hello: ReturnType<typeof fromBinary<typeof HelloSchema>> | null;
let session: Session | null;

type FrameInit = MessageInitShape<typeof BeaconFrameSchema>["frame"];
type SignalInit = MessageInitShape<typeof SignalMessageSchema>["message"];

function frame(f: FrameInit) {
  return toBinary(BeaconFrameSchema, create(BeaconFrameSchema, { frame: f }));
}

class FakeSocket {
  binaryType = "";
  readyState = 1;
  private messageListener: ((e: { data: ArrayBuffer }) => void) | null = null;
  private closeListener: (() => void) | null = null;
  closed = false;
  // 这个连接上协商出的会话密钥。不用模块级的 session：上一个测试里还没跑完的 hostReceive 会在 beforeEach
  // 清空它之后才去 seal，变成未处理的 rejection（CI 上偶发）。
  session: Session | null = null;

  addEventListener(type: string, listener: never) {
    if (type === "message") this.messageListener = listener;
    if (type === "close") this.closeListener = listener;
  }

  constructor(readonly url: string) {
    sockets.push(this);
    queueMicrotask(() =>
      this.deliver({
        case: "welcome",
        value: { controllerId: CONTROLLER_ID, hostConnected: true },
      }),
    );
  }

  deliver(f: FrameInit) {
    if (!this.closed) this.messageListener?.({ data: copy(frame(f)).buffer });
  }

  close() {
    if (this.closed) return;
    this.closed = true;
    this.readyState = 3;
    this.closeListener?.();
  }

  send(data: Uint8Array) {
    const f = fromBinary(ControllerFrameSchema, data);
    if (f.frame.case !== "envelope") return;
    const env = f.frame.value;
    void hostReceive(this, env.kind, env.payload);
  }

  async signal(message: SignalInit) {
    const payload = await seal(
      (this.session ?? session)!.h2c,
      toBinary(SignalMessageSchema, create(SignalMessageSchema, { message })),
      aad(EnvelopeKind.SIGNAL, HOST_ID, CONTROLLER_ID),
    );
    this.envelope(EnvelopeKind.SIGNAL, payload);
  }

  envelope(kind: EnvelopeKind, payload: Uint8Array) {
    this.deliver({
      case: "envelope",
      value: { from: HOST_ID, to: CONTROLLER_ID, kind, payload },
    });
  }
}

async function hostReceive(
  ws: FakeSocket,
  kind: EnvelopeKind,
  payload: Uint8Array,
) {
  if (kind === EnvelopeKind.JOIN) {
    const m = fromBinary(JoinMessageSchema, payload);
    if (m.message.case !== "request") return;
    const p = joinParams(
      host.password!,
      PORTAL_ID,
      host.nameplate!,
      CONTROLLER_ID,
    );
    const { yb, isk } = await respond(p, m.message.value.share);
    const grant = toBinary(
      JoinGrantSchema,
      create(JoinGrantSchema, {
        portalId: PORTAL_ID,
        portalKey: host.portalKey,
      }),
    );
    const sealedGrant = await seal(
      await joinKey(isk),
      grant,
      joinGrantAad(CONTROLLER_ID),
    );
    ws.envelope(
      EnvelopeKind.JOIN,
      toBinary(
        JoinMessageSchema,
        create(JoinMessageSchema, {
          message: { case: "response", value: { share: yb, sealedGrant } },
        }),
      ),
    );
    return;
  }
  if (kind !== EnvelopeKind.HELLO) return;
  const k = await helloKey(host.portalKey);
  try {
    hello = fromBinary(
      HelloSchema,
      await open(k, payload, aad(EnvelopeKind.HELLO, CONTROLLER_ID, HOST_ID)),
    );
  } catch {
    return; // 解不开：丢弃，不回复。
  }
  if (host.hello === "silent") return;
  const reply = async (
    r: Parameters<typeof create<typeof HelloReplySchema>>[1],
  ) =>
    ws.envelope(
      EnvelopeKind.HELLO,
      await seal(
        k,
        toBinary(HelloReplySchema, create(HelloReplySchema, r)),
        aad(EnvelopeKind.HELLO, HOST_ID, CONTROLLER_ID),
      ),
    );
  if (host.hello !== "ack") {
    await reply({
      reply: {
        case: "reject",
        value: { code: host.hello, protocol: { major: 9 }, hostVersion: "9.0" },
      },
    });
    return;
  }
  const own = await newEphemeral();
  session = ws.session = await deriveSession(
    host.portalKey,
    own,
    hello.publicKey,
    true,
  );
  await reply({
    reply: {
      case: "ack",
      value: {
        protocol: { major: 1 },
        hostVersion: "1.2.3",
        publicKey: own.publicKey,
        capabilities: [Capability.SHELL, Capability.FILES],
      },
    },
  });
  if (host.approve) {
    await ws.signal({ case: "approvalPending", value: { timeoutSeconds: 60 } });
    return;
  }
  await admit(ws);
}

async function admit(ws: FakeSocket, access = AccessLevel.FULL) {
  await ws.signal({
    case: "admitted",
    value: { accessLevel: access, resumeToken: new Uint8Array(32).fill(7) },
  });
}

// 每个测试建的 client，结束后统一 dispose：没 dispose 的会按超时续连，打到之后测试的假 Host 上。
let clients: PortalClient[] = [];

function newClient(options: Options = {}) {
  const c = new PortalClient(PORTAL_ID, {
    base: "https://beacon.test",
    replyTimeoutMs: 200,
    env: { WebSocket: FakeSocket as unknown as typeof WebSocket },
    ...options,
  });
  clients.push(c);
  return c;
}

async function until(client: PortalClient, match: (s: State) => boolean) {
  await vi.waitFor(() => expect(match(client.getState())).toBe(true), {
    timeout: 2000,
  });
  return client.getState();
}

function storeLink(key: Bytes) {
  storage.save(PORTAL_ID, { portalKey: key });
}

afterEach(() => {
  for (const c of clients) c.dispose();
  clients = [];
});

beforeEach(() => {
  vi.stubGlobal("sessionStorage", new MemoryStorage());
  vi.stubGlobal("localStorage", new MemoryStorage());
  sockets = [];
  hello = null;
  session = null;
  host = { portalKey: randomBytes(32), hello: "ack" };
});

describe("链接进入", () => {
  test("Hello → Admitted，保存 resumeToken", async () => {
    storeLink(host.portalKey);
    const c = newClient();
    c.enter("Alice");
    const s = await until(c, (st) => st.phase === "admitted");
    expect(s).toMatchObject({
      access: AccessLevel.FULL,
      capabilities: [Capability.SHELL, Capability.FILES],
      hostVersion: "1.2.3",
      rtc: "connecting",
    });
    expect(hello?.displayName).toBe("Alice");
    expect(hello?.protocol?.major).toBe(1);
    expect(sockets[0]!.url).toBe(
      `wss://beacon.test/api/portals/${PORTAL_ID}/ws?role=controller`,
    );
    expect(storage.load(PORTAL_ID)?.resumeToken).toEqual(
      new Uint8Array(32).fill(7),
    );
    expect(storage.lastDisplayName()).toBe("Alice");
  });

  test("刷新后凭 resumeToken 续连", async () => {
    storage.save(PORTAL_ID, {
      portalKey: host.portalKey,
      displayName: "Alice",
      resumeToken: new Uint8Array(32).fill(7),
    });
    const c = newClient();
    c.enter("Alice");
    await until(c, (st) => st.phase === "admitted");
    expect(hello?.resumeToken).toEqual(new Uint8Array(32).fill(7));
  });

  test("--approve：显示与 Host 相同的 Verification Code", async () => {
    host.approve = true;
    storeLink(host.portalKey);
    const c = newClient();
    c.enter("Alice");
    const s = await until(c, (st) => st.phase === "approval");
    expect(s).toMatchObject({
      verificationCode: session!.verificationCode,
      timeoutSeconds: 60,
    });
    await admit(sockets[0]!, AccessLevel.VIEW);
    expect(await until(c, (st) => st.phase === "admitted")).toMatchObject({
      access: AccessLevel.VIEW,
    });
  });

  test("Approval 被拒绝", async () => {
    host.approve = true;
    storeLink(host.portalKey);
    const c = newClient();
    c.enter("Alice");
    await until(c, (st) => st.phase === "approval");
    await sockets[0]!.signal({
      case: "rejected",
      value: { code: ErrorCode.APPROVAL_DENIED },
    });
    expect(await until(c, (st) => st.phase === "closed")).toMatchObject({
      reason: "approvalDenied",
    });
    expect(sockets[0]!.closed).toBe(true);
  });

  test.each([
    [ErrorCode.LINK_ROTATED, "linkRotated"],
    [ErrorCode.RESUME_INVALID, "resumeInvalid"],
    [ErrorCode.PROTOCOL_INCOMPATIBLE, "webOutdated"],
  ] as const)("HelloReject %s", async (code, reason) => {
    host.hello = code;
    storeLink(host.portalKey);
    const c = newClient();
    c.enter("Alice");
    expect(await until(c, (st) => st.phase === "closed")).toMatchObject({
      reason,
      hostVersion: "9.0",
    });
  });

  test("Host 解不开 Hello（链接错误）时超时", async () => {
    storeLink(randomBytes(32));
    const c = newClient();
    c.enter("Alice");
    expect(await until(c, (st) => st.phase === "closed")).toMatchObject({
      reason: "linkInvalid",
    });
    expect(hello).toBeNull();
  });

  test("第一个 Hello 丢了：换一条连接再试一次", async () => {
    storeLink(host.portalKey);
    const send = FakeSocket.prototype.send;
    FakeSocket.prototype.send = function (data: Uint8Array) {
      if (this !== sockets[0]) send.call(this, data);
    };
    try {
      const c = newClient();
      c.enter("Alice");
      await until(c, (st) => st.phase === "admitted");
      expect(sockets.length).toBe(2);
      expect(sockets[0]!.closed).toBe(true);
    } finally {
      FakeSocket.prototype.send = send;
    }
  });

  test("HelloAck 之后没有下文：重试一次后结束，不会一直连接中", async () => {
    storeLink(host.portalKey);
    const signal = FakeSocket.prototype.signal;
    FakeSocket.prototype.signal = async () => {};
    try {
      const c = newClient();
      c.enter("Alice");
      expect(await until(c, (st) => st.phase === "closed")).toMatchObject({
        reason: "network",
      });
      expect(sockets.length).toBe(2);
    } finally {
      FakeSocket.prototype.signal = signal;
    }
  });

  test("接纳后一直没有 IceServers：按断线续连", async () => {
    storeLink(host.portalKey);
    const c = newClient({ connectTimeoutMs: 100 });
    c.enter("Alice");
    await until(
      c,
      (st) => st.phase === "admitted" && st.rtc === "reconnecting",
    );
  });

  test("被另一个标签页取代：停止续连，保留 resumeToken，可以接着用", async () => {
    storeLink(host.portalKey);
    const c = newClient();
    c.enter("Alice");
    await until(c, (st) => st.phase === "admitted");
    await sockets[0]!.signal({ case: "superseded", value: {} });
    sockets[0]!.deliver({
      case: "disconnected",
      value: { reason: DisconnectReason.KICKED },
    });
    expect(await until(c, (st) => st.phase === "closed")).toMatchObject({
      reason: "superseded",
    });
    expect(storage.load(PORTAL_ID)?.resumeToken).toEqual(
      new Uint8Array(32).fill(7),
    );
    await new Promise((r) => setTimeout(r, 1200));
    expect(sockets.length).toBe(1);
    c.enter("Alice");
    await until(c, (st) => st.phase === "admitted");
    expect(hello?.resumeToken).toEqual(new Uint8Array(32).fill(7));
  });

  test("没有 portalKey", async () => {
    const c = newClient();
    c.enter("Alice");
    expect(c.getState()).toMatchObject({
      phase: "closed",
      reason: "linkInvalid",
    });
  });

  test.each(["host", "a|b", "", "x".repeat(65)])(
    "拒绝不合法的 controllerId %j",
    async (id) => {
      storeLink(host.portalKey);
      const c = newClient();
      const ws = FakeSocket.prototype.deliver;
      FakeSocket.prototype.deliver = function (f: FrameInit) {
        if (f?.case === "welcome")
          f = { case: "welcome", value: { ...f.value, controllerId: id } };
        ws.call(this, f);
      };
      try {
        c.enter("Alice");
        expect(await until(c, (st) => st.phase === "closed")).toMatchObject({
          reason: "network",
        });
        expect(hello).toBeNull();
      } finally {
        FakeSocket.prototype.deliver = ws;
      }
    },
  );

  test("Host 离线时等待，恢复后才发 Hello", async () => {
    storeLink(host.portalKey);
    const c = newClient();
    const ws = FakeSocket.prototype.deliver;
    let first = true;
    FakeSocket.prototype.deliver = function (f: FrameInit) {
      if (first && f?.case === "welcome") {
        first = false;
        f = { case: "welcome", value: { ...f.value, hostConnected: false } };
      }
      ws.call(this, f);
    };
    try {
      c.enter("Alice");
      await until(c, (st) => st.phase === "connecting" && !st.hostOnline);
      await new Promise((r) => setTimeout(r, 300));
      expect(hello).toBeNull();
      expect(c.getState().phase).toBe("connecting");
      sockets[0]!.deliver({ case: "hostStatus", value: { connected: true } });
      await until(c, (st) => st.phase === "admitted");
    } finally {
      FakeSocket.prototype.deliver = ws;
    }
  });

  test("被踢出：作废 resumeToken", async () => {
    storeLink(host.portalKey);
    const c = newClient();
    c.enter("Alice");
    await until(c, (st) => st.phase === "admitted");
    await sockets[0]!.signal({ case: "kicked", value: {} });
    sockets[0]!.deliver({
      case: "disconnected",
      value: { reason: DisconnectReason.KICKED },
    });
    expect(await until(c, (st) => st.phase === "closed")).toMatchObject({
      reason: "kicked",
    });
    expect(storage.load(PORTAL_ID)?.resumeToken).toBeUndefined();
  });

  test("Portal 关闭", async () => {
    storeLink(host.portalKey);
    const c = newClient();
    c.enter("Alice");
    await until(c, (st) => st.phase === "admitted");
    sockets[0]!.deliver({
      case: "disconnected",
      value: { reason: DisconnectReason.PORTAL_CLOSED },
    });
    expect(await until(c, (st) => st.phase === "closed")).toMatchObject({
      reason: "portalClosed",
    });
  });

  test("接纳后、P2P 连通前信令断开：凭 resumeToken 重连", async () => {
    storeLink(host.portalKey);
    const c = newClient();
    c.enter("Alice");
    await until(c, (st) => st.phase === "admitted");
    sockets[0]!.close();
    await until(
      c,
      (st) => st.phase === "admitted" && st.rtc === "reconnecting",
    );
    await vi.waitFor(() => expect(sockets.length).toBe(2), { timeout: 3000 });
    await until(c, (st) => st.phase === "admitted" && st.rtc === "connecting");
    expect(hello?.resumeToken).toEqual(new Uint8Array(32).fill(7));
  });

  test("续连时名额已满或限流：退避重试，不结束会话", async () => {
    storeLink(host.portalKey);
    const c = newClient();
    c.enter("Alice");
    await until(c, (st) => st.phase === "admitted");
    const deliver = FakeSocket.prototype.deliver;
    const reasons = [
      DisconnectReason.PORTAL_BUSY,
      DisconnectReason.RATE_LIMITED,
    ];
    const at: number[] = [];
    FakeSocket.prototype.deliver = function (f: FrameInit) {
      const reason = f?.case === "welcome" ? reasons.shift() : undefined;
      if (f?.case === "welcome") at.push(Date.now());
      if (reason === undefined) return deliver.call(this, f);
      deliver.call(this, { case: "disconnected", value: { reason } });
      this.close();
    };
    try {
      sockets[0]!.close();
      await vi.waitFor(
        () => {
          expect(sockets.length).toBe(4);
          expect(c.getState()).toMatchObject({
            phase: "admitted",
            rtc: "connecting",
          });
        },
        { timeout: 8000 },
      );
      // 第二次被拒后的等待加倍。
      expect(at[2]! - at[1]!).toBeGreaterThan(1900);
    } finally {
      FakeSocket.prototype.deliver = deliver;
    }
  }, 10_000);

  test("首次进入时名额已满：直接结束", async () => {
    host.hello = "silent";
    storeLink(host.portalKey);
    const c = newClient({ replyTimeoutMs: 5000 });
    c.enter("Alice");
    await vi.waitFor(() => expect(hello).not.toBeNull());
    sockets[0]!.deliver({
      case: "disconnected",
      value: { reason: DisconnectReason.PORTAL_BUSY },
    });
    expect(await until(c, (st) => st.phase === "closed")).toMatchObject({
      reason: "portalBusy",
    });
  });

  test("反复接纳但 P2P 一直连不上：续连窗口到期后结束", async () => {
    storeLink(host.portalKey);
    const c = newClient();
    c.enter("Alice");
    await until(c, (st) => st.phase === "admitted");
    sockets[0]!.close();
    await vi.waitFor(() => expect(sockets.length).toBe(2), { timeout: 3000 });
    await until(c, (st) => st.phase === "admitted" && st.rtc === "connecting");
    const now = Date.now();
    const spy = vi.spyOn(Date, "now").mockReturnValue(now + 61_000);
    try {
      sockets[1]!.close();
      await vi.waitFor(() =>
        expect(c.getState()).toMatchObject({
          phase: "closed",
          reason: "connectionLost",
        }),
      );
    } finally {
      spy.mockRestore();
    }
  });

  test("接纳前信令断开", async () => {
    host.hello = "silent";
    storeLink(host.portalKey);
    const c = newClient({ replyTimeoutMs: 5000 });
    c.enter("Alice");
    await vi.waitFor(() => expect(hello).not.toBeNull());
    sockets[0]!.close();
    expect(await until(c, (st) => st.phase === "closed")).toMatchObject({
      reason: "network",
    });
  });
});

describe("Join Code", () => {
  beforeEach(() => {
    host.password = "718305";
    host.nameplate = "42";
  });

  test("同一实例被踢出后再用 Join Code 进入", async () => {
    const oldKey = randomBytes(32);
    host.portalKey = oldKey;
    storeLink(oldKey);
    const c = newClient();
    c.enter("Bob");
    await until(c, (st) => st.phase === "admitted");
    await sockets[0]!.signal({ case: "kicked", value: {} });
    await until(c, (st) => st.phase === "closed");
    host.portalKey = randomBytes(32);
    c.join({ nameplate: "42", password: "718305" }, "Bob");
    await until(c, (st) => st.phase === "admitted");
    expect(hello?.resumeToken.length).toBe(0);
    expect(toBase64Url(storage.load(PORTAL_ID)!.portalKey)).toBe(
      toBase64Url(host.portalKey),
    );
  });

  test("CPace 成功后在同一连接上 Hello", async () => {
    const c = newClient();
    c.join({ nameplate: "42", password: "718305" }, "Bob");
    await until(c, (st) => st.phase === "admitted");
    expect(sockets.length).toBe(1);
    expect(hello?.displayName).toBe("Bob");
    expect(toBase64Url(storage.load(PORTAL_ID)!.portalKey)).toBe(
      toBase64Url(host.portalKey),
    );
  });

  test("密码错误", async () => {
    const c = newClient();
    c.join({ nameplate: "42", password: "000000" }, "Bob");
    expect(await until(c, (st) => st.phase === "closed")).toMatchObject({
      reason: "joinWrong",
    });
    expect(hello).toBeNull();
    expect(storage.load(PORTAL_ID)).toBeNull();
  });

  test.each([
    [ErrorCode.JOIN_CODE_PAUSED, "joinPaused"],
    [ErrorCode.RATE_LIMITED, "rateLimited"],
    [ErrorCode.JOIN_CODE_INVALID, "joinInvalid"],
  ] as const)("JoinFailed %s", async (code, reason) => {
    const c = newClient();
    const send = FakeSocket.prototype.send;
    FakeSocket.prototype.send = function () {
      this.envelope(
        EnvelopeKind.JOIN,
        toBinary(
          JoinMessageSchema,
          create(JoinMessageSchema, {
            message: { case: "failed", value: { code } },
          }),
        ),
      );
    };
    try {
      c.join({ nameplate: "42", password: "718305" }, "Bob");
      expect(await until(c, (st) => st.phase === "closed")).toMatchObject({
        reason,
      });
    } finally {
      FakeSocket.prototype.send = send;
    }
  });
});

// ===== control 请求与 Shell Session 列表 =====

class FakeChannel {
  readyState: RTCDataChannelState = "open";
  binaryType = "";
  sent: Uint8Array[] = [];
  private listeners: Record<string, ((e: unknown) => void)[]> = {};
  constructor(readonly label: string) {}
  addEventListener(type: string, l: (e: unknown) => void) {
    (this.listeners[type] ??= []).push(l);
  }
  send(b: Uint8Array) {
    this.sent.push(b);
  }
  emit(type: string, e: unknown = {}) {
    for (const l of this.listeners[type] ?? []) l(e);
  }
  // Host → Controller
  host(message: MessageInitShape<typeof ControlHostMessageSchema>["message"]) {
    const b = toBinary(
      ControlHostMessageSchema,
      create(ControlHostMessageSchema, { message }),
    );
    this.emit("message", { data: copy(b).buffer });
  }
  lastRequest() {
    return fromBinary(ControlRequestSchema, this.sent.at(-1)!);
  }
}

let peers: FakePeer[];

class FakePeer {
  ondatachannel: ((e: { channel: FakeChannel }) => void) | null = null;
  onicecandidate = null;
  onconnectionstatechange: (() => void) | null = null;
  connectionState = "new";
  created: FakeChannel[] = [];
  configs: RTCConfiguration[] = [];
  remoteDescription: RTCSessionDescriptionInit | null = null;
  localDescription: RTCSessionDescriptionInit | null = null;
  constructor() {
    peers.push(this);
  }
  setConfiguration(c: RTCConfiguration) {
    this.configs.push(c);
  }
  async setRemoteDescription(d: RTCSessionDescriptionInit) {
    this.remoteDescription = d;
  }
  async createAnswer() {
    return { type: "answer", sdp: `answer to ${this.remoteDescription?.sdp}` };
  }
  async setLocalDescription(d: RTCSessionDescriptionInit) {
    this.localDescription = d;
  }
  async addIceCandidate() {}
  close() {}
  async getStats() {
    return new Map();
  }
  createDataChannel(label: string) {
    const ch = new FakeChannel(label);
    this.created.push(ch);
    return ch;
  }
}

// 进入并建立 control 通道。
async function connectControl(options: Options = {}) {
  peers = [];
  storeLink(host.portalKey);
  const client = newClient({
    ...options,
    env: {
      WebSocket: FakeSocket as unknown as typeof WebSocket,
      RTCPeerConnection: FakePeer as unknown as typeof RTCPeerConnection,
    },
  });
  client.enter("Alice");
  await until(client, (s) => s.phase === "admitted");
  sockets[0]!.deliver({ case: "iceServers", value: { servers: [] } });
  await vi.waitFor(() => expect(peers.length).toBe(1));
  const control = new FakeChannel("control");
  peers[0]!.ondatachannel!({ channel: control });
  await until(client, (s) => s.phase === "admitted" && s.rtc === "connected");
  return { client, control, peer: peers[0]! };
}

describe("P2P 连通超时", () => {
  test("control 通道迟迟不打开：按断线处理，凭 resumeToken 重连", async () => {
    peers = [];
    storeLink(host.portalKey);
    const c = newClient({
      connectTimeoutMs: 100,
      env: {
        WebSocket: FakeSocket as unknown as typeof WebSocket,
        RTCPeerConnection: FakePeer as unknown as typeof RTCPeerConnection,
      },
    });
    c.enter("Alice");
    await until(c, (st) => st.phase === "admitted");
    sockets[0]!.deliver({ case: "iceServers", value: { servers: [] } });
    await vi.waitFor(() => expect(peers.length).toBe(1));
    await until(
      c,
      (st) => st.phase === "admitted" && st.rtc === "reconnecting",
    );
    await vi.waitFor(() => expect(sockets.length).toBe(2), { timeout: 3000 });
    // 第二条连接的 Hello 在 WebSocket 打开之后才发出。
    await vi.waitFor(() =>
      expect(hello?.resumeToken).toEqual(new Uint8Array(32).fill(7)),
    );
    // 否则它会按 100 ms 的超时一直续连，打到之后测试的假 Host 上。
    c.dispose();
  });

  test("信令已断开时经 control 得知被取代：不再续连", async () => {
    const { client, control } = await connectControl();
    sockets[0]!.close();
    control.host({
      case: "event",
      value: { event: { case: "superseded", value: {} } },
    });
    control.emit("close");
    expect(client.getState()).toMatchObject({
      phase: "closed",
      reason: "superseded",
    });
  });

  test("control 通道已打开：不会超时", async () => {
    const { client } = await connectControl({ connectTimeoutMs: 100 });
    await new Promise((r) => setTimeout(r, 300));
    expect(client.getState()).toMatchObject({
      phase: "admitted",
      rtc: "connected",
    });
  });
});

describe("TURN 凭证续期", () => {
  test("换上新的 ICE 服务器，应答 Host 的 restart offer，连接不中断", async () => {
    const { client, peer } = await connectControl();
    sockets[0]!.deliver({
      case: "iceServers",
      value: {
        servers: [
          { urls: ["turn:turn.example.com"], username: "u2", credential: "c" },
        ],
        expiresAtUnixMs: 2n,
      },
    });
    await vi.waitFor(() =>
      expect(peer.configs.at(-1)?.iceServers).toEqual([
        { urls: ["turn:turn.example.com"], username: "u2", credential: "c" },
      ]),
    );
    await sockets[0]!.signal({
      case: "description",
      value: { type: SdpType.OFFER, sdp: "restart" },
    });
    await vi.waitFor(() =>
      expect(peer.localDescription?.sdp).toBe("answer to restart"),
    );
    expect(peers).toHaveLength(1);
    expect(client.getState()).toMatchObject({
      phase: "admitted",
      rtc: "connected",
    });
  });
});

describe("SIGNAL 重放与早到的信令", () => {
  test("重放处理过的旧 offer 不再应答", async () => {
    const { peer } = await connectControl();
    const offer = (sdp: string) =>
      sockets[0]!.signal({
        case: "description",
        value: { type: SdpType.OFFER, sdp },
      });
    await offer("restart-1");
    await offer("restart-2");
    await vi.waitFor(() =>
      expect(peer.localDescription?.sdp).toBe("answer to restart-2"),
    );
    await offer("restart-1");
    await new Promise((r) => setTimeout(r, 50));
    expect(peer.localDescription?.sdp).toBe("answer to restart-2");
  });

  test("连通后重放 Admitted / ApprovalPending / Rejected：不改变状态", async () => {
    const { client } = await connectControl();
    await admit(sockets[0]!, AccessLevel.VIEW);
    await sockets[0]!.signal({
      case: "approvalPending",
      value: { timeoutSeconds: 60 },
    });
    await sockets[0]!.signal({
      case: "rejected",
      value: { code: ErrorCode.APPROVAL_DENIED },
    });
    await new Promise((r) => setTimeout(r, 50));
    expect(client.getState()).toMatchObject({
      phase: "admitted",
      rtc: "connected",
      access: AccessLevel.FULL,
    });
  });

  test("候选与 Offer 先于 IceServers 到达，个别候选被拒绝也照常应答", async () => {
    peers = [];
    storeLink(host.portalKey);
    const client = newClient({
      env: {
        WebSocket: FakeSocket as unknown as typeof WebSocket,
        RTCPeerConnection: FakePeer as unknown as typeof RTCPeerConnection,
      },
    });
    client.enter("Alice");
    await until(client, (s) => s.phase === "admitted");
    const ws = sockets[0]!;
    // 候选甚至先于 Offer：要等设好远端描述后再加。
    await ws.signal({
      case: "iceCandidate",
      value: { candidate: "bad", sdpMid: "0" },
    });
    await ws.signal({
      case: "iceCandidate",
      value: { candidate: "good", sdpMid: "0" },
    });
    await ws.signal({
      case: "description",
      value: { type: SdpType.OFFER, sdp: "first" },
    });
    const rejected = vi
      .spyOn(FakePeer.prototype, "addIceCandidate")
      .mockImplementation(async (c?: RTCIceCandidateInit) => {
        if (c?.candidate === "bad") throw new Error("bad candidate");
      });
    ws.deliver({ case: "iceServers", value: { servers: [] } });
    await vi.waitFor(() =>
      expect(peers[0]?.localDescription?.sdp).toBe("answer to first"),
    );
    expect(rejected).toHaveBeenCalledTimes(2);
    rejected.mockRestore();
    client.dispose();
  });
});

describe("Join Code 与旧链接", () => {
  test("Join 清除本标签页旧链接的凭据", async () => {
    storage.save(PORTAL_ID, {
      portalKey: randomBytes(32),
      resumeToken: new Uint8Array(32).fill(1),
    });
    host.password = "123456";
    host.nameplate = "42";
    const client = newClient();
    client.join({ nameplate: "42", password: "123456" }, "Bob");
    expect(storage.load(PORTAL_ID)).toBeNull();
    await until(client, (s) => s.phase === "admitted");
    expect(storage.load(PORTAL_ID)?.portalKey).toEqual(host.portalKey);
    client.dispose();
  });
});

describe("TURN 配额", () => {
  test("Beacon 报告超额后，admitted 状态带上 turnQuotaExceeded", async () => {
    const { client } = await connectControl();
    expect(client.getState()).toMatchObject({ turnQuotaExceeded: false });
    sockets[0]!.deliver({
      case: "turnQuotaExceeded",
      value: { quotaBytes: 2n ** 31n },
    });
    await until(client, (s) => s.phase === "admitted" && s.turnQuotaExceeded);
  });
});

describe("control 请求", () => {
  test("按 id 对应响应，Host 的错误作为响应返回", async () => {
    const { client, control } = await connectControl();
    const a = client.request({
      request: { case: "listShellSessions", value: {} },
    });
    const idA = control.lastRequest().id;
    const b = client.request({
      request: { case: "endShellSession", value: { sessionId: "x" } },
    });
    const idB = control.lastRequest().id;
    expect(idA).not.toBe(idB);
    // 乱序响应。
    control.host({
      case: "response",
      value: {
        id: idB,
        result: { case: "error", value: { code: ErrorCode.NOT_FOUND } },
      },
    });
    control.host({
      case: "response",
      value: { id: idA, result: { case: "shellSessions", value: {} } },
    });
    expect((await a).result.case).toBe("shellSessions");
    const rb = await b;
    expect(rb.result.case === "error" && rb.result.value.code).toBe(
      ErrorCode.NOT_FOUND,
    );
    client.dispose();
  });

  test("超时与断线时 reject", async () => {
    const { client, control } = await connectControl();
    await expect(
      client.request({ request: { case: "listShellSessions", value: {} } }, 20),
    ).rejects.toMatchObject({ reason: "timeout" });
    const pending = client.request({
      request: { case: "listShellSessions", value: {} },
    });
    control.readyState = "closed";
    control.emit("close");
    await expect(pending).rejects.toMatchObject({ reason: "disconnected" });
    await expect(
      client.request({ request: { case: "listShellSessions", value: {} } }),
    ).rejects.toMatchObject({ reason: "disconnected" });
    client.dispose();
  });

  test("openChannel 只在 P2P 连通时可用", async () => {
    const { client, peer } = await connectControl();
    const dc = client.openChannel("shell:abc");
    expect(dc?.label).toBe("shell:abc");
    expect(dc?.binaryType).toBe("arraybuffer");
    expect(peer.created).toHaveLength(1);
    client.dispose();
    expect(newClient().openChannel("shell:abc")).toBeNull();
  });
});

describe("ShellSessions", () => {
  test("连通后拉取列表，跟随推送更新", async () => {
    const { client, control } = await connectControl();
    const store = new ShellSessions(client);
    expect(store.getSnapshot().loaded).toBe(false);
    const list = control.lastRequest();
    expect(list.request.case).toBe("listShellSessions");
    control.host({
      case: "response",
      value: {
        id: list.id,
        result: {
          case: "shellSessions",
          value: { sessions: [{ id: "s1", shell: "zsh", cols: 80, rows: 24 }] },
        },
      },
    });
    await vi.waitFor(() => expect(store.getSnapshot().loaded).toBe(true));
    expect(store.getSnapshot().sessions.map((s) => s.id)).toEqual(["s1"]);

    // 创建：响应先于 ShellSessionsChanged 到达时也立即出现在列表中。
    const created = store.create(100, 30);
    const req = control.lastRequest();
    expect(
      req.request.case === "createShellSession" && req.request.value,
    ).toMatchObject({ cols: 100, rows: 30 });
    control.host({
      case: "response",
      value: {
        id: req.id,
        result: { case: "shellSession", value: { id: "s2", shell: "zsh" } },
      },
    });
    expect((await created).id).toBe("s2");
    expect(store.getSnapshot().sessions.map((s) => s.id)).toEqual(["s1", "s2"]);

    // 退出：从列表移除并通知。
    const exits: [string, number][] = [];
    store.onExit((id, code) => exits.push([id, code]));
    control.host({
      case: "event",
      value: {
        event: {
          case: "shellSessionExited",
          value: { sessionId: "s1", exitCode: 3 },
        },
      },
    });
    expect(exits).toEqual([["s1", 3]]);
    expect(store.getSnapshot().sessions.map((s) => s.id)).toEqual(["s2"]);

    control.host({
      case: "event",
      value: {
        event: {
          case: "shellSessionsChanged",
          value: { sessions: [{ id: "s2", shell: "zsh", attached: 2 }] },
        },
      },
    });
    expect(store.getSnapshot().sessions[0]?.attached).toBe(2);

    // Host 拒绝：ShellError 带上错误码。
    const ended = store.end("s9");
    const endReq = control.lastRequest();
    control.host({
      case: "response",
      value: {
        id: endReq.id,
        result: { case: "error", value: { code: ErrorCode.NOT_FOUND } },
      },
    });
    await expect(ended).rejects.toMatchObject({ code: ErrorCode.NOT_FOUND });
    client.dispose();
  });
});

describe("Opus 立体声", () => {
  const answer = [
    "v=0",
    "m=audio 9 UDP/TLS/RTP/SAVPF 111 63",
    "a=rtpmap:111 opus/48000/2",
    "a=rtcp-fb:111 transport-cc",
    "a=fmtp:111 minptime=10;useinbandfec=1",
    "a=rtpmap:63 red/48000/2",
    "",
  ].join("\r\n");

  test("在 Opus 的 fmtp 里加上 stereo=1，其他行不变", () => {
    const out = enableOpusStereo(answer);
    expect(out).toContain("a=fmtp:111 minptime=10;useinbandfec=1;stereo=1\r\n");
    expect(out.split("\r\n").length).toBe(answer.split("\r\n").length);
    expect(enableOpusStereo(out)).toBe(out);
  });

  test("没有 fmtp 行时补一行；没有 Opus 时原样返回", () => {
    const bare = "m=audio 9 RTP 111\na=rtpmap:111 opus/48000/2\na=mid:2\n";
    expect(enableOpusStereo(bare)).toBe(
      "m=audio 9 RTP 111\na=rtpmap:111 opus/48000/2\na=fmtp:111 stereo=1\na=mid:2\n",
    );
    const video = "m=video 9 RTP 106\na=rtpmap:106 H264/90000\n";
    expect(enableOpusStereo(video)).toBe(video);
  });

  test("只改音频段：视频段复用同一个 Payload Type 时不动；fmtp 末尾的分号不重复", () => {
    const sdp = [
      "v=0",
      "m=video 9 UDP/TLS/RTP/SAVPF 111",
      "a=rtpmap:111 H264/90000",
      "a=fmtp:111 packetization-mode=1",
      "m=audio 9 UDP/TLS/RTP/SAVPF 111",
      "a=rtpmap:111 opus/48000/2",
      "a=fmtp:111 minptime=10;",
      "",
    ].join("\r\n");
    const out = enableOpusStereo(sdp);
    expect(out).toContain("a=fmtp:111 packetization-mode=1\r\n");
    expect(out).toContain("a=fmtp:111 minptime=10;stereo=1\r\n");
  });

  test("已经有 stereo（哪怕是 0）时不改", () => {
    const s = answer.replace("useinbandfec=1", "useinbandfec=1;stereo=0");
    expect(enableOpusStereo(s)).toBe(s);
  });
});
