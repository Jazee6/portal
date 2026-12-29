import { AccessLevel } from "@portal/proto/common";
import { expect, test } from "vitest";
import type { PortalClient } from "./client";
import { ShellSessions } from "./shell";

test("首次拉取失败：标记 failed，重试成功后清除", async () => {
  let fail = true;
  const client = {
    onControl: () => () => {},
    subscribe: () => () => {},
    getState: () => ({
      phase: "admitted",
      rtc: "connected",
      stalled: false,
      access: AccessLevel.FULL,
    }),
    request: async () => {
      if (fail) throw new Error("timeout");
      return { result: { case: "shellSessions", value: { sessions: [] } } };
    },
  } as unknown as PortalClient;
  const s = new ShellSessions(client);
  await new Promise((r) => setTimeout(r, 0));
  expect(s.getSnapshot()).toMatchObject({ loaded: false, failed: true });
  fail = false;
  await s.refresh();
  expect(s.getSnapshot()).toMatchObject({ loaded: true, failed: false });
});
