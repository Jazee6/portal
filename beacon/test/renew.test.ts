import { afterAll, beforeAll, describe, expect, it } from "vitest";
import {
  connectController,
  connectHost,
  createPortal,
  startBeacon,
} from "./beacon";

// TTL 4 秒：剩余 2 秒时续期，巡检间隔 1 秒。
const b = startBeacon({ turn: true, ttlSeconds: 4 });
const stun = startBeacon({ ttlSeconds: 4 });
beforeAll(() => Promise.all([b.mf.ready, stun.mf.ready]));
afterAll(() => Promise.all([b.mf.dispose(), stun.mf.dispose()]));

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

async function join(mf: typeof b.mf, portalId: string) {
  const c = await connectController(mf, portalId);
  const { controllerId } = await c.next("welcome");
  return { c, controllerId };
}

const users = (ice: { servers: { username: string }[] }) =>
  ice.servers.map((s) => s.username).filter(Boolean);

describe("TURN 凭证续期", () => {
  it("临近过期时给 Host 和所有已接纳的 Controller 一起换新凭证", async () => {
    const portal = await createPortal(b.mf);
    const host = await connectHost(b.mf, portal);
    const a = await join(b.mf, portal.portalId);
    host.send({ case: "admit", value: { controllerId: a.controllerId } });
    const aIce = await a.c.next("iceServers");
    const hostIce = await host.next("iceServers");
    expect(aIce.expiresAtUnixMs).toBeGreaterThan(0n);

    // 稍后接纳的 Controller 复用 Host 的凭证，自己的凭证更晚过期。
    await sleep(800);
    const c2 = await join(b.mf, portal.portalId);
    host.send({ case: "admit", value: { controllerId: c2.controllerId } });
    const bIce = await c2.c.next("iceServers");
    const hostIce2 = await host.next("iceServers");
    expect(hostIce2.expiresAtUnixMs).toBe(hostIce.expiresAtUnixMs);
    expect(bIce.expiresAtUnixMs).toBeGreaterThan(aIce.expiresAtUnixMs);

    // 续期：三方都换了新凭证。
    const [aNew, bNew, hostNew] = await Promise.all([
      a.c.next("iceServers", 5000),
      c2.c.next("iceServers", 5000),
      host.next("iceServers", 5000),
    ]);
    expect(aNew.expiresAtUnixMs).toBeGreaterThan(aIce.expiresAtUnixMs);
    expect(bNew.expiresAtUnixMs).toBeGreaterThan(bIce.expiresAtUnixMs);
    expect(hostNew.expiresAtUnixMs).toBeGreaterThan(hostIce.expiresAtUnixMs);
    expect(users(aNew)).not.toEqual(users(aIce));
    expect(users(hostNew)).not.toEqual(users(hostIce));
    // 一起续期之后，下一轮之前不会再收到。
    expect(host.pending()).not.toContain("iceServers");
  });

  it("续期与接纳同时发生时只签发一轮", async () => {
    const portal = await createPortal(b.mf);
    const host = await connectHost(b.mf, portal);
    const a = await join(b.mf, portal.portalId);
    host.send({ case: "admit", value: { controllerId: a.controllerId } });
    await a.c.next("iceServers");
    const first = (await host.next("iceServers")).expiresAtUnixMs;

    // 剩余 2 秒时到期续期，这时接纳第二个人。
    await sleep(2100);
    const c2 = await join(b.mf, portal.portalId);
    host.send({ case: "admit", value: { controllerId: c2.controllerId } });
    await c2.c.next("iceServers", 5000);
    const seen = new Set<bigint>();
    const until = Date.now() + 1500;
    for (;;) {
      const left = until - Date.now();
      if (left <= 0) break;
      try {
        seen.add((await host.next("iceServers", left)).expiresAtUnixMs);
      } catch {
        break;
      }
    }
    seen.delete(first);
    expect(seen.size).toBe(1);
  });

  it("没有已接纳的 Controller 时不续期", async () => {
    const portal = await createPortal(b.mf);
    const host = await connectHost(b.mf, portal);
    await join(b.mf, portal.portalId);
    await sleep(3000);
    expect(host.pending()).not.toContain("iceServers");
    const mine = b.turnCalls.filter(
      (c) =>
        (c.body as { customIdentifier?: string }).customIdentifier ===
        portal.portalId,
    );
    expect(mine).toHaveLength(0);
  });

  it("未配置 TURN 时不续期", async () => {
    const portal = await createPortal(stun.mf);
    const host = await connectHost(stun.mf, portal);
    const a = await join(stun.mf, portal.portalId);
    host.send({ case: "admit", value: { controllerId: a.controllerId } });
    expect((await a.c.next("iceServers")).expiresAtUnixMs).toBe(0n);
    await host.next("iceServers");
    await sleep(3000);
    expect(a.c.pending()).not.toContain("iceServers");
    expect(host.pending()).not.toContain("iceServers");
  });
});
