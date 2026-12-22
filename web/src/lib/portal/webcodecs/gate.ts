// 接收路径 B 的纯逻辑：VideoDecoder 的 codec 字符串，以及每个组好的帧是送去解码还是丢掉、要不要请求关键帧。
// 放在 worker 之外，便于单测（见 protocol.md §7 接收路径 B）。

// 组好的一帧里决定去留需要的信息（取自 RTCEncodedVideoFrame 与它的 metadata）。
export interface EncodedInfo {
  payloadType: number;
  // 编码的 MIME 类型（小写，如 "video/h264"）；不认识的 payload type 为 null。
  mime: string | null;
  type: "key" | "delta" | "empty";
  // 浏览器给出的帧序号与它参考的帧（Chromium 有，其他浏览器可能没有）。
  frameId?: number;
  dependencies?: readonly number[];
}

export type GateAction =
  // configure：先（重新）配置解码器（换了编码，或解码器出错后关闭了）。
  { kind: "decode"; configure: boolean } | { kind: "drop" };

export interface GateResult {
  action: GateAction;
  // 经 control 请求关键帧（已按间隔节流）。
  askKeyframe: boolean;
}

// 等关键帧期间，两次请求之间的最短间隔（Host 也会把 250 ms 内的请求合并）。
export const KEYFRAME_ASK_MS = 500;
// 记住最近解码过的帧序号，用来发现丢了的参考帧。
// Host 的 GOP 是 10 秒（120 fps 时 1200 帧），长期参考帧可能隔很久才被引用。
const SEEN_LIMIT = 2048;

// DecodeGate 跟踪当前编码与参考帧：换编码、刚开始、解码出错或参考帧丢失后，丢掉帧直到下一个关键帧，并请求关键帧。
export class DecodeGate {
  private payloadType: number | null = null;
  private needKey = true;
  private configured = false;
  private seen = new Set<number>();
  private order: number[] = [];
  private lastAsk = Number.NEGATIVE_INFINITY;

  constructor(private readonly askIntervalMs = KEYFRAME_ASK_MS) {}

  next(f: EncodedInfo, now: number): GateResult {
    if (f.type === "empty" || !f.mime)
      return this.result({ kind: "drop" }, false, now);
    if (f.payloadType !== this.payloadType) {
      this.payloadType = f.payloadType;
      this.needKey = true;
      this.configured = false;
    }
    if (f.type === "key") {
      const configure = !this.configured;
      this.needKey = false;
      this.configured = true;
      this.seen.clear();
      this.order = [];
      this.remember(f.frameId);
      return this.result({ kind: "decode", configure }, false, now);
    }
    if (!this.needKey && f.dependencies?.some((d) => !this.seen.has(d))) {
      this.needKey = true;
    }
    if (this.needKey) return this.result({ kind: "drop" }, true, now);
    this.remember(f.frameId);
    return this.result({ kind: "decode", configure: false }, false, now);
  }

  // 解码器报错（之后它已关闭）：等下一个关键帧，重新配置。
  failed(): void {
    this.needKey = true;
    this.configured = false;
  }

  // 重新开始（刚切到自己解码）：之前的帧没有经过这里，从关键帧开始。
  reset(): void {
    this.payloadType = null;
    this.failed();
    this.lastAsk = Number.NEGATIVE_INFINITY;
  }

  private remember(id: number | undefined) {
    if (id === undefined || this.seen.has(id)) return;
    this.seen.add(id);
    this.order.push(id);
    if (this.order.length > SEEN_LIMIT) this.seen.delete(this.order.shift()!);
  }

  private result(
    action: GateAction,
    wantKey: boolean,
    now: number,
  ): GateResult {
    const askKeyframe = wantKey && now - this.lastAsk >= this.askIntervalMs;
    if (askKeyframe) this.lastAsk = now;
    return { action, askKeyframe };
  }
}

// 看门狗检查的间隔，以及连续多少次“收包在涨、worker 却什么都没收到”才请求关键帧。
export const STALL_CHECK_MS = 1000;
const STALL_CHECKS = 2;

// StallWatch 发现丢包后组不出帧的情况：H.264 / HEVC 有一个包始终没补回来时，浏览器不再把之后的帧交给 worker，
// DecodeGate 也就看不到丢帧，而 Host 忽略这个 Controller 的 PLI，画面会一直冻结到下一个周期关键帧。
// 画面静止时没有包，不算。
export class StallWatch {
  private packets = -1;
  private heard = -1;
  private stalled = 0;

