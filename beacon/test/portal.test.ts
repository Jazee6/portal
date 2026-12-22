import { DisconnectReason } from "@portal/proto/beacon";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import {
  CF,
  ORIGIN,
  connectController,
  connectHost,
  createPortal,
  freshIp,
  hostUpgradeStatus,
  startBeacon,
} from "./beacon";

const { mf, turnCalls } = startBeacon({ turn: true, graceSeconds: 1 });
beforeAll(() => mf.ready);
afterAll(() => mf.dispose());

const bytes = (...b: number[]) => new Uint8Array(b);
const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

describe("HTTP API", () => {
  it("GET /version.json 返回协议范围", async () => {
    const res = await mf.dispatchFetch(`${ORIGIN}/version.json`);
    expect(await res.json()).toMatchObject({
      webVersion: "test",
      protocolMin: { major: 1 },
      protocolMax: { major: 1 },
    });
  });

  it("POST /api/portals 返回 portalId 与 hostToken", async () => {
    const portal = await createPortal(mf);
    expect(portal.portalId).toMatch(/^[0-9a-hjkmnp-tv-z]{10}$/);
    expect(portal.hostToken.length).toBeGreaterThanOrEqual(43);
  });

  it("按 IP 限制 Portal 创建", async () => {
    const ip = freshIp();
    for (let i = 0; i < 10; i++) await createPortal(mf, ip);
    const res = await mf.dispatchFetch(`${ORIGIN}/api/portals`, {
      method: "POST",
      headers: { "CF-Connecting-IP": ip },
    });
    expect(res.status).toBe(429);
    expect(await res.json()).toMatchObject({ code: "ERROR_CODE_RATE_LIMITED" });
  });
});

describe("Host 连接", () => {
  it("错误的 hostToken 被拒绝，不存在的 Portal 返回 404", async () => {
    const portal = await createPortal(mf);
    expect(await hostUpgradeStatus(mf, portal.portalId, "wrong")).toBe(401);
    expect(await hostUpgradeStatus(mf, "0000000000", portal.hostToken)).toBe(
      404,
    );
    expect(await hostUpgradeStatus(mf, "not-an-id", portal.hostToken)).toBe(
      404,
    );
  });

  it("连上后第一帧是 Controller 名单", async () => {
    const portal = await createPortal(mf);
    const host = await connectHost(mf, portal);
    expect((await host.next("controllerRoster")).controllers).toEqual([]);
  });
});

describe("信令转发", () => {
  it("Controller 加入：Welcome、地区推送给 Host，Envelope 双向转发且 from 被覆盖", async () => {
    const portal = await createPortal(mf);
    const host = await connectHost(mf, portal);
    await host.next("controllerRoster");
    const c = await connectController(mf, portal.portalId);

    const welcome = await c.next("welcome");
    expect(welcome.hostConnected).toBe(true);
    const joined = await host.next("controllerJoined");
    expect(joined).toMatchObject({ controllerId: welcome.controllerId, ...CF });

    c.envelope("host", bytes(1, 2, 3));
    const up = await host.next("envelope");
    expect(up.from).toBe(welcome.controllerId);
    expect(up.to).toBe("host");
    expect([...up.payload]).toEqual([1, 2, 3]);

    host.envelope(welcome.controllerId, bytes(4, 5), "spoofed");
    const down = await c.next("envelope");
    expect(down.from).toBe("host");
    expect([...down.payload]).toEqual([4, 5]);
  });

  it("Controller 只能发给 Host", async () => {
    const portal = await createPortal(mf);
    const host = await connectHost(mf, portal);
    const a = await connectController(mf, portal.portalId);
    const b = await connectController(mf, portal.portalId);
    const bId = (await b.next("welcome")).controllerId;
    await a.next("welcome");

    a.envelope(bId, bytes(9));
    a.envelope("host", bytes(1));
    expect([...(await host.next("envelope")).payload]).toEqual([1]);
    expect(b.pending()).not.toContain("envelope");
  });

  it("Host 不在线时 Controller 收到 hostConnected = false", async () => {
    const portal = await createPortal(mf);
    const c = await connectController(mf, portal.portalId);
    expect((await c.next("welcome")).hostConnected).toBe(false);
  });

  it("不存在或格式错误的 Portal：Controller 收到 PORTAL_NOT_FOUND", async () => {
    for (const id of ["0000000000", "bad"]) {
      const c = await connectController(mf, id);
      expect((await c.next("disconnected")).reason).toBe(
        DisconnectReason.PORTAL_NOT_FOUND,
      );
      await c.waitClosed();
    }
  });
});

