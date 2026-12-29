import { Capability, ErrorCode } from "@portal/proto/common";
import {
  BitRateCap,
  Degradation,
  EncodeBuffer,
  FrameRateCap,
} from "@portal/proto/control";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PortalClient } from "./client";
import { Desktop, DesktopError, presetCaps } from "./desktop";
import { displayMode, presetEncode, presetReceive } from "./stream-mode";

type Result = { case: string; value?: unknown };
interface Pending {
  kind: string;
  value: Record<string, unknown>;
  resolve: (result: Result) => void;
  reject: (e: unknown) => void;
}

// 屏幕是否 HDR 的 MediaQueryList：记下挂上的 change 监听。
class FakeMedia {
  matches = false;
  listeners = new Set<(e: { matches: boolean }) => void>();
  addEventListener(type: string, l: (e: { matches: boolean }) => void) {
    if (type === "change") this.listeners.add(l);
  }
  removeEventListener(type: string, l: (e: { matches: boolean }) => void) {
    if (type === "change") this.listeners.delete(l);
  }
  emit(matches: boolean) {
    this.matches = matches;
    for (const l of this.listeners) l({ matches });
  }
}

// 最小的 PortalClient：已连通、有 Desktop 能力；held 里的请求挂起，由测试决定结果，其余请求直接 ack。
function setup(held: string[] = []) {
  const media = new FakeMedia();
  vi.stubGlobal("matchMedia", () => media);
  const control: ((m: unknown) => void)[] = [];
  const disposers: (() => void)[] = [];
  const pending: Pending[] = [];
  const sent: string[] = [];
  let codecReads = 0;
  const client = {
    getState: () => ({
      phase: "admitted",
      rtc: "connected",
      stalled: false,
      capabilities: [Capability.DESKTOP],
    }),
    subscribe: () => () => {},
    onControl: (l: (m: unknown) => void) => {
      control.push(l);
      return () => {};
    },
    onDispose: (fn: () => void) => disposers.push(fn),
    onVideo: () => () => {},
    getVideoReceiver: () => null,
    getAuxReceiver: () => null,
    setJitterBufferTarget: () => {},
    videoCodec: async () => {
      codecReads++;
      return "video/H264";
    },
    request: (r: {
      request: { case: string; value: Record<string, unknown> };
    }) => {
      const { case: kind, value } = r.request;
      sent.push(kind);
      if (kind === "listDisplays")
        return Promise.resolve({
          result: {
            case: "displays",
            value: {
              displays: [
                { id: "a", primary: true },
                { id: "b", primary: false },
              ],
            },
          },
        });
      if (!held.includes(kind))
        return Promise.resolve({ result: { case: "ack", value: {} } });
      return new Promise((resolve, reject) =>
        pending.push({
          kind,
          value,
          resolve: (result) => resolve({ result }),
          reject,
        }),
      );
    },
  } as unknown as PortalClient;
  const event = (e: { case: string; value: unknown }) => {
    for (const l of control)
      l({ message: { case: "event", value: { event: e } } });
  };
  const dispose = () => {
    for (const fn of disposers) fn();
  };
  return {
    client,
    media,
    pending,
    sent,
    event,
    dispose,
    codecReads: () => codecReads,
  };
}

// 等能力查询、编码上报等微任务跑完。
const flush = async () => {
  for (let i = 0; i < 5; i++) await new Promise((r) => setTimeout(r, 0));
};

const ack: Result = { case: "ack", value: {} };
const disabled: Result = {
  case: "error",
  value: { code: ErrorCode.CAPABILITY_DISABLED },
};

const watches = (pending: Pending[]) =>
  pending.filter((p) => p.kind === "watchDisplay");

const BALANCED = presetEncode("balanced", {
  chroma444: false,
  webcodecs: false,
  hdr: false,
  hdrView: false,
});

const streamSettings = (
  settings: object,
  caps: { highQuality?: boolean; chroma444?: boolean; hdr?: boolean } = {},
) => ({
  case: "streamSettingsChanged",
  value: {
    webcodecsReceive: false,
    highQuality: caps.highQuality ?? true,
    chroma444: caps.chroma444 ?? false,
    hdr: caps.hdr ?? false,
    audio: false,
    settings,
  },
});

