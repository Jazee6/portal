import { afterAll, beforeAll, describe, expect, it } from "vitest";
import {
  connectController,
  connectHost,
  createPortal,
  startBeacon,
} from "./beacon";

const QUOTA = 2 * 1024 ** 3;
const on = startBeacon({ turn: true, quotaBytes: QUOTA });
const off = startBeacon({ turn: true });
beforeAll(() => Promise.all([on.mf.ready, off.mf.ready]));
afterAll(() => Promise.all([on.mf.dispose(), off.mf.dispose()]));

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

/** 建一个 Portal，Host 在线并接纳一个 Controller。 */
async function admitted(b: typeof on, opts: { admit?: boolean } = {}) {
  const portal = await createPortal(b.mf);
  const host = await connectHost(b.mf, portal);
  const c = await connectController(b.mf, portal.portalId);
  const { controllerId } = await c.next("welcome");
  if (opts.admit === false) return { portal, host, c, controllerId };
  host.send({ case: "admit", value: { controllerId } });
  const ice = await c.next("iceServers");
  const hostIce = await host.next("iceServers");
  const users = [ice, hostIce].flatMap((i) =>
    i.servers.map((s) => s.username).filter(Boolean),
  );
  return { portal, host, c, controllerId, users };
}

const queriesFor = (b: typeof on, portalId: string) =>
  b.quota.queries.filter((q) => q.includes(`"${portalId}"`));

describe("TURN 软配额", () => {
  it("未配置时不查询用量", async () => {
    const { portal } = await admitted(off);
    await sleep(2500);
    expect(queriesFor(off, portal.portalId)).toHaveLength(0);
  });

  it("没有签发过 TURN 凭证时不查询", async () => {
    const { portal } = await admitted(on, { admit: false });
    await sleep(2500);
    expect(queriesFor(on, portal.portalId)).toHaveLength(0);
  });

  it("未超额时按 customIdentifier 查询，不吊销", async () => {
    on.quota.egressBytes = QUOTA - 1;
    const { portal, users, c, host } = await admitted(on);
    await sleep(2500);
    const queries = queriesFor(on, portal.portalId);
    expect(queries.length).toBeGreaterThan(0);
    expect(queries[0]).toContain('accountTag: "account-id"');
    expect(queries[0]).toContain(`customIdentifier: "${portal.portalId}"`);
    expect(queries[0]).toContain("egressBytes");
    expect(on.quota.revoked.filter((u) => users!.includes(u))).toHaveLength(0);
    expect(c.pending()).not.toContain("turnQuotaExceeded");
    expect(host.pending()).not.toContain("turnQuotaExceeded");
  });

  it("超额后吊销全部凭证、通知两端，之后只下发 STUN", async () => {
    on.quota.egressBytes = 0;
    const { portal, users, c, host } = await admitted(on);
    expect(users!.length).toBe(2);
    on.quota.egressBytes = QUOTA;

    const [hostFrame, cFrame] = await Promise.all([
      host.next("turnQuotaExceeded", 5000),
      c.next("turnQuotaExceeded", 5000),
    ]);
    expect(hostFrame.quotaBytes).toBe(BigInt(QUOTA));
    expect(cFrame.quotaBytes).toBe(BigInt(QUOTA));
    await sleep(200);
    expect(on.quota.revoked).toEqual(expect.arrayContaining(users!));

    // 之后被接纳的 Controller：只有 STUN，并收到提示。
    const before = on.turnCalls.length;
    const d = await connectController(on.mf, portal.portalId);
    const { controllerId } = await d.next("welcome");
    host.send({ case: "admit", value: { controllerId } });
    const ice = await d.next("iceServers");
    expect(ice.expiresAtUnixMs).toBe(0n);
    expect(ice.servers.every((s) => !s.username)).toBe(true);
    await d.next("turnQuotaExceeded");
    const hostIce = await host.next("iceServers");
    expect(hostIce.expiresAtUnixMs).toBe(0n);
    expect(on.turnCalls.length).toBe(before);

    // 超额后不再查询。
    const n = queriesFor(on, portal.portalId).length;
    await sleep(2500);
    expect(queriesFor(on, portal.portalId).length).toBe(n);

    // Host 重连后再收到一次提示。
    const host2 = await connectHost(on.mf, portal);
    await host2.next("turnQuotaExceeded");
    on.quota.egressBytes = 0;
  });
});