describe("接纳与踢出", () => {
  it("admit 后双方收到 TURN 凭证（customIdentifier = portalId，过滤 53 端口）", async () => {
    const portal = await createPortal(mf);
    const host = await connectHost(mf, portal);
    const c = await connectController(mf, portal.portalId);
    const { controllerId } = await c.next("welcome");
    const before = turnCalls.length;

    host.send({ case: "admit", value: { controllerId } });
    const ice = await c.next("iceServers");
    const hostIce = await host.next("iceServers");

    expect(ice.expiresAtUnixMs).toBeGreaterThan(BigInt(Date.now()));
    const urls = ice.servers.flatMap((s) => s.urls);
    expect(urls).toContain("turn:turn.cloudflare.com:3478?transport=udp");
    expect(urls.some((u) => u.includes(":53"))).toBe(false);
    expect(hostIce.servers.some((s) => s.credential === "secret")).toBe(true);

    const calls = turnCalls.slice(before);
    expect(calls).toHaveLength(2);
    for (const call of calls) {
      expect(call.url).toBe(
        "https://rtc.live.cloudflare.com/v1/turn/keys/key-id/credentials/generate-ice-servers",
      );
      expect(call.body).toMatchObject({
        customIdentifier: portal.portalId,
        ttl: 86400,
      });
    }
  });

  it("未接纳的 Controller 拿不到 TURN 凭证；Host 的凭证复用", async () => {
    const portal = await createPortal(mf);
    const host = await connectHost(mf, portal);
    const a = await connectController(mf, portal.portalId);
    const b = await connectController(mf, portal.portalId);
    const aId = (await a.next("welcome")).controllerId;
    await b.next("welcome");
    const before = turnCalls.length;

    host.send({ case: "admit", value: { controllerId: aId } });
    await a.next("iceServers");
    await host.next("iceServers");
    expect(b.pending()).not.toContain("iceServers");

    const c = await connectController(mf, portal.portalId);
    const cId = (await c.next("welcome")).controllerId;
    host.send({ case: "admit", value: { controllerId: cId } });
    await c.next("iceServers");
    await host.next("iceServers");
    // 两个 Controller 各一份，Host 一份。
    expect(turnCalls.length - before).toBe(3);
  });

  it("kick：Controller 收到 KICKED，Host 收到 ControllerLeft", async () => {
    const portal = await createPortal(mf);
    const host = await connectHost(mf, portal);
    const c = await connectController(mf, portal.portalId);
    const { controllerId } = await c.next("welcome");

    host.send({ case: "kick", value: { controllerId } });
    expect((await c.next("disconnected")).reason).toBe(DisconnectReason.KICKED);
    expect((await host.next("controllerLeft")).controllerId).toBe(controllerId);
  });

  it("同一来源限制加入频率，不影响其他来源", async () => {
    const portal = await createPortal(mf);
    const host = await connectHost(mf, portal);
    const ip = freshIp();
    for (let i = 0; i < 30; i++) {
      const c = await connectController(mf, portal.portalId, ip);
      const { controllerId } = await c.next("welcome");
      // 踢出以免触发未接纳数量上限。
      host.send({ case: "kick", value: { controllerId } });
      await c.next("disconnected");
    }
    const limited = await connectController(mf, portal.portalId, ip);
    expect((await limited.next("disconnected")).reason).toBe(
      DisconnectReason.RATE_LIMITED,
    );
    await (await connectController(mf, portal.portalId)).next("welcome");
  });

  it("同一来源占不满名额：IPv6 按 /64 算，其他人照常加入", async () => {
    const portal = await createPortal(mf);
    await connectHost(mf, portal);
    for (let i = 1; i <= 5; i++) {
      const c = await connectController(mf, portal.portalId, `2001:db8::${i}`);
      await c.next("welcome");
    }
    const busy = await connectController(mf, portal.portalId, "2001:db8::6");
    expect((await busy.next("disconnected")).reason).toBe(
      DisconnectReason.PORTAL_BUSY,
    );
    await (await connectController(mf, portal.portalId)).next("welcome");
  });

  it("未接纳的 Controller 过多时拒绝新的加入", async () => {
    const portal = await createPortal(mf);
    const host = await connectHost(mf, portal);
    const pending = [];
    for (let i = 0; i < 30; i++) {
      const c = await connectController(mf, portal.portalId);
      pending.push((await c.next("welcome")).controllerId);
    }
    const busy = await connectController(mf, portal.portalId);
    expect((await busy.next("disconnected")).reason).toBe(
      DisconnectReason.PORTAL_BUSY,
    );

    // 接纳一个后腾出名额。
    host.send({ case: "admit", value: { controllerId: pending[0] } });
    await host.next("iceServers");
    const ok = await connectController(mf, portal.portalId);
    await ok.next("welcome");
  });
});

