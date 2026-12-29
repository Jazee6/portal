import { Capability } from "@portal/proto/common";
import {
  AudioBitRate,
  BitRateCap,
  type ControlHostMessage,
  type ControlRequest,
  Degradation,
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
  NO_CAPS,
  normalizeEncode,
  presetEncode,
  presetReceive,
  streamModes,
} from "./stream-mode";

const balanced = presetEncode("balanced", NO_CAPS);
const lowLatency = presetEncode("lowLatency", NO_CAPS);
const highQuality = presetEncode("highQuality", NO_CAPS);

describe("模式反推", () => {
  it("未指定按均衡处理", () => {
    expect(normalizeEncode(undefined)).toEqual(balanced);
    expect(encodeMode(normalizeEncode(undefined), NO_CAPS)).toBe("balanced");
    // Host 运行时 HDR 回落：StreamSettingsChanged.hdr 变为 false，settings.hdr 仍是 true，仍算高画质。
    const caps = { ...NO_CAPS, hdr: true, chroma444: true };
    const hq = presetEncode("highQuality", caps);
    expect(encodeMode(hq, { ...caps, hdr: false })).toBe("highQuality");
  });
  it("编码侧与接收侧都对上预设才显示这个模式，否则为自定义", () => {
    expect(
      displayMode(
        lowLatency,
        { lowLatencyJitter: true, webcodecs: false },
        NO_CAPS,
      ),
    ).toBe("lowLatency");
    expect(
      displayMode(
        lowLatency,
        { lowLatencyJitter: false, webcodecs: false },
        NO_CAPS,
      ),
    ).toBe("custom");
    expect(
      displayMode(
        { ...balanced, frameRateCap: FrameRateCap.HIGH },
        { lowLatencyJitter: false, webcodecs: false },
        NO_CAPS,
      ),
    ).toBe("custom");
  });
  it("高画质：约 0.5 秒的缓冲、码率翻倍、不降分辨率", () => {
    const pushed = normalizeEncode({
      $typeName: "portal.v1.StreamSettings",
      frameRateCap: FrameRateCap.STANDARD,
      encodeBuffer: EncodeBuffer.HALF_SECOND,
      bitRateCap: BitRateCap.DOUBLE,
      degradation: Degradation.KEEP_RESOLUTION,
      chroma444: false,
      hdr: false,
      audioBitRate: AudioBitRate.AUDIO_BIT_RATE_UNSPECIFIED,
    });
    expect(pushed).toEqual(highQuality);
    expect(
      displayMode(
        pushed,
        { lowLatencyJitter: false, webcodecs: false },
        NO_CAPS,
      ),
    ).toBe("highQuality");
    // 只改一项就是自定义。
    expect(
      encodeMode({ ...highQuality, bitRateCap: BitRateCap.STANDARD }, NO_CAPS),
    ).toBe(null);
  });
  it("高画质在 Host 支持时开 4:4:4，能走接收路径 B 时接收侧也改走 B", () => {
    const hostOnly = { ...NO_CAPS, chroma444: true };
    const both = { ...NO_CAPS, chroma444: true, webcodecs: true };
    expect(presetEncode("highQuality", hostOnly).chroma444).toBe(true);
    expect(presetEncode("balanced", both).chroma444).toBe(false);
    expect(presetReceive("highQuality", hostOnly).webcodecs).toBe(false);
    expect(presetReceive("highQuality", both).webcodecs).toBe(true);
    expect(
      presetReceive("highQuality", { ...NO_CAPS, webcodecs: true }).webcodecs,
    ).toBe(false);
    const hq = presetEncode("highQuality", both);
    expect(encodeMode(hq, both)).toBe("highQuality");
    // Host 支持 4:4:4 时，没开它的高画质单项是自定义。
    expect(encodeMode(highQuality, both)).toBe(null);
    // 不能走路径 B 的观看者（如 Safari）用 <video> 也显示为高画质。
    expect(
      displayMode(hq, { lowLatencyJitter: false, webcodecs: false }, hostOnly),
    ).toBe("highQuality");
    expect(
      displayMode(hq, { lowLatencyJitter: false, webcodecs: false }, both),
    ).toBe("custom");
  });
  it("高画质在 Host 支持时开 HDR；本机能显示 HDR 时接收侧以 HDR 为准，仍用 <video>", () => {
    const all = { chroma444: true, webcodecs: true, hdr: true, hdrView: false };
    const hq = presetEncode("highQuality", all);
    expect(hq.hdr).toBe(true);
    expect(hq.chroma444).toBe(true);
    expect(presetEncode("highQuality", NO_CAPS).hdr).toBe(false);
    expect(presetEncode("lowLatency", all).hdr).toBe(false);
    // SDR 屏幕：照样走路径 B 拼 4:4:4（Host 显示器是 HDR 时由浏览器映射成 SDR）。
    expect(presetReceive("highQuality", all).webcodecs).toBe(true);
    const hdrView = { ...all, hdrView: true };
    expect(presetReceive("highQuality", hdrView).webcodecs).toBe(false);
    // Host 不支持 HDR 时本机能不能显示都一样。
    expect(
      presetReceive("highQuality", { ...hdrView, hdr: false }).webcodecs,
    ).toBe(true);
    expect(
      displayMode(hq, { lowLatencyJitter: false, webcodecs: false }, hdrView),
    ).toBe("highQuality");
    // Host 支持 HDR 时，没开它的高画质单项是自定义。
    expect(encodeMode({ ...hq, hdr: false }, all)).toBe(null);
  });
  it("Host 不支持时不提供高画质", () => {
    expect(streamModes(false)).toEqual(["balanced", "lowLatency"]);
    expect(streamModes(true)).toContain("highQuality");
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
      stalled: false,
      capabilities: [Capability.DESKTOP],
    }),
    request: async (r: { request: ControlRequest["request"] }) => {
      requests.push(r.request);
      if (r.request.case === "listDisplays")
        return { result: { case: "displays", value: { displays: [] } } };
      return { result: { case: "ack", value: {} } };
    },
    setJitterBufferTarget: (ms: number | null) => jitter.push(ms),
    onVideo: () => () => {},
    onDispose: () => {},
    getVideoReceiver: () => null,
    getAuxReceiver: () => null,
    videoCodec: async () => null,
  } as unknown as PortalClient;
  const push = (
    settings: typeof balanced,
    webcodecsReceive = false,
    hqHost = false,
    chroma444Host = false,
    hdrHost = false,
    audioHost = false,
  ) => {
    for (const f of control)
      f({
        message: {
          case: "event",
          value: {
            event: {
              case: "streamSettingsChanged",
              value: {
                settings,
                webcodecsReceive,
                highQuality: hqHost,
                chroma444: chroma444Host,
                hdr: hdrHost,
                audio: audioHost,
              },
            },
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
    d.setReceive({ lowLatencyJitter: true, webcodecs: false });
    expect(d.getSnapshot().receiveCustom).toBe(true);
    push(lowLatency);
    push(balanced);
    expect(d.getSnapshot().receive.lowLatencyJitter).toBe(true);
    expect(jitter).toEqual([0]);
    // 改回和当前预设一致：重新跟随。
    d.setReceive({ lowLatencyJitter: false, webcodecs: false });
    expect(d.getSnapshot().receiveCustom).toBe(false);
    push(lowLatency);
    expect(d.getSnapshot().receive.lowLatencyJitter).toBe(true);
  });

  it("Driver 选模式：自己的接收侧一起改，编码侧交给 Host", async () => {
    const { client, push, requests } = fakeClient();
    const d = new Desktop(client);
    push(balanced);
    d.setReceive({ lowLatencyJitter: true, webcodecs: false });
    await d.setMode("balanced");
    expect(d.getSnapshot().receive.lowLatencyJitter).toBe(false);
    expect(d.getSnapshot().receiveCustom).toBe(false);
    await d.setMode("lowLatency");
    const sent = requests.filter((r) => r.case === "setStreamSettings");
    expect(sent.at(-1)?.value.settings).toEqual(lowLatency);
    expect(d.getSnapshot().receive.lowLatencyJitter).toBe(true);
  });
});

describe("高画质", () => {
  it("Host 推送支持信号；Driver 选高画质时把三个单项交给 Host", async () => {
    const { client, push, requests } = fakeClient();
    const d = new Desktop(client);
    push(balanced);
    expect(d.getSnapshot().highQualityHost).toBe(false);
    push(balanced, false, true);
    expect(d.getSnapshot().highQualityHost).toBe(true);
    await d.setMode("highQuality");
    const sent = requests.filter((r) => r.case === "setStreamSettings");
    expect(sent.at(-1)?.value.settings).toEqual(highQuality);
    expect(d.getSnapshot().receive).toEqual({
      lowLatencyJitter: false,
      webcodecs: false,
    });
  });
});

describe("4:4:4", () => {
  it("Host 支持时高画质打开 4:4:4；本机不能走路径 B 时接收侧仍是 <video>", async () => {
    const { client, push, requests } = fakeClient();
    const d = new Desktop(client);
    push(balanced, true, true, true);
    expect(d.getSnapshot().chroma444Host).toBe(true);
    await d.setMode("highQuality");
    const sent = requests.filter((r) => r.case === "setStreamSettings");
    const hq = { ...highQuality, chroma444: true };
    expect(sent.at(-1)?.value.settings).toEqual(hq);
    // 测试环境没有 WebGPU：接收侧和均衡相同，也不算自定义。
    push(hq, true, true, true);
    expect(d.getSnapshot().receive.webcodecs).toBe(false);
    expect(d.getSnapshot().receiveCustom).toBe(false);
  });
});

describe("HDR", () => {
  it("Host 支持时高画质打开 HDR，并上报能否接收 HEVC Main10", async () => {
    const { client, push, requests } = fakeClient();
    const d = new Desktop(client);
    push(balanced, true, true, false, true);
    expect(d.getSnapshot().hdrHost).toBe(true);
    await d.setMode("highQuality");
    const sent = requests.filter((r) => r.case === "setStreamSettings");
    const hq = { ...highQuality, hdr: true };
    expect(sent.at(-1)?.value.settings).toEqual(hq);
    push(hq, true, true, false, true);
    expect(d.getSnapshot().receiveCustom).toBe(false);
    // 测试环境查不到 HEVC 硬件解码：上报的编码里没有 H265_MAIN10。
    await new Promise((r) => setTimeout(r, 0));
    const codecs = requests.filter((r) => r.case === "setVideoCodecs");
    expect(codecs.length).toBeGreaterThan(0);
    expect(codecs.at(-1)?.value.codecs).toEqual([]);
    expect(d.getSnapshot().hevc).toBe(false);
  });
});

describe("System Audio", () => {
  it("Host 推送支持信号与码率上限；静音经 SetReceiveOptions 告诉 Host", async () => {
    const { client, push, requests } = fakeClient();
    const d = new Desktop(client);
    push(balanced);
    expect(d.getSnapshot().audioHost).toBe(false);
    push(
      {
        ...balanced,
        audioBitRate: AudioBitRate.AUDIO_BIT_RATE_160K,
      } as typeof balanced,
      false,
      false,
      false,
      false,
      true,
    );
    expect(d.getSnapshot().audioHost).toBe(true);
    expect(d.getSnapshot().audioBitRate).toBe(AudioBitRate.AUDIO_BIT_RATE_160K);
    // 模式里的编码侧单项不含音频：只比较画面的单项。
    expect(d.getSnapshot().stream).toEqual(balanced);
    d.setAudioMuted(true);
    await new Promise((r) => setTimeout(r, 0));
    const sent = requests.filter((r) => r.case === "setReceiveOptions");
    expect(sent.at(-1)?.value.audioMuted).toBe(true);
    d.setAudioMuted(false);
    expect(d.getSnapshot().audioMuted).toBe(false);
  });

  it("Driver 改码率上限：编码侧其他单项原样带上；切换模式时不带音频（Host 不修改）", async () => {
    const { client, push, requests } = fakeClient();
    const d = new Desktop(client);
    push(lowLatency, false, false, false, false, true);
    await d.setAudioBitRate(AudioBitRate.AUDIO_BIT_RATE_64K);
    const sent = requests.filter((r) => r.case === "setStreamSettings");
    expect(sent.at(-1)?.value.settings).toEqual({
      ...lowLatency,
      audioBitRate: AudioBitRate.AUDIO_BIT_RATE_64K,
    });
    await d.setMode("balanced");
    expect(
      requests.filter((r) => r.case === "setStreamSettings").at(-1)?.value
        .settings?.audioBitRate,
    ).toBeUndefined();
  });
});

describe("接收路径 B", () => {
  it("Host 推送支持信号；打开后告诉 Host，关掉时先告诉 Host 再请求关键帧", async () => {
    const { client, push, requests } = fakeClient();
    const d = new Desktop(client);
    push(balanced);
    expect(d.getSnapshot().webcodecsHost).toBe(false);
    push(balanced, true);
    expect(d.getSnapshot().webcodecsHost).toBe(true);
    d.setReceive({ lowLatencyJitter: false, webcodecs: true });
    expect(d.getSnapshot().receiveCustom).toBe(true);
    const receive = () =>
      requests.flatMap((r) =>
        r.case === "setReceiveOptions" ? [r.value.webcodecs] : [],
      );
    expect(receive()).toEqual([true]);
    requests.length = 0;
    d.setReceive({ lowLatencyJitter: false, webcodecs: false });
    await new Promise((r) => setTimeout(r, 0));
    const order = requests
      .map((r) => r.case)
      .filter((c) => c === "setReceiveOptions" || c === "requestKeyframe");
    expect(order).toEqual(["setReceiveOptions", "requestKeyframe"]);
    expect(receive()).toEqual([false]);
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

  it("HeadlessChrome 不算 WebKit", () => {
    const headless = chrome.replace("Chrome/", "HeadlessChrome/");
    expect(headless).toContain("HeadlessChrome/");
    expect(pickLowJitterParts(null, headless).playout).toBe(true);
  });

  it("预设返回副本，改了不影响下一次", () => {
    const e = presetEncode("balanced", NO_CAPS);
    e.chroma444 = true;
    expect(presetEncode("balanced", NO_CAPS).chroma444).toBe(false);
    const r = presetReceive("balanced", NO_CAPS);
    r.webcodecs = true;
    expect(presetReceive("balanced", NO_CAPS).webcodecs).toBe(false);
  });
});
