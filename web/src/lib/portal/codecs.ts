// 视频编码：AV1 只在两端都有硬件编解码时使用（见 ADR-0008）。网页在进入时查一次能否硬件解码 AV1，
// 连同每个 Controller 自己的偏好（自动 / 仅 H.264）用 SetVideoCodecs 上报，由 Host 决定整路用哪种编码。
import { VideoCodec } from "@portal/proto/control";

export type CodecPreference = "auto" | "h264";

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

// 除 H.264 之外上报的编码。
export function reportedCodecs(
  preference: CodecPreference,
  av1: boolean,
): VideoCodec[] {
  return preference === "auto" && av1 ? [VideoCodec.AV1] : [];
}

// 正在接收的视频编码（MIME 类型，如 "video/AV1"），没有视频时为 null。
// skipTrack 是色度辅助轨的 track id：它的 inbound-rtp 不算。
export function inboundVideoCodec(
  stats: RTCStatsReport,
  skipTrack?: string,
): string | null {
  let codecId: string | undefined;
  stats.forEach((s) => {
    if (
      s.type === "inbound-rtp" &&
      s.kind === "video" &&
      s.codecId &&
      (skipTrack === undefined || s.trackIdentifier !== skipTrack)
    ) {
      codecId = s.codecId;
    }
  });
  const codec = codecId ? stats.get(codecId) : undefined;
  return typeof codec?.mimeType === "string" ? codec.mimeType : null;
}

// 编码的显示名称。
export function codecLabel(mime: string): string {
  const name = mime.replace(/^video\//i, "");
  return name.toUpperCase() === "H264" ? "H.264" : name.toUpperCase();
}