describe("Host 断线与关闭", () => {
  it("同一 hostToken 重连：旧连接收到 REPLACED，新连接收到当前名单", async () => {
    const portal = await createPortal(mf);
    const old = await connectHost(mf, portal);
    await old.next("controllerRoster");
    const c = await connectController(mf, portal.portalId);
    const { controllerId } = await c.next("welcome");

    const fresh = await connectHost(mf, portal);
    expect((await old.next("disconnected")).reason).toBe(
      DisconnectReason.REPLACED,
    );
    const roster = await fresh.next("controllerRoster");
    expect(roster.controllers.map((x) => x.controllerId)).toEqual([
      controllerId,
    ]);

    // 旧连接关闭不算 Host 断线。
    await sleep(300);
    c.envelope("host", bytes(7));
    expect([...(await fresh.next("envelope")).payload]).toEqual([7]);
    expect(c.pending()).not.toContain("hostStatus");
  });

  it("宽限期内重连：名单不含断线期间离开的 Controller", async () => {
    const portal = await createPortal(mf);
    const host = await connectHost(mf, portal);
    const stay = await connectController(mf, portal.portalId);
    const leave = await connectController(mf, portal.portalId);
    const stayId = (await stay.next("welcome")).controllerId;
    await leave.next("welcome");

    host.close();
    expect((await stay.next("hostStatus")).connected).toBe(false);
    leave.close();

    // 轮询：DO 处理完 leave 的关闭后，重连得到的名单只剩 stay。
    let ids: string[] = [];
    for (let i = 0; i < 30; i++) {
      const back = await connectHost(mf, portal);
      ids = (await back.next("controllerRoster")).controllers.map(
        (x) => x.controllerId,
      );
      if (ids.length === 1) break;
      await sleep(100);
    }
    expect(ids).toEqual([stayId]);
    expect((await stay.next("hostStatus")).connected).toBe(true);
  });

  it("宽限期过后关闭 Portal：Controller 收到 HOST_LOST，链接失效", async () => {
    const portal = await createPortal(mf);
    const host = await connectHost(mf, portal);
    const c = await connectController(mf, portal.portalId);
    await c.next("welcome");

    host.close();
    expect((await c.next("disconnected", 8000)).reason).toBe(
      DisconnectReason.HOST_LOST,
    );
    expect(await hostUpgradeStatus(mf, portal.portalId, portal.hostToken)).toBe(
      404,
    );
  });

  it("创建后 Host 一直没连上，宽限期后清理", async () => {
    const portal = await createPortal(mf);
    await sleep(2500);
    expect(await hostUpgradeStatus(mf, portal.portalId, portal.hostToken)).toBe(
      404,
    );
  });

  it("Host 主动关闭：Controller 收到 PORTAL_CLOSED", async () => {
    const portal = await createPortal(mf);
    const host = await connectHost(mf, portal);
    const c = await connectController(mf, portal.portalId);
    await c.next("welcome");

    host.send({ case: "close", value: {} });
    expect((await c.next("disconnected")).reason).toBe(
      DisconnectReason.PORTAL_CLOSED,
    );
    await host.waitClosed();
    expect(await hostUpgradeStatus(mf, portal.portalId, portal.hostToken)).toBe(
      404,
    );
  });
});

describe("按 IP 限制连接", () => {
  it("猜测 portalId 的连接超过次数后被拒绝", async () => {
    const ip = freshIp();
    const last = async () => {
      const c = await connectController(mf, "0000000000", ip);
      return (await c.next("disconnected")).reason;
    };
    for (let i = 0; i < 60; i++)
      expect(await last()).toBe(DisconnectReason.PORTAL_NOT_FOUND);
    expect(await last()).toBe(DisconnectReason.RATE_LIMITED);
  });
});
