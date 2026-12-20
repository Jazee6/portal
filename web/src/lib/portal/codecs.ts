// 视频编码：AV1 与 SDR 的 HEVC 只在两端都有硬件编解码时使用（见 ADR-0008、ADR-0012）。网页在进入时查一次能否硬件解码，
// 连同每个 Controller 自己的偏好（自动 / AV1 优先 / HEVC 优先 / 仅 H.264）用 SetVideoCodecs 上报，由 Host 决定整路用哪种编码：
// “X 优先”只调整顺序，而且只有 Driver 的偏好起作用；“仅 H.264”什么都不上报（也就不会收到 HDR）。
import { VideoCodec } from "@portal/proto/control";

export type CodecPreference = "auto" | "av1" | "hevc" | "h264";

// Portal 可能发送的最大帧：原生档按 H.264 Level 5.2 封顶，最高 20 Mbps。
const AV1_QUERY: MediaDecodingConfiguration = {
  type: "webrtc",
  video: {
    contentType: "video/AV1",
    width: 4096,
    height: 2304,
    framerate: 60,
    bitrate: 20_000_000,
  },
};

// HEVC Main10：webrtc 类型的查询不认 transferFunction 与 colorGamut（Chrome 159 报配置无效），
// 所以另用 media-source 类型确认能硬件解码 Main10 PQ。
const HEVC_QUERIES: MediaDecodingConfiguration[] = [
  { type: "webrtc", video: { ...AV1_QUERY.video!, contentType: "video/H265" } },
  {
    type: "media-source",
    video: {
      ...AV1_QUERY.video!,
      contentType: 'video/mp4; codecs="hvc1.2.4.L153.B0"',
      transferFunction: "pq",
      colorGamut: "rec2020",
    },
  },
];

// SDR 的 HEVC Main：webrtc 类型的查询不带 profile，所以另用 media-source 类型确认能硬件解码 Main（8 bit）。
const HEVC_MAIN_QUERIES: MediaDecodingConfiguration[] = [
  HEVC_QUERIES[0],
  {
    type: "media-source",
    video: {
      ...AV1_QUERY.video!,
      contentType: 'video/mp4; codecs="hvc1.1.6.L153.B0"',
    },
  },
];

// 几个查询的 supported 与 powerEfficient 都为真才算；查询不到或报错时按不支持处理。
async function allEfficient(
  mc: MediaCapabilities | undefined,
  queries: MediaDecodingConfiguration[],
): Promise<boolean> {
  if (!mc?.decodingInfo) return false;
  try {
    const rs = await Promise.all(queries.map((q) => mc.decodingInfo(q)));
    return rs.every((r) => r.supported && r.powerEfficient);
  } catch {
    return false;
  }
}

// 能否硬件解码 HEVC Main10 PQ（HDR，见 ADR-0010）。
export function hevcHdrSupported(
  mc: MediaCapabilities | undefined = globalThis.navigator?.mediaCapabilities,
): Promise<boolean> {
  return allEfficient(mc, HEVC_QUERIES);
}

// 能否硬件解码 SDR 的 HEVC Main（见 ADR-0012），与屏幕能否显示 HDR 无关。
export function hevcSupported(
  mc: MediaCapabilities | undefined = globalThis.navigator?.mediaCapabilities,
): Promise<boolean> {
  return allEfficient(mc, HEVC_MAIN_QUERIES);
}

// 能否硬件解码 AV1：supported 与 powerEfficient 都为真才算。查询不到时按不支持处理。
export async function av1Supported(
  mc: MediaCapabilities | undefined = globalThis.navigator?.mediaCapabilities,
): Promise<boolean> {
  if (!mc?.decodingInfo) return false;
  try {
    const r = await mc.decodingInfo(AV1_QUERY);
    return r.supported && r.powerEfficient;
  } catch {
    return false;
  }
}

// 本机能硬件解码（并且适合接收）的编码：hevcHdr 已考虑屏幕能否显示 HDR。
export interface DecodeCaps {
  av1: boolean;
  hevc: boolean;
  hevcHdr: boolean;
}

// SetVideoCodecs 的内容：除 H.264 之外上报的编码与偏好。
export function reportedCodecs(
  preference: CodecPreference,
  caps: DecodeCaps,
): { codecs: VideoCodec[]; preferred: VideoCodec } {
  if (preference === "h264")
    return { codecs: [], preferred: VideoCodec.UNSPECIFIED };
  const codecs: VideoCodec[] = [];
  if (caps.av1) codecs.push(VideoCodec.AV1);
  if (caps.hevc) codecs.push(VideoCodec.H265_MAIN);
  if (caps.hevcHdr) codecs.push(VideoCodec.H265_MAIN10);
  const preferred =
    preference === "av1"
      ? VideoCodec.AV1
      : preference === "hevc"
        ? VideoCodec.H265_MAIN
        : VideoCodec.UNSPECIFIED;
  return { codecs, preferred };
}

// isMainVideo 判断一条 inbound-rtp 是不是主视频轨（不是 4:4:4 的色度辅助轨）。
// 优先按主视频段的 mid 比；Firefox 的 inbound-rtp 常常没有 trackIdentifier，按它排除辅助轨会失效。
export function isMainVideo(
  s: Record<string, unknown>,
  skipTrack?: string,
  mainMid?: string | null,
): boolean {
  if (s.type !== "inbound-rtp" || s.kind !== "video") return false;
  if (mainMid && s.mid !== undefined) return s.mid === mainMid;
  if (skipTrack !== undefined && s.trackIdentifier !== undefined)
    return s.trackIdentifier !== skipTrack;
  return true;
}

// 正在接收的视频编码（MIME 类型，如 "video/AV1"），没有视频时为 null。
// skipTrack 是色度辅助轨的 track id，mainMid 是主视频段的 mid：辅助轨的 inbound-rtp 不算。
export function inboundVideoCodec(
  stats: RTCStatsReport,
  skipTrack?: string,
  mainMid?: string | null,
): string | null {
  let codecId: string | undefined;
  // 认不出是哪条轨时取第一条（主视频段在前）。
  stats.forEach((s) => {
    if (!codecId && s.codecId && isMainVideo(s, skipTrack, mainMid))
      codecId = s.codecId;
  });
  const codec = codecId ? stats.get(codecId) : undefined;
  return typeof codec?.mimeType === "string" ? codec.mimeType : null;
}

// 编码的显示名称。
export function codecLabel(mime: string): string {
  const name = mime.replace(/^video\//i, "");
  switch (name.toUpperCase()) {
    case "H264":
      return "H.264";
    case "H265":
      return "HEVC";
    default:
      return name.toUpperCase();
  }
}
