// C-3 / C-4 / C-10 / C-11 的回归测试：异步信令 await 期间离开、重连与通道替换的竞态。
// 每个用例都用可控的 gate 把客户端卡在被测的 await 上，确认真的走到了那一步再制造竞态。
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
import { AccessLevel, Capability } from "@portal/proto/common";
import { ControlHostMessageSchema } from "@portal/proto/control";
import {
  HelloReplySchema,
  HelloSchema,
  JoinGrantSchema,
  JoinMessageSchema,
  SignalMessageSchema,
} from "@portal/proto/signal";
import { afterEach, beforeEach, describe, expect, test, vi } from "vitest";
import { type Bytes, copy, randomBytes } from "./bytes";
import { type Options, PortalClient, type State } from "./client";
import { Initiator, respond } from "./cpace";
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
import * as storage from "./storage";

// 下一次 newEphemeral / seal 调用先经过这里（用一次即清除），测试借此卡住客户端的 await。
type Hook = <T>(run: () => Promise<T>) => Promise<T>;
const hooks = vi.hoisted(() => ({
  newEphemeral: null as Hook | null,
  seal: null as Hook | null,
}));
const take = vi.hoisted(() => (name: "newEphemeral" | "seal"): Hook => {
  const h = hooks[name];
  hooks[name] = null;
  return h ?? ((run) => run());
});

vi.mock("./crypto", async (importOriginal) => {
  const m = await importOriginal<typeof import("./crypto")>();
  return {
    ...m,
    newEphemeral: () => take("newEphemeral")(() => m.newEphemeral()),
    seal: (...a: Parameters<typeof m.seal>) => take("seal")(() => m.seal(...a)),
  };
});

// 可控的卡点：wrap 进入时记下 reached，release 之后才执行原函数，原函数返回时 resumed 决议。
function gate() {
  let release!: () => void;
  const opened = new Promise<void>((r) => (release = r));
  let finish!: () => void;
  const resumed = new Promise<void>((r) => (finish = r));
  const g = {
    reached: false,
    release,
    resumed,
    async wrap<T>(run: () => Promise<T>): Promise<T> {
      g.reached = true;
      await opened;
      try {
        return await run();
      } finally {
        finish();
      }
    },
  };
  return g;
}

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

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
const CODE = { nameplate: "42", password: "718305" };

// 模拟 Beacon + Host（client.test.ts 的精简版）。
interface HostBehavior {
  portalKey: Bytes;
  hello: "ack" | "silent";
  // false：只回 HelloAck，Admitted 由测试自己发。
  autoAdmit: boolean;
}

let host: HostBehavior;
let sockets: FakeSocket[];
let session: Session | null;
// 新建的 WebSocket 在 Welcome 之前先收到的帧（测试 Beacon 的到达顺序）。
let beforeWelcome: ((ws: FakeSocket) => void) | null;

type FrameInit = MessageInitShape<typeof BeaconFrameSchema>["frame"];
type SignalInit = MessageInitShape<typeof SignalMessageSchema>["message"];

function frame(f: FrameInit) {
  return toBinary(BeaconFrameSchema, create(BeaconFrameSchema, { frame: f }));
}

class FakeSocket {
  binaryType = "";
  readyState = 1;
  // 客户端真正调用 send 的次数（包括被拒绝的）。
  sendCalls = 0;
  // 已发出的信封种类。
  sent: EnvelopeKind[] = [];
  closed = false;
  private messageListener: ((e: { data: ArrayBuffer }) => void) | null = null;
  private closeListener: (() => void) | null = null;

  addEventListener(type: string, listener: never) {
    if (type === "message") this.messageListener = listener;
    if (type === "close") this.closeListener = listener;
  }

  constructor(readonly url: string) {
    sockets.push(this);
    queueMicrotask(() => {
      const hook = beforeWelcome;
      beforeWelcome = null;
      hook?.(this);
      this.deliver({
        case: "welcome",
        value: { controllerId: CONTROLLER_ID, hostConnected: true },
      });
    });
  }

