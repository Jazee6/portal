// 延迟测量（docs/protocol.md §7 延迟测量）：调试面板打开期间每秒请求一次 GetVideoTiming，
// 同时用它估算两端时钟差；画面每显示一帧，用 RTP 时间戳换回 Host 的采集时刻，算出“采集到显示”的耗时。
// 本地时刻一律用 performance.now()（与 requestVideoFrameCallback 的时间戳同一个时钟）。
import type { DurationStats, VideoTiming } from "@portal/proto/control";
import type { PortalClient } from "./client";

// 时钟差取最近 CLOCK_WINDOW 次请求中往返最短的一次。
const CLOCK_WINDOW = 30;
// 延迟样本保留最近 LATENCY_WINDOW 帧。
const LATENCY_WINDOW = 300;
const TIMING_TIMEOUT_MS = 3000;
// 超过这个值的延迟样本当作时钟错配丢弃。
const MAX_SAMPLE_MS = 60_000;

export interface Spread {
  p50: number;
  p95: number;
  n: number;
}

// percentiles 返回中位数与 95 分位（与 Host 的算法相同），没有样本时为 null。
export function percentiles(values: readonly number[]): Spread | null {
  if (values.length === 0) return null;
  const s = values.toSorted((a, b) => a - b);
  const at = (q: number) => s[Math.min(Math.floor(q * s.length), s.length - 1)];
  return { p50: at(0.5), p95: at(0.95), n: s.length };
}

// ClockSync 估算 Host 时钟（Unix 毫秒）与本地 performance.now() 的差：host ≈ local + offset。
export class ClockSync {
  private samples: { offset: number; rtt: number }[] = [];

  // t0、t1 是发送请求前、收到响应后的本地时刻，hostMs 是 Host 处理请求时的时刻。
  add(t0: number, t1: number, hostMs: number) {
    this.samples.push({ offset: hostMs - (t0 + t1) / 2, rtt: t1 - t0 });
    if (this.samples.length > CLOCK_WINDOW) this.samples.shift();
  }

  best(): { offset: number; rtt: number } | null {
    let best: { offset: number; rtt: number } | null = null;
    for (const s of this.samples) if (!best || s.rtt < best.rtt) best = s;
    return best;
  }

  reset() {
    this.samples = [];
  }
}

export interface VideoClock {
  rtp: number;
  // 那一帧的采集时刻（Host 时钟，Unix 毫秒）。
  capturedMs: number;
}

// captureTime 把 RTP 时间戳换回 Host 的采集时刻（Unix 毫秒）：90 kHz，按 32 位有符号差计算（处理回绕）。
export function captureTime(rtp: number, clock: VideoClock): number {
  return clock.capturedMs + ((rtp - clock.rtp) | 0) / 90;
}

export interface HostTimings {
  queue: Spread | null;
  encode: Spread | null;
  send: Spread | null;
}

export interface LatencySnapshot {
  // 采集到显示（毫秒）；浏览器不提供 rtpTimestamp、或还没对上时钟时为 null。
  latency: Spread | null;
  // 浏览器是否在帧回调里提供 rtpTimestamp（还没收到帧时为 null）。
  rtpTimestamp: boolean | null;
  clockOffsetMs: number | null;
  clockRttMs: number | null;
  // Host 内各段耗时（毫秒）；旧版 Host 不支持时为 null。
  host: HostTimings | null;
}

function spread(d: DurationStats | undefined): Spread | null {
  if (!d?.frames) return null;
  return { p50: d.p50Us / 1000, p95: d.p95Us / 1000, n: d.frames };
}

type FrameVideo = HTMLVideoElement & {
  requestVideoFrameCallback?: (
    cb: (now: number, meta: VideoFrameCallbackMetadata) => void,
  ) => number;
  cancelVideoFrameCallback?: (handle: number) => void;
};

export class LatencyMeter {
  private clock = new ClockSync();
  private video: FrameVideo | null = null;
  private videoClock: VideoClock | null = null;
  private host: HostTimings | null = null;
  private samples: number[] = [];
  private rtpSeen: boolean | null = null;
  private active = 0;
  private frameHandle: number | null = null;
  private pollGen = 0;

  constructor(private client: PortalClient) {
    // 换了视频轨（续连、Host 重建 VideoTrack）：RTP 时间戳的起点随之改变，旧的对应关系与样本作废。
    client.onVideo(() => {
      this.videoClock = null;
      this.samples = [];
    });
  }

