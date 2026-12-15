// 模式（StreamMode）：一组单项的预设（见 protocol.md §7 模式）。Host 只保存编码侧单项，模式名在这里按预设反推；
// 接收侧单项每个 Controller 自己设定，只保存在内存中。
import {
  BitRateCap,
  Degradation,
  EncodeBuffer,
  FrameRateCap,
  type StreamSettings,
} from "@portal/proto/control";

export type StreamMode = "balanced" | "lowLatency" | "highQuality";

export const STREAM_MODES: StreamMode[] = [
  "balanced",
  "lowLatency",
  "highQuality",
];

// 可选的模式：Host 不支持高画质的单项（StreamSettingsChanged.high_quality 为假，旧版 Host）时不提供高画质。
export function streamModes(highQuality: boolean): StreamMode[] {
  return highQuality
    ? STREAM_MODES
    : STREAM_MODES.filter((m) => m !== "highQuality");
}

// 编码侧单项（所有观看者共用，只有 Driver 能改）。
export interface EncodeSettings {
  frameRateCap: FrameRateCap;
  encodeBuffer: EncodeBuffer;
  bitRateCap: BitRateCap;
  degradation: Degradation;
  // 4:4:4 色度补清：Host 给走接收路径 B 的观看者编色度辅助码流（只有 Windows Host 支持）。
  chroma444: boolean;
  // HDR（自动）：Host 显示器是 HDR、所有观看者都能接收 HEVC Main10 时整路改用 HDR；生效时不编 4:4:4。
  hdr: boolean;
}

// 预设里取决于两端能力的部分：高画质打开 Host 支持的 4:4:4 与 HDR；本机还能走接收路径 B 时接收侧也改走 B（能拼 4:4:4），
// 但本机能显示 HDR、Host 也支持时仍用 <video>：路径 B 把 HDR 映射成 SDR，以 HDR 为准。
export interface PresetCaps {
  // Host 支持 4:4:4（StreamSettingsChanged.chroma444）。
  chroma444: boolean;
  // 本浏览器与 Host 都支持接收路径 B。
  webcodecs: boolean;
  // Host 支持 HDR（StreamSettingsChanged.hdr）。
  hdr: boolean;
  // 本机能显示 HDR：能硬件解码 HEVC Main10 PQ，屏幕也是 HDR。
  hdrView: boolean;
}

export const NO_CAPS: PresetCaps = {
  chroma444: false,
  webcodecs: false,
  hdr: false,
  hdrView: false,
};

// 接收侧单项（每个 Controller 自己）。
export interface ReceiveSettings {
  // 低延迟抖动缓冲：jitterBufferTarget 设为 0，Host 加 playout-delay 扩展头。
  lowLatencyJitter: boolean;
  // 接收路径 B：自己解码（WebCodecs）并用 WebGPU 绘制；为假时是浏览器原生的 <video>（路径 A）。
  // 浏览器与 Host 都支持时才能打开；高画质在能拼 4:4:4、又不能显示 HDR 时用它（见 PresetCaps）。
  webcodecs: boolean;
}

const PRESETS: Record<
  StreamMode,
  { encode: EncodeSettings; receive: ReceiveSettings }
> = {
  balanced: {
    encode: {
      frameRateCap: FrameRateCap.STANDARD,
      encodeBuffer: EncodeBuffer.DEFAULT,
      bitRateCap: BitRateCap.STANDARD,
      degradation: Degradation.STANDARD,
      chroma444: false,
      hdr: false,
    },
    receive: { lowLatencyJitter: false, webcodecs: false },
  },
  lowLatency: {
    encode: {
      frameRateCap: FrameRateCap.HIGH,
      encodeBuffer: EncodeBuffer.ONE_FRAME,
      bitRateCap: BitRateCap.STANDARD,
      degradation: Degradation.STANDARD,
      chroma444: false,
      hdr: false,
    },
    receive: { lowLatencyJitter: true, webcodecs: false },
  },
  // 4:4:4、HDR 与接收路径 B 取决于两端能力（见 presetEncode、presetReceive）。
  highQuality: {
    encode: {
      frameRateCap: FrameRateCap.STANDARD,
      encodeBuffer: EncodeBuffer.HALF_SECOND,
      bitRateCap: BitRateCap.DOUBLE,
      degradation: Degradation.KEEP_RESOLUTION,
      chroma444: false,
      hdr: false,
    },
    receive: { lowLatencyJitter: false, webcodecs: false },
  },
};

export const DEFAULT_RECEIVE: ReceiveSettings = {
  ...PRESETS.balanced.receive,
};