  count(kind: EnvelopeKind) {
    return this.sent.filter((k) => k === kind).length;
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
    this.sendCalls++;
    // 与浏览器一致：CONNECTING 时抛 InvalidStateError。
    if (this.readyState !== 1) throw new Error("InvalidStateError");
    const f = fromBinary(ControllerFrameSchema, data);
    if (f.frame.case !== "envelope") return;
    const env = f.frame.value;
    this.sent.push(env.kind);
    void hostReceive(this, env.kind, env.payload);
  }

  async signal(message: SignalInit) {
    const payload = await seal(
      session!.h2c,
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
      CODE.password,
      PORTAL_ID,
      CODE.nameplate,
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
  let hello;
  try {
    hello = fromBinary(
      HelloSchema,
      await open(k, payload, aad(EnvelopeKind.HELLO, CONTROLLER_ID, HOST_ID)),
    );
  } catch {
    return;
  }
  if (host.hello === "silent") return;
  const own = await newEphemeral();
  session = await deriveSession(host.portalKey, own, hello.publicKey, true);
  ws.envelope(
    EnvelopeKind.HELLO,
    await seal(
      k,
      toBinary(
        HelloReplySchema,
        create(HelloReplySchema, {
          reply: {
            case: "ack",
            value: {
              protocol: { major: 1 },
              hostVersion: "1.2.3",
              publicKey: own.publicKey,
              capabilities: [Capability.SHELL],
            },
          },
        }),
      ),
      aad(EnvelopeKind.HELLO, HOST_ID, CONTROLLER_ID),
    ),
  );
  if (host.autoAdmit) await admit(ws);
}

async function admit(ws: FakeSocket) {
  await ws.signal({
    case: "admitted",
    value: {
      accessLevel: AccessLevel.FULL,
      resumeToken: new Uint8Array(32).fill(7),
    },
  });
}

class FakeChannel {
  readyState: RTCDataChannelState = "open";
  binaryType = "";
  private listeners: Record<string, ((e: unknown) => void)[]> = {};
  constructor(readonly label: string) {}
  addEventListener(type: string, l: (e: unknown) => void) {
    (this.listeners[type] ??= []).push(l);
  }
  send() {}
  emit(type: string, e: unknown = {}) {
    for (const l of this.listeners[type] ?? []) l(e);
  }
  host(message: MessageInitShape<typeof ControlHostMessageSchema>["message"]) {
    const b = toBinary(
      ControlHostMessageSchema,
      create(ControlHostMessageSchema, { message }),
    );
    this.emit("message", { data: copy(b).buffer });
  }
}

let peers: FakePeer[];

class FakePeer {
  ondatachannel: ((e: { channel: FakeChannel }) => void) | null = null;
  onicecandidate: ((e: { candidate: unknown }) => void) | null = null;
  onconnectionstatechange: (() => void) | null = null;
  oniceconnectionstatechange: (() => void) | null = null;
  connectionState = "new";
  iceConnectionState = "new";
  remoteDescription: RTCSessionDescriptionInit | null = null;
  localDescription: RTCSessionDescriptionInit | null = null;
  getStats: () => Promise<Map<string, unknown>> = async () => new Map();
  constructor() {
    peers.push(this);
  }
  setConfiguration() {}
  async setRemoteDescription(d: RTCSessionDescriptionInit) {
    this.remoteDescription = d;
  }
  async createAnswer() {
    return { type: "answer", sdp: "answer" };
  }
  async setLocalDescription(d: RTCSessionDescriptionInit) {
    this.localDescription = d;
  }
  async addIceCandidate() {}
  close() {}
}

// 选中的候选对经 TURN 中继。
function relayStats() {
  return new Map<string, unknown>([
    ["t", { type: "transport", selectedCandidatePairId: "p" }],
    [
      "p",
      { type: "candidate-pair", localCandidateId: "l", remoteCandidateId: "r" },
    ],
    ["l", { type: "local-candidate", candidateType: "relay" }],
    ["r", { type: "remote-candidate", candidateType: "host" }],
  ]);
}

// 每个用例结束时全部 dispose：断言失败时残留的续连定时器不能打到下一个用例的假 Host 上。
let clients: PortalClient[];

function newClient(options: Options = {}) {
  const c = new PortalClient(PORTAL_ID, {
    base: "https://beacon.test",
    replyTimeoutMs: 200,
    env: {
      WebSocket: FakeSocket as unknown as typeof WebSocket,
      RTCPeerConnection: FakePeer as unknown as typeof RTCPeerConnection,
    },
    ...options,
  });
  clients.push(c);
  return c;
}

async function until(
  client: PortalClient,
  match: (s: State) => boolean,
  timeout = 2000,
) {
  await vi.waitFor(() => expect(match(client.getState())).toBe(true), {
    timeout,
  });
  return client.getState();
}

function storeLink(key: Bytes) {
  storage.save(PORTAL_ID, { portalKey: key });
}

const reconnecting = (s: State) =>
  s.phase === "admitted" && s.rtc === "reconnecting";
// 续连后新连接上的 Admitted 把 rtc 改回 connecting。
const readmitted = (s: State) =>
  s.phase === "admitted" && s.rtc === "connecting";

// 进入并建立 control 通道。
async function connectControl(options: Options = {}) {
  storeLink(host.portalKey);
  const client = newClient(options);
  client.enter("Alice");
  await until(client, (s) => s.phase === "admitted");
  sockets[0]!.deliver({ case: "iceServers", value: { servers: [] } });
  await vi.waitFor(() => expect(peers.length).toBe(1));
  const control = new FakeChannel("control");
  peers[0]!.ondatachannel!({ channel: control });
  await until(client, (s) => s.phase === "admitted" && s.rtc === "connected");
  return { client, control, peer: peers[0]! };
}

// 让 PeerConnection 产生一个本地候选（客户端会加密后经信令发给 Host）。
function emitCandidate(peer: FakePeer) {
  peer.onicecandidate!({
    candidate: { toJSON: () => ({ candidate: "candidate:1", sdpMid: "0" }) },
  });
}

beforeEach(() => {
  vi.stubGlobal("sessionStorage", new MemoryStorage());
  vi.stubGlobal("localStorage", new MemoryStorage());
  sockets = [];
  peers = [];
  clients = [];
  session = null;
  beforeWelcome = null;
  hooks.newEphemeral = null;
  hooks.seal = null;
  host = { portalKey: randomBytes(32), hello: "ack", autoAdmit: true };
});

afterEach(() => {
  for (const c of clients) c.dispose();
  vi.restoreAllMocks();
});

describe("C-3 异步信令 await 期间离开或重连", () => {
  test("CPace 起步期间重连：旧的 startJoin 不向新连接再发 JoinRequest", async () => {
    const g = gate();
    const realStart = Initiator.start.bind(Initiator);
    vi.spyOn(Initiator, "start").mockImplementationOnce((p, y) =>
      g.wrap(() => realStart(p, y)),
    );
    const c = newClient();
    c.join(CODE, "Bob");
    await vi.waitFor(() => expect(g.reached).toBe(true));
    // 第一条连接卡在 Initiator.start 上时重新 Join：换成第二条连接。
    c.join(CODE, "Bob");
    await until(c, (s) => s.phase === "admitted");
    expect(sockets).toHaveLength(2);
    g.release();
    await g.resumed;
    // 比 replyTimeoutMs（200 ms）长：旧流程若重新启动了 replyTimer，到期后会按断线续连。
    await sleep(300);
    expect(sockets[0]!.count(EnvelopeKind.JOIN)).toBe(0);
    expect(sockets[1]!.count(EnvelopeKind.JOIN)).toBe(1);
    expect(sockets).toHaveLength(2);
    expect(c.getState()).toMatchObject({
      phase: "admitted",
      rtc: "connecting",
    });
    c.dispose();
  });

  test("CPace 起步期间 dispose：不发 JoinRequest，也不留会到期的 replyTimer", async () => {
    const g = gate();
    const realStart = Initiator.start.bind(Initiator);
    vi.spyOn(Initiator, "start").mockImplementationOnce((p, y) =>
      g.wrap(() => realStart(p, y)),
    );
    const c = newClient({ replyTimeoutMs: 50 });
    c.join(CODE, "Bob");
    await vi.waitFor(() => expect(g.reached).toBe(true));
    c.dispose();
    g.release();
    await g.resumed;
    // teardown 已把 hostOnline 置假，这里主要检查不发送；孤立 replyTimer 由上面的重连用例覆盖。
    await sleep(150);
    expect(sockets[0]!.sendCalls).toBe(0);
    expect(c.getState().phase).toBe("connecting");
  });

  test("解密 sealedGrant 期间离开：不把已删除的 portalKey 写回 sessionStorage", async () => {
    const g = gate();
    const realFinish = Initiator.prototype.finish;
    vi.spyOn(Initiator.prototype, "finish").mockImplementationOnce(function (
      this: Initiator,
      yb: Uint8Array,
    ) {
      return g.wrap(() => realFinish.call(this, yb));
    });
    const c = newClient();
    c.join(CODE, "Bob");
    // 走到 onJoin 里的 cpace.finish：说明 JoinResponse 已到达。
    await vi.waitFor(() => expect(g.reached).toBe(true));
    c.dispose();
    storage.forget(PORTAL_ID);
    g.release();
    await g.resumed;
    await sleep(50);
    expect(storage.load(PORTAL_ID)).toBeNull();
    expect(sockets[0]!.count(EnvelopeKind.HELLO)).toBe(0);
  });

  test("生成 Hello 临时密钥期间重连：新连接上只有它自己的一份 Hello", async () => {
    const g = gate();
    hooks.newEphemeral = g.wrap;
    storeLink(host.portalKey);
    const c = newClient();
    c.enter("Alice");
    await vi.waitFor(() => expect(g.reached).toBe(true));
    c.enter("Alice");
    await until(c, (s) => s.phase === "admitted");
    expect(sockets).toHaveLength(2);
    g.release();
    await g.resumed;
    await sleep(300);
    expect(sockets[0]!.count(EnvelopeKind.HELLO)).toBe(0);
    expect(sockets[1]!.count(EnvelopeKind.HELLO)).toBe(1);
    expect(sockets).toHaveLength(2);
    expect(c.getState()).toMatchObject({
      phase: "admitted",
      rtc: "connecting",
    });
    c.dispose();
  });

  test("ICE 候选加密期间续连：旧会话的密文不发到新连接", async () => {
    const { client, control, peer } = await connectControl();
    const g = gate();
    hooks.seal = g.wrap;
    emitCandidate(peer);
    await vi.waitFor(() => expect(g.reached).toBe(true));
    // control 通道断开 → 续连，1 秒后在第二条连接上重新被接纳。
    control.readyState = "closed";
    control.emit("close");
    await until(client, reconnecting);
    await until(client, readmitted, 3000);
    expect(sockets).toHaveLength(2);
    g.release();
    await g.resumed;
    await sleep(50);
    expect(sockets[0]!.count(EnvelopeKind.SIGNAL)).toBe(0);
    expect(sockets[1]!.count(EnvelopeKind.SIGNAL)).toBe(0);
    client.dispose();
  });

  test("send()：信令连接不是 OPEN 时不调用 ws.send，也不抛错", async () => {
    const { client, peer } = await connectControl();
    const ws = sockets[0]!;
    const before = ws.sendCalls;
    ws.readyState = 0; // CONNECTING：浏览器的 send 会抛 InvalidStateError
    emitCandidate(peer);
    await sleep(50);
    expect(ws.sendCalls).toBe(before);
    // 恢复 OPEN 后照常发送：说明前面确实走到了 send，而不是更早就返回了。
    ws.readyState = 1;
    emitCandidate(peer);
    await vi.waitFor(() => expect(ws.count(EnvelopeKind.SIGNAL)).toBe(1));
    client.dispose();
  });
});

describe("C-4 续连期间的 IceServers", () => {
  // lost() 只关 PeerConnection，旧信令连接上 admitted 仍为 true：onIceServers 要另外避开续连等待期。
  test("续连等待期间旧连接上到达 IceServers：不建 PeerConnection", async () => {
    const { client, control } = await connectControl();
    control.readyState = "closed";
    control.emit("close");
    await until(client, reconnecting);
    // 续连定时器要 1 秒后才触发：多出来的 PeerConnection 只能来自下面这条 IceServers。
    expect(peers).toHaveLength(1);
    // 1 秒的续连等待内，旧信令连接仍开着，Beacon 可能推来续期的 TURN 凭证。
    sockets[0]!.deliver({ case: "iceServers", value: { servers: [] } });
    await sleep(50);
    expect(peers).toHaveLength(1);
    client.dispose();
  });

  test("新连接上 IceServers 先于 Admitted：被接纳之后才建 PeerConnection，且只建一个", async () => {
    const { client, control } = await connectControl();
    host.autoAdmit = false;
    beforeWelcome = (ws) =>
      ws.deliver({ case: "iceServers", value: { servers: [] } });
    control.readyState = "closed";
    control.emit("close");
    await until(client, reconnecting);
    await vi.waitFor(() => expect(sockets).toHaveLength(2), { timeout: 3000 });
    const ws = sockets[1]!;
    // Hello 已发出（IceServers 早已处理完），但还没有 Admitted。
    await vi.waitFor(() => expect(ws.count(EnvelopeKind.HELLO)).toBe(1));
    await sleep(50);
    expect(peers).toHaveLength(1);
    expect(client.getState()).toMatchObject({ rtc: "reconnecting" });
    await admit(ws);
    await until(client, readmitted);
    await vi.waitFor(() => expect(peers).toHaveLength(2));
    await sleep(50);
    expect(peers).toHaveLength(2);
    client.dispose();
  });
});

describe("C-10 续连的 Hello 超时与手动重试", () => {
  test("续连时 Hello 没有回复：按断线继续续连，不判定 linkInvalid", async () => {
    storeLink(host.portalKey);
    const c = newClient();
    c.enter("Alice");
    await until(c, (s) => s.phase === "admitted");
    host.hello = "silent";
    sockets[0]!.close();
    await until(c, reconnecting);
    // 第二条连接的 Hello 在 200 ms 后超时 → 再过 1 秒开第三条连接。
    await vi.waitFor(() => expect(sockets).toHaveLength(3), { timeout: 5000 });
    expect(sockets[1]!.count(EnvelopeKind.HELLO)).toBe(1);
    expect(c.getState()).toMatchObject({
      phase: "admitted",
      rtc: "reconnecting",
    });
    c.dispose();
  }, 10_000);

  test("续连窗口到期后 enter() 重试：续连窗口从头计算", async () => {
    const realNow = Date.now.bind(Date);
    let offset = 0;
    vi.spyOn(Date, "now").mockImplementation(() => realNow() + offset);
    storeLink(host.portalKey);
    const c = newClient();
    c.enter("Alice");
    await until(c, (s) => s.phase === "admitted");
    sockets[0]!.deliver({
      case: "turnQuotaExceeded",
      value: { quotaBytes: 1n },
    });
    await until(c, (s) => s.phase === "admitted" && s.turnQuotaExceeded);
    // 第一次断线开启 60 秒窗口；TURN 已吊销，重新接纳不会重置它。
    sockets[0]!.close();
    await until(c, reconnecting);
    await until(c, readmitted, 3000);
    offset = 61_000;
    sockets[1]!.close();
    expect(await until(c, (s) => s.phase === "closed")).toMatchObject({
      reason: "turnQuota",
    });
    // 手动重试：新连接在 Admitted 之前就报告 TURN 超额（onAdmitted 不会重置窗口）。
    beforeWelcome = (ws) =>
      ws.deliver({ case: "turnQuotaExceeded", value: { quotaBytes: 1n } });
    c.enter("Alice");
    await until(c, (s) => s.phase === "admitted" && s.turnQuotaExceeded);
    expect(sockets).toHaveLength(3);
    sockets[2]!.close();
    // 旧的窗口已到期：没有重置就会直接以 turnQuota 结束。
    await until(c, reconnecting);
    c.dispose();
  }, 10_000);

  test.each(["enter", "join"] as const)(
    "%s() 重试时清除 TURN 超额标记",
    async (how) => {
      storeLink(host.portalKey);
      const c = newClient();
      c.enter("Alice");
      await until(c, (s) => s.phase === "admitted");
      sockets[0]!.deliver({
        case: "turnQuotaExceeded",
        value: { quotaBytes: 1n },
      });
      await until(c, (s) => s.phase === "admitted" && s.turnQuotaExceeded);
      sockets[0]!.deliver({
        case: "disconnected",
        value: { reason: DisconnectReason.HOST_LOST },
      });
      await until(c, (s) => s.phase === "closed");
      if (how === "enter") c.enter("Alice");
      else c.join(CODE, "Alice");
      expect(await until(c, (s) => s.phase === "admitted")).toMatchObject({
        turnQuotaExceeded: false,
      });
      expect(sockets).toHaveLength(2);
      c.dispose();
    },
  );

  test("dispose 之后 enter() 不再连接", () => {
    storeLink(host.portalKey);
    const c = newClient();
    c.dispose();
    c.enter("Alice");
    expect(sockets).toHaveLength(0);
  });
});

describe("C-11 control 通道与路由更新的竞态", () => {
  test("control 通道被替换后，旧通道的消息被忽略", async () => {
    const { client, control: old, peer } = await connectControl();
    const seen: string[] = [];
    client.onControl((m) => seen.push(m.message.case ?? ""));
    const fresh = new FakeChannel("control");
    peer.ondatachannel!({ channel: fresh });
    old.host({
      case: "event",
      value: {
        event: {
          case: "accessLevelChanged",
          value: { accessLevel: AccessLevel.VIEW },
        },
      },
    });
    expect(seen).toEqual([]);
    expect(client.getState()).toMatchObject({ access: AccessLevel.FULL });
    fresh.host({
      case: "event",
      value: {
        event: {
          case: "accessLevelChanged",
          value: { accessLevel: AccessLevel.VIEW },
        },
      },
    });
    expect(seen).toEqual(["event"]);
    expect(client.getState()).toMatchObject({ access: AccessLevel.VIEW });
    client.dispose();
  });

  test("PeerConnection 暂时断开：标为 stalled 但不重建，恢复后清掉；判定断线后转为续连", async () => {
    const { client, control, peer } = await connectControl();
    const change = (s: string) => {
      peer.connectionState = s;
      peer.onconnectionstatechange!();
    };
    change("disconnected");
    expect(client.getState()).toMatchObject({
      rtc: "connected",
      stalled: true,
    });
    change("connected");
    expect(client.getState()).toMatchObject({
      rtc: "connected",
      stalled: false,
    });
    expect(peers.length).toBe(1);

    change("disconnected");
    control.readyState = "closed";
    control.emit("close");
    expect(await until(client, reconnecting)).toMatchObject({ stalled: false });
    client.dispose();
  });

  test("getStats 期间换了 PeerConnection：不把旧连接的路由写回", async () => {
    const { client, control, peer } = await connectControl();
    // 对照：同样的统计在连接没变时判定为中继。
    peer.getStats = async () => relayStats();
    peer.connectionState = "connected";
    peer.onconnectionstatechange!();
    await until(client, (s) => s.phase === "admitted" && s.route === "relay");

    const g = gate();
    peer.getStats = () => g.wrap(async () => relayStats());
    peer.iceConnectionState = "connected";
    peer.oniceconnectionstatechange!();
    expect(g.reached).toBe(true);
    control.readyState = "closed";
    control.emit("close");
    expect(await until(client, reconnecting)).toMatchObject({ route: null });
    g.release();
    await g.resumed;
    await sleep(20);
    expect(client.getState()).toMatchObject({
      phase: "admitted",
      rtc: "reconnecting",
      route: null,
    });
    client.dispose();
  });
});