  // setVideo 由画面组件调用，传 null 表示画面已卸载。
  setVideo(v: HTMLVideoElement | null) {
    this.stopFrames();
    this.video = v;
    this.samples = [];
    this.startFrames();
  }

  // start / stop 计数：调试面板打开期间测量。
  start() {
    this.active++;
    if (this.active === 1) {
      this.samples = [];
      this.clock.reset();
      this.startFrames();
    }
  }

  stop() {
    this.active = Math.max(0, this.active - 1);
    if (this.active === 0) {
      this.stopFrames();
      this.videoClock = null;
      this.host = null;
    }
  }

  // poll 请求一次 GetVideoTiming。旧版 Host 返回错误时清空 Host 数据。
  async poll() {
    const gen = ++this.pollGen;
    const t0 = performance.now();
    let timing: VideoTiming | undefined;
    try {
      const r = await this.client.request(
        { request: { case: "getVideoTiming", value: {} } },
        TIMING_TIMEOUT_MS,
      );
      timing = r.result.case === "videoTiming" ? r.result.value : undefined;
    } catch {
      timing = undefined;
    }
    const t1 = performance.now();
    // 更晚发出的 poll 已经有结果，或测量已停止：这次的结果作废。
    if (gen !== this.pollGen || this.active === 0) return;
    if (!timing) {
      this.host = null;
      this.videoClock = null;
      return;
    }
    this.clock.add(t0, t1, Number(timing.hostTimeUs) / 1000);
    this.videoClock = timing.hasClock
      ? {
          rtp: timing.rtpTimestamp,
          capturedMs: Number(timing.capturedUs) / 1000,
        }
      : null;
    this.host = {
      queue: spread(timing.queue),
      encode: spread(timing.encode),
      send: spread(timing.send),
    };
  }

  snapshot(): LatencySnapshot {
    const best = this.clock.best();
    return {
      latency: percentiles(this.samples),
      rtpTimestamp: this.rtpSeen,
      clockOffsetMs: best?.offset ?? null,
      clockRttMs: best?.rtt ?? null,
      host: this.host,
    };
  }

  // drawn 由接收路径 B 的画面组件在每次绘制后调用（主线程的 performance.now()），只在测量期间记录。
  drawn(rtp: number, at: number) {
    if (this.active > 0) this.frame(rtp, at);
  }

  // frame 处理一帧的显示：display 是本地显示时刻（performance.now() 时钟）。
  frame(rtp: number | undefined, display: number) {
    if (rtp === undefined) {
      this.rtpSeen = false;
      return;
    }
    this.rtpSeen = true;
    const best = this.clock.best();
    if (!best || !this.videoClock) return;
    const captured = captureTime(rtp, this.videoClock) - best.offset;
    const sample = display - captured;
    // RTP 起点刚换、新的对应关系还没取到时会算出几小时的差：丢掉。
    if (!(Math.abs(sample) <= MAX_SAMPLE_MS)) return;
    this.samples.push(sample);
    if (this.samples.length > LATENCY_WINDOW) this.samples.shift();
  }

  private startFrames() {
    const v = this.video;
    if (!v || this.active === 0 || this.frameHandle !== null) return;
    if (!v.requestVideoFrameCallback) {
      this.rtpSeen = false;
      return;
    }
    const onFrame = (now: number, meta: VideoFrameCallbackMetadata) => {
      if (this.video !== v || this.active === 0) {
        // 旧 <video> 迟到的回调不能抹掉新 <video> 的句柄。
        if (this.video === v) this.frameHandle = null;
        return;
      }
      this.frame(
        meta.rtpTimestamp,
        meta.expectedDisplayTime ?? meta.presentationTime ?? now,
      );
      this.frameHandle = v.requestVideoFrameCallback?.(onFrame) ?? null;
    };
    this.frameHandle = v.requestVideoFrameCallback(onFrame);
  }

  private stopFrames() {
    if (this.frameHandle !== null)
      this.video?.cancelVideoFrameCallback?.(this.frameHandle);
    this.frameHandle = null;
  }
}

const meters = new WeakMap<PortalClient, LatencyMeter>();

export function latencyMeter(client: PortalClient): LatencyMeter {
  let m = meters.get(client);
  if (!m) {
    m = new LatencyMeter(client);
    meters.set(client, m);
  }
  return m;
}
