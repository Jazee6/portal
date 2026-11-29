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
  HelloReplySchema,
  HelloSchema,
  JoinGrantSchema,
  JoinMessageSchema,
  SignalMessageSchema,
} from "@portal/proto/signal";
import { beforeEach, describe, expect, test, vi } from "vitest";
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
import { type Options, PortalClient, type State } from "./client";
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
  private messageListener: ((e: { data: ArrayBuffer }) => void) | null = null;
  private closeListener: (() => void) | null = null;
  closed = false;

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
  session = await deriveSession(host.portalKey, own, hello.publicKey, true);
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

function newClient(options: Options = {}) {
  return new PortalClient(PORTAL_ID, {
    base: "https://beacon.test",
    replyTimeoutMs: 200,
    env: { WebSocket: FakeSocket as unknown as typeof WebSocket },
    ...options,
  });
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

  test("没有 portalKey", async () => {
    const c = newClient();
    c.enter("Alice");
    expect(c.getState()).toMatchObject({
      phase: "closed",
      reason: "linkInvalid",
    });
  });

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

  test("Join Code 已暂停", async () => {
    const c = newClient();
    const send = FakeSocket.prototype.send;
    FakeSocket.prototype.send = function () {
      this.envelope(
        EnvelopeKind.JOIN,
        toBinary(
          JoinMessageSchema,
          create(JoinMessageSchema, {
            message: {
              case: "failed",
              value: { code: ErrorCode.JOIN_CODE_PAUSED },
            },
          }),
        ),
      );
    };
    try {
      c.join({ nameplate: "42", password: "718305" }, "Bob");
      expect(await until(c, (st) => st.phase === "closed")).toMatchObject({
        reason: "joinPaused",
      });
    } finally {
      FakeSocket.prototype.send = send;
    }
  });
});
