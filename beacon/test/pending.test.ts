import { DisconnectReason } from "@portal/proto/beacon";
import { afterAll, beforeAll, expect, it } from "vitest";
import {
  ORIGIN,
  connectController,
  connectHost,
  createPortal,
  startBeacon,
} from "./beacon";

const { mf } = startBeacon({ graceSeconds: 5, pendingTtlSeconds: 2 });
beforeAll(() => mf.ready);
afterAll(() => mf.dispose());

const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms));

it("一直不被接纳的 Controller 到时断开，已接纳的不受影响", async () => {
  const portal = await createPortal(mf);
  const host = await connectHost(mf, portal);
  const admitted = await connectController(mf, portal.portalId);
  const { controllerId } = await admitted.next("welcome");
  host.send({ case: "admit", value: { controllerId } });
  await admitted.next("iceServers");

  const idle = await connectController(mf, portal.portalId);
  const idleId = (await idle.next("welcome")).controllerId;
  expect((await idle.next("disconnected", 8000)).reason).toBe(
    DisconnectReason.PORTAL_BUSY,
  );
  expect((await host.next("controllerLeft")).controllerId).toBe(idleId);
  await sleep(1500);
  expect(admitted.closed).toBe(false);
});

it("Host 离线期间加入的，Host 重连后同样会到时断开；宽限期照常", async () => {
  const portal = await createPortal(mf);
  const host = await connectHost(mf, portal);
  host.close();
  await sleep(300);
  const idle = await connectController(mf, portal.portalId);
  expect((await idle.next("welcome")).hostConnected).toBe(false);
  const back = await connectHost(mf, portal);
  await idle.next("disconnected", 8000);
  // 重连后超过原来的宽限期，Portal 仍在。
  await sleep(4000);
  expect(back.closed).toBe(false);
  await (await connectController(mf, portal.portalId)).next("welcome");
});

it("同一 /64 内换 IPv6 地址不能绕过编号解析的限流", async () => {
  const status: number[] = [];
  for (let i = 1; i <= 12; i++) {
    const res = await mf.dispatchFetch(`${ORIGIN}/api/join/9${100 + i}`, {
      method: "POST",
      headers: { "CF-Connecting-IP": `2001:db8:1:2::${i}` },
    });
    status.push(res.status);
  }
  expect(status.filter((s) => s === 429)).toHaveLength(2);
});
