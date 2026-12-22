import { afterAll, beforeAll, describe, expect, it } from "vitest";
import {
  ORIGIN,
  connectController,
  connectHost,
  createPortal,
  freshIp,
  startBeacon,
} from "./beacon";

const { mf } = startBeacon();
beforeAll(() => mf.ready);
afterAll(() => mf.dispose());

function join(nameplate: string, ip = freshIp()) {
  return mf.dispatchFetch(`${ORIGIN}/api/join/${nameplate}`, {
    method: "POST",
    headers: { "CF-Connecting-IP": ip },
  });
}

describe("Join Code 编号", () => {
  it("分配、一次性解析并通知 Host", async () => {
    const portal = await createPortal(mf);
    const host = await connectHost(mf, portal);
    host.send({ case: "allocateNameplate", value: {} });
    const { nameplate } = await host.next("nameplateAllocated");
    expect(nameplate).toMatch(/^[1-9][0-9]{0,3}$/);

    const res = await join(nameplate);
    expect(res.status).toBe(200);
    expect(await res.json()).toEqual({ portalId: portal.portalId });
    expect((await host.next("nameplateResolved")).nameplate).toBe(nameplate);

    const again = await join(nameplate);
    expect(again.status).toBe(404);
    expect(await again.json()).toMatchObject({
      code: "ERROR_CODE_JOIN_CODE_INVALID",
    });
  });

  it("重新申请会回收旧编号；release 与关闭 Portal 也会回收", async () => {
    const portal = await createPortal(mf);
    const host = await connectHost(mf, portal);
    host.send({ case: "allocateNameplate", value: {} });
    const first = (await host.next("nameplateAllocated")).nameplate;
    host.send({ case: "allocateNameplate", value: {} });
    const second = (await host.next("nameplateAllocated")).nameplate;
    if (first !== second) expect((await join(first)).status).toBe(404);

    host.send({ case: "releaseNameplate", value: {} });
    host.send({ case: "allocateNameplate", value: {} });
    const third = (await host.next("nameplateAllocated")).nameplate;
    host.send({ case: "close", value: {} });
    await host.waitClosed();
    expect((await join(third)).status).toBe(404);
  });

  it("Host 断线期间编号被解析：重连后补发 NameplateResolved", async () => {
    const portal = await createPortal(mf);
    const host = await connectHost(mf, portal);
    host.send({ case: "allocateNameplate", value: {} });
    const { nameplate } = await host.next("nameplateAllocated");
    const c = await connectController(mf, portal.portalId);
    await c.next("welcome");
    host.close();
    // Controller 收到 hostStatus = false 说明 DO 已处理 Host 断线。
    expect((await c.next("hostStatus")).connected).toBe(false);
    expect((await join(nameplate)).status).toBe(200);

    const back = await connectHost(mf, portal);
    await back.next("controllerRoster");
    expect((await back.next("nameplateResolved")).nameplate).toBe(nameplate);
  });

  it("Host 重连时名单带上当前编号；半开连接上丢了通知也能核对出来", async () => {
    const portal = await createPortal(mf);
    const host = await connectHost(mf, portal);
    expect((await host.next("controllerRoster")).nameplate).toBe("");
    host.send({ case: "allocateNameplate", value: {} });
    const { nameplate } = await host.next("nameplateAllocated");

    const second = await connectHost(mf, portal);
    expect((await second.next("controllerRoster")).nameplate).toBe(nameplate);
    // 通知发给了 second，但它没有处理就断了。
    expect((await join(nameplate)).status).toBe(200);
    const third = await connectHost(mf, portal);
    expect((await third.next("controllerRoster")).nameplate).toBe("");
  });

  it("多个 Portal 的编号互不相同，位数随占用增长", async () => {
    const seen = new Set<string>();
    for (let i = 0; i < 8; i++) {
      const host = await connectHost(mf, await createPortal(mf));
      host.send({ case: "allocateNameplate", value: {} });
      seen.add((await host.next("nameplateAllocated")).nameplate);
    }
    expect(seen.size).toBe(8);
    expect([...seen].some((n) => n.length >= 2)).toBe(true);
  });

  it("格式错误的编号返回 400；按 IP 限流", async () => {
    expect((await join("0123")).status).toBe(400);
    expect((await join("12345")).status).toBe(400);
    const ip = freshIp();
    for (let i = 0; i < 10; i++) await join("9999", ip);
    expect((await join("9999", ip)).status).toBe(429);
  });
});