let cleanup: (() => void) | undefined;

beforeEach(() => {
  cleanup = undefined;
});

afterEach(() => {
  cleanup?.();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("Desktop.setMode", () => {
  it("编码侧请求失败时接收侧改回原样，不停留在自定义", async () => {
    const t = setup(["setStreamSettings"]);
    cleanup = t.dispose;
    const d = new Desktop(t.client);
    await flush();
    t.event(streamSettings(BALANCED));
    expect(d.getSnapshot().receive).toEqual(
      presetReceive("balanced", presetCaps(d.getSnapshot())),
    );

    const p = d.setMode("lowLatency");
    // 请求还没回来时接收侧已按低延迟预设改了。
    expect(d.getSnapshot().receive.lowLatencyJitter).toBe(true);
    t.pending
      .find((x) => x.kind === "setStreamSettings")!
      .resolve({ case: "error", value: { code: ErrorCode.PERMISSION_DENIED } });
    await expect(p).rejects.toBeInstanceOf(DesktopError);

    const s = d.getSnapshot();
    expect(s.receive.lowLatencyJitter).toBe(false);
    expect(s.receiveCustom).toBe(false);
    expect(displayMode(s.stream!, s.receive, presetCaps(s))).toBe("balanced");
  });

  it("请求抛错（超时、断线）时也回滚，原本的自定义状态保持", async () => {
    const t = setup(["setStreamSettings"]);
    cleanup = t.dispose;
    const d = new Desktop(t.client);
    await flush();
    t.event(streamSettings(BALANCED));
    d.setReceive({ lowLatencyJitter: true, webcodecs: false });
    expect(d.getSnapshot().receiveCustom).toBe(true);

    const p = d.setMode("balanced");
    expect(d.getSnapshot().receiveCustom).toBe(false);
    t.pending
      .find((x) => x.kind === "setStreamSettings")!
      .reject(new Error("timeout"));
    await expect(p).rejects.toThrow("timeout");

    const s = d.getSnapshot();
    expect(s.receive).toEqual({ lowLatencyJitter: true, webcodecs: false });
    expect(s.receiveCustom).toBe(true);
  });
});

describe("Desktop 切屏", () => {
  it("旧请求的 CAPABILITY_DISABLED 不覆盖新请求的结果", async () => {
    const t = setup(["watchDisplay"]);
    cleanup = t.dispose;
    const d = new Desktop(t.client);
    await flush();
    d.start();
    await flush();
    d.select("b");
    await flush();
    const [a, b] = watches(t.pending);
    expect(a!.value.displayId).toBe("a");
    expect(b!.value.displayId).toBe("b");

    b!.resolve(ack);
    await flush();
    a!.resolve(disabled);
    await flush();
    expect(d.getSnapshot().unsupported).toBe(false);
  });

  it("旧请求的 ack 不清掉新请求的 unsupported", async () => {
    const t = setup(["watchDisplay"]);
    cleanup = t.dispose;
    const d = new Desktop(t.client);
    await flush();
    d.start();
    await flush();
    d.select("b");
    await flush();
    const [a, b] = watches(t.pending);

    b!.resolve(disabled);
    await flush();
    expect(d.getSnapshot().unsupported).toBe(true);
    a!.resolve(ack);
    await flush();
    expect(d.getSnapshot().unsupported).toBe(true);
  });

  it("切换失败时回到 Host 仍在发送的显示器并提示", async () => {
    const t = setup(["watchDisplay"]);
    cleanup = t.dispose;
    const d = new Desktop(t.client);
    const failed = vi.fn();
    d.onWatchFailed(failed);
    await flush();
    d.start();
    await flush();
    expect(d.getSnapshot().watchedAt).toBeNull();
    watches(t.pending)[0]!.resolve(ack);
    await flush();
    expect(d.getSnapshot().watchedAt).not.toBeNull();
    d.select("b");
    expect(d.getSnapshot().watchedAt).toBeNull();
    await flush();
    watches(t.pending)[1]!.resolve({
      case: "error",
      value: { code: ErrorCode.INTERNAL },
    });
    await flush();
    expect(d.getSnapshot()).toMatchObject({ displayId: "a" });
    expect(d.getSnapshot().watchedAt).not.toBeNull();
    expect(failed).toHaveBeenCalledOnce();
  });

  it("旧请求的错误不把新的观看状态清掉", async () => {
    const t = setup(["watchDisplay"]);
    cleanup = t.dispose;
    const d = new Desktop(t.client);
    await flush();
    // 观看 a → 关闭视图 → 再打开：第三次请求和第一次一样是 a。
    const stop = d.start();
    await flush();
    stop();
    await flush();
    d.start();
    await flush();
    const [first, second, third] = watches(t.pending);
    expect([first, second, third].map((x) => x!.value.displayId)).toEqual([
      "a",
      "",
      "a",
    ]);

    second!.resolve(ack);
    third!.resolve(ack);
    await flush();
    first!.reject(new Error("timeout"));
    await flush();
    // 观看状态仍是 a：再选 a 不会重新发 WatchDisplay，编码也照常读取。
    d.select("a");
    await flush();
    expect(watches(t.pending)).toHaveLength(3);
    expect(d.getSnapshot().codec).toBe("video/H264");
  });
});

describe("Desktop 与 Host 的能力回落", () => {
  const HQ_HDR = {
    frameRateCap: FrameRateCap.STANDARD,
    encodeBuffer: EncodeBuffer.HALF_SECOND,
    bitRateCap: BitRateCap.DOUBLE,
    degradation: Degradation.KEEP_RESOLUTION,
    chroma444: true,
    hdr: true,
  };

  it("Host 运行时回落掉 HDR（settings 里仍为 true）时仍是高画质，不算自定义", async () => {
    const t = setup();
    cleanup = t.dispose;
    const d = new Desktop(t.client);
    await flush();
    t.event(streamSettings(HQ_HDR, { chroma444: true, hdr: true }));
    let s = d.getSnapshot();
    expect(displayMode(s.stream!, s.receive, presetCaps(s))).toBe(
      "highQuality",
    );

    // HDR 编码器打不开：Host 推送 hdr 为假，settings 原样保留。
    t.event(streamSettings(HQ_HDR, { chroma444: true, hdr: false }));
    s = d.getSnapshot();
    expect(s.hdrHost).toBe(false);
    expect(s.stream?.hdr).toBe(true);
    expect(s.receiveCustom).toBe(false);
    expect(displayMode(s.stream!, s.receive, presetCaps(s))).toBe(
      "highQuality",
    );
  });

  it("接收侧没有自定义时跟着回落后的高画质预设走", async () => {
    const t = setup();
    cleanup = t.dispose;
    const d = new Desktop(t.client);
    await flush();
    t.event(streamSettings(BALANCED));
    // 不支持 4:4:4 与 HDR 的 Host 推送了带这两项的高画质设置。
    t.event(streamSettings(HQ_HDR));
    const s = d.getSnapshot();
    expect(s.receiveCustom).toBe(false);
    expect(s.receive).toEqual(presetReceive("highQuality", presetCaps(s)));
    expect(displayMode(s.stream!, s.receive, presetCaps(s))).toBe(
      "highQuality",
    );
  });
});

describe("Desktop 随 PortalClient 释放", () => {
  it("dispose 时摘掉 matchMedia 的 change 监听", async () => {
    const t = setup();
    const d = new Desktop(t.client);
    await flush();
    expect(t.media.listeners.size).toBe(1);
    t.media.emit(true);
    expect(d.getSnapshot().hdrScreen).toBe(true);

    t.dispose();
    expect(t.media.listeners.size).toBe(0);
    t.media.emit(false);
    expect(d.getSnapshot().hdrScreen).toBe(true);
  });

  it("dispose 时停掉读取编码的定时器", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    const t = setup();
    const d = new Desktop(t.client);
    await flush();
    d.start();
    await flush();
    const before = t.codecReads();
    vi.advanceTimersByTime(4000);
    expect(t.codecReads()).toBe(before + 2);

    t.dispose();
    expect(vi.getTimerCount()).toBe(0);
    vi.advanceTimersByTime(10_000);
    expect(t.codecReads()).toBe(before + 2);
  });
});