export function presetEncode(
  mode: StreamMode,
  caps: PresetCaps,
): EncodeSettings {
  const e = PRESETS[mode].encode;
  return mode === "highQuality"
    ? { ...e, chroma444: caps.chroma444, hdr: caps.hdr }
    : { ...e };
}

export function presetReceive(
  mode: StreamMode,
  caps: PresetCaps,
): ReceiveSettings {
  const r = PRESETS[mode].receive;
  return mode === "highQuality" &&
    caps.chroma444 &&
    caps.webcodecs &&
    !(caps.hdr && caps.hdrView)
    ? { ...r, webcodecs: true }
    : { ...r };
}

// 把 Host 推送的设置规整为明确的取值：未指定按均衡处理。
export function normalizeEncode(s: StreamSettings | undefined): EncodeSettings {
  return {
    frameRateCap:
      s?.frameRateCap === FrameRateCap.HIGH
        ? FrameRateCap.HIGH
        : FrameRateCap.STANDARD,
    encodeBuffer:
      s?.encodeBuffer === EncodeBuffer.ONE_FRAME ||
      s?.encodeBuffer === EncodeBuffer.HALF_SECOND
        ? s.encodeBuffer
        : EncodeBuffer.DEFAULT,
    bitRateCap:
      s?.bitRateCap === BitRateCap.DOUBLE
        ? BitRateCap.DOUBLE
        : BitRateCap.STANDARD,
    degradation:
      s?.degradation === Degradation.KEEP_RESOLUTION
        ? Degradation.KEEP_RESOLUTION
        : Degradation.STANDARD,
    chroma444: s?.chroma444 === true,
    hdr: s?.hdr === true,
  };
}

// Host 不支持（或运行时回落掉）的单项不比较：它在 settings 里可能仍是 true，模式不该因此变成“自定义”。
function sameEncode(
  a: EncodeSettings,
  b: EncodeSettings,
  caps: PresetCaps,
): boolean {
  return (
    a.frameRateCap === b.frameRateCap &&
    a.encodeBuffer === b.encodeBuffer &&
    a.bitRateCap === b.bitRateCap &&
    a.degradation === b.degradation &&
    (!caps.chroma444 || a.chroma444 === b.chroma444) &&
    (!caps.hdr || a.hdr === b.hdr)
  );
}

export function sameReceive(a: ReceiveSettings, b: ReceiveSettings): boolean {
  return (
    a.lowLatencyJitter === b.lowLatencyJitter && a.webcodecs === b.webcodecs
  );
}

// 编码侧单项对应的模式；不是任何预设时为 null。
export function encodeMode(
  e: EncodeSettings,
  caps: PresetCaps,
): StreamMode | null {
  return (
    STREAM_MODES.find((m) => sameEncode(e, presetEncode(m, caps), caps)) ?? null
  );
}

// 显示的模式：编码侧与自己的接收侧都和某个预设一致时为它，否则为“自定义”。
export function displayMode(
  e: EncodeSettings,
  r: ReceiveSettings,
  caps: PresetCaps,
): StreamMode | "custom" {
  const mode = encodeMode(e, caps);
  return mode && sameReceive(r, presetReceive(mode, caps)) ? mode : "custom";
}

// 低延迟抖动缓冲的两部分：浏览器的 jitterBufferTarget = 0，Host 带 playout-delay 扩展头。
export interface LowJitterParts {
  target: boolean;
  playout: boolean;
}

// 低延迟抖动缓冲实际开哪几部分。Safari 等 WebKit 浏览器收到 playout-delay（min 0）后画面卡住不动
// （2026-12-12 Safari 27.2 实测，只设 jitterBufferTarget 则正常），所以只开 jitterBufferTarget。
// override 是调试开关（localStorage 的 portal.lowJitter）："target" / "playout" 只开一半，"both" 两者都开（不管浏览器）。
export function pickLowJitterParts(
  override: string | null,
  userAgent: string,
): LowJitterParts {
  if (override === "target") return { target: true, playout: false };
  if (override === "playout") return { target: false, playout: true };
  if (override === "both") return { target: true, playout: true };
  return { target: true, playout: !isWebKit(userAgent) };
}

// 是否为 WebKit 内核（Safari，以及 iOS 上的所有浏览器）；Chromium 系的 UA 也带 AppleWebKit，要排除。
function isWebKit(userAgent: string): boolean {
  return (
    /AppleWebKit\//.test(userAgent) &&
    !/(?:\b|Headless)(?:Chrome|Chromium|Edg|OPR)\//.test(userAgent)
  );
}