  // packets 是累计收包数，heard 是累计收到的 worker 消息数。返回是否该请求关键帧。
  check(packets: number, heard: number): boolean {
    const silent =
      this.packets >= 0 && packets > this.packets && heard === this.heard;
    this.packets = packets;
    this.heard = heard;
    this.stalled = silent ? this.stalled + 1 : 0;
    if (this.stalled < STALL_CHECKS) return false;
    this.stalled = 0;
    return true;
  }
}

// AV1 固定为 Main profile、8 bit（见 ADR-0008）；level 只是提示，取 5.3（seq_level_idx 15）覆盖原生档。
export const AV1_CODEC = "av01.0.15M.08";

// h264Codec 从关键帧（Annex B）的 SPS 取出 profile、约束与 level，返回 "avc1.PPCCLL"；没有 SPS 时为 null。
// 不能写死：原生档的 level 会高于 SDP 里的 42e01f。
export function h264Codec(data: Uint8Array): string | null {
  for (let i = 0; i + 3 < data.length; i++) {
    if (data[i] !== 0 || data[i + 1] !== 0 || data[i + 2] !== 1) continue;
    const at = i + 3;
    // 0x9f：forbidden_zero_bit 须为 0，nal_unit_type 为 7（SPS）。
    if (at + 3 < data.length && (data[at] & 0x9f) === 7) {
      return `avc1.${hex(data[at + 1])}${hex(data[at + 2])}${hex(data[at + 3])}`;
    }
    i = at - 1;
  }
  return null;
}

function hex(b: number): string {
  return b.toString(16).padStart(2, "0");
}

// HEVC 的 codec 字符串：SDR 为 Main（ADR-0012），HDR 为 Main10（ADR-0010）；码流带 VPS / SPS / PPS（Annex B），level 5.1 只是提示。
export const HEVC_MAIN_CODEC = "hev1.1.6.L153.B0";
export const HEVC_CODEC = "hev1.2.4.L153.B0";

// hevcCodec 从关键帧（Annex B）的 SPS 取出 general_profile_idc：1 为 Main，2 为 Main10；没有 SPS 或是其他 profile 时为 null。
// SPS 的 NAL 头（2 字节）之后一个字节是 VPS id、子层数与 temporal_id_nesting，再往后的第一个字节的低 5 位就是 profile。
export function hevcCodec(data: Uint8Array): string | null {
  for (let i = 0; i + 3 < data.length; i++) {
    if (data[i] !== 0 || data[i + 1] !== 0 || data[i + 2] !== 1) continue;
    const at = i + 3;
    // nal_unit_type 33（SPS）：第一个字节的第 1–6 位。
    if (at + 3 < data.length && ((data[at] >> 1) & 0x3f) === 33) {
      switch (data[at + 3] & 0x1f) {
        case 1:
          return HEVC_MAIN_CODEC;
        case 2:
          return HEVC_CODEC;
        default:
          return null;
      }
    }
    i = at - 1;
  }
  return null;
}

// decoderCodec 返回这一帧应该用的 codec 字符串；不支持的编码，或 H.264 / HEVC 关键帧里找不到 SPS 时为 null。
export function decoderCodec(mime: string, key: Uint8Array): string | null {
  switch (mime) {
    case "video/h264":
      return h264Codec(key);
    case "video/av1":
      return AV1_CODEC;
    case "video/h265":
      return hevcCodec(key);
    default:
      return null;
  }
}

// RtpClock 把 32 位 RTP 时间戳展开成从 0 开始的单调值（90 kHz 刻度），换成 VideoDecoder 用的微秒时间戳。
// 从 0 开始：以随机的 RTP 起点为基准时，换成微秒后十几个小时就超出安全整数。
export class RtpClock {
  private last: number | null = null;
  private base = 0;

  unwrap(rtp: number): number {
    if (this.last !== null) this.base += (rtp - this.last) | 0;
    this.last = rtp;
    return this.base;
  }

  // 展开后的值换成微秒。
  micros(rtp: number): number {
    return Math.round((this.unwrap(rtp) * 100) / 9);
  }
}
