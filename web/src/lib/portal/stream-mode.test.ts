import { Capability } from "@portal/proto/common";
import {
  type ControlHostMessage,
  type ControlRequest,
  EncodeBuffer,
  FrameRateCap,
} from "@portal/proto/control";
import { describe, expect, it } from "vitest";
import type { PortalClient } from "./client";
import { Desktop } from "./desktop";
import { pickLowJitterParts } from "./stream-mode";
import {
  displayMode,
  encodeMode,
  normalizeEncode,
  presetEncode,
} from "./stream-mode";

const balanced = presetEncode("balanced");
const lowLatency = presetEncode("lowLatency");

describe("模式反推", () => {
  it("未指定按均衡处理", () => {
    expect(normalizeEncode(undefined)).toEqual(balanced);
    expect(encodeMode(normalizeEncode(undefined))).toBe("balanced");
  });
  it("编码侧与接收侧都对上预设才显示这个模式，否则为自定义", () => {
    expect(displayMode(lowLatency, { lowLatencyJitter: true })).toBe(
      "lowLatency",
    );
    expect(displayMode(lowLatency, { lowLatencyJitter: false })).toBe("custom");
    expect(
      displayMode(
        {
          frameRateCap: FrameRateCap.HIGH,
          encodeBuffer: EncodeBuffer.DEFAULT,
        },
        { lowLatencyJitter: false },
      ),
    ).toBe("custom");
  });
});

function fakeClient() {
  const control: ((m: ControlHostMessage) => void)[] = [];
  const requests: ControlRequest["request"][] = [];
  const jitter: (number | null)[] = [];
  const client = {
    onControl: (f: (m: ControlHostMessage) => void) => control.push(f),
    subscribe: () => () => {},
    getState: () => ({
      phase: "admitted",
      rtc: "connected",
      capabilities: [Capability.DESKTOP],
    }),
    request: async (r: { request: ControlRequest["request"] }) => {
      requests.push(r.request);
      if (r.request.case === "listDisplays")
        return { result: { case: "displays", value: { displays: [] } } };
      return { result: { case: "ack", value: {} } };
    },
    setJitterBufferTarget: (ms: number | null) => jitter.push(ms),
    videoCodec: async () => null,
  } as unknown as PortalClient;
  const push = (settings: typeof balanced) => {
    for (const f of control)
      f({
        message: {
          case: "event",
          value: {
            event: { case: "streamSettingsChanged", value: { settings } },
          },
        },
      } as unknown as ControlHostMessage);
  };
  const receiveSent = () =>
    requests
      .filter((r) => r.case === "setReceiveOptions")
      .map((r) => r.value.lowLatencyJitterBuffer);
  return { client, push, requests, jitter, receiveSent };
}

describe("Desktop 模式", () => {
  it("Host 推送之前不显示模式；接收侧没有自定义时跟着预设走", () => {
    const { client, push, jitter, receiveSent } = fakeClient();
    const d = new Desktop(client);
    expect(d.getSnapshot().stream).toBeNull();
    push(balanced);
    expect(d.getSnapshot().stream).toEqual(balanced);
    expect(jitter).toEqual([]);
    push(lowLatency);
    expect(d.getSnapshot().receive.lowLatencyJitter).toBe(true);
    expect(jitter).toEqual([0]);
    expect(receiveSent()).toEqual([true]);
    push(balanced);
    expect(d.getSnapshot().receive.lowLatencyJitter).toBe(false);
    expect(jitter).toEqual([0, null]);
  });

  it("自定义过接收侧后，Driver 切换模式时不再跟着改", () => {
    const { client, push, jitter } = fakeClient();
    const d = new Desktop(client);
    push(balanced);
    d.setReceive({ lowLatencyJitter: true });
    expect(d.getSnapshot().receiveCustom).toBe(true);
    push(lowLatency);
    push(balanced);
    expect(d.getSnapshot().receive.lowLatencyJitter).toBe(true);
    expect(jitter).toEqual([0]);
    // 改回和当前预设一致：重新跟随。
    d.setReceive({ lowLatencyJitter: false });
    expect(d.getSnapshot().receiveCustom).toBe(false);
    push(lowLatency);
    expect(d.getSnapshot().receive.lowLatencyJitter).toBe(true);
  });

  it("Driver 选模式：自己的接收侧一起改，编码侧交给 Host", async () => {
    const { client, push, requests } = fakeClient();
    const d = new Desktop(client);
    push(balanced);
    d.setReceive({ lowLatencyJitter: true });
    await d.setMode("balanced");
    expect(d.getSnapshot().receive.lowLatencyJitter).toBe(false);
    expect(d.getSnapshot().receiveCustom).toBe(false);
    await d.setMode("lowLatency");
    const sent = requests.filter((r) => r.case === "setStreamSettings");
    expect(sent.at(-1)?.value.settings).toEqual(lowLatency);
    expect(d.getSnapshot().receive.lowLatencyJitter).toBe(true);
  });
});

describe("低延迟抖动缓冲的两部分", () => {
  const chrome =
    "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/159.0.0.0 Safari/537.36";
  const safari =
    "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/27.2 Safari/605.1.15";
  const iosChrome =
    "Mozilla/5.0 (iPhone; CPU iPhone OS 27_2 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/159.0.0.0 Mobile/15E148 Safari/604.1";
  const firefox =
    "Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:150.0) Gecko/20100101 Firefox/150.0";

  it("Chrome、Firefox 两者都开", () => {
    expect(pickLowJitterParts(null, chrome)).toEqual({
      target: true,
      playout: true,
    });
    expect(pickLowJitterParts(null, firefox)).toEqual({
      target: true,
      playout: true,
    });
  });

  it("WebKit（Safari、iOS 上的 Chrome）不带 playout-delay", () => {
    expect(pickLowJitterParts(null, safari)).toEqual({
      target: true,
      playout: false,
    });
    expect(pickLowJitterParts(null, iosChrome)).toEqual({
      target: true,
      playout: false,
    });
  });

  it("调试开关优先", () => {
    expect(pickLowJitterParts("target", chrome)).toEqual({
      target: true,
      playout: false,
    });
    expect(pickLowJitterParts("playout", chrome)).toEqual({
      target: false,
      playout: true,
    });
    expect(pickLowJitterParts("both", safari)).toEqual({
      target: true,
      playout: true,
    });
  });
});
