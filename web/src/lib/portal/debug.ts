import { isMainVideo } from "./codecs";
// 调试信息：从 RTCPeerConnection.getStats() 汇总连接与视频的关键指标。
// 码率与帧率要两次采样做差；各浏览器提供的字段不同，缺的字段为 undefined。
// 不含 IP 地址与任何凭据，可以直接复制进 issue。

export interface CandidateInfo {
  type?: string; // host / srflx / prflx / relay
  protocol?: string; // udp / tcp
  relayProtocol?: string;
}

export interface NetworkStats {
  local?: CandidateInfo;
  remote?: CandidateInfo;
  rttMs?: number;
  bytesReceived?: number;
}

export interface VideoStats {
  mimeType?: string;
  payloadType?: number;
  sdpFmtpLine?: string;
  decoderImplementation?: string;
  powerEfficientDecoder?: boolean;
  width?: number;
  height?: number;
  fps?: number;
  bitrate?: number; // bit/s
  framesDecoded?: number;
  framesDropped?: number;
  keyFramesDecoded?: number;
  packetsReceived?: number;
  packetsLost?: number;
  jitterMs?: number;
  nackCount?: number;
  pliCount?: number;
  firCount?: number;
  freezeCount?: number;
  totalFreezesDuration?: number; // 秒
  jitterBufferDelayMs?: number; // 最近一个采样间隔内平均每帧
  decodeTimeMs?: number; // 同上
}

export interface StatsSummary {
  network: NetworkStats | null;
  video: VideoStats | null;
}

type Stat = Record<string, unknown>;

function num(s: Stat | undefined, key: string): number | undefined {
  const v = s?.[key];
  return typeof v === "number" && Number.isFinite(v) ? v : undefined;
}

function str(s: Stat | undefined, key: string): string | undefined {
  const v = s?.[key];
  return typeof v === "string" && v !== "" ? v : undefined;
}

function bool(s: Stat | undefined, key: string): boolean | undefined {
  const v = s?.[key];
  return typeof v === "boolean" ? v : undefined;
}

function get(report: RTCStatsReport, id: unknown): Stat | undefined {
  return typeof id === "string"
    ? (report.get(id) as Stat | undefined)
    : undefined;
}

function candidate(s: Stat | undefined): CandidateInfo | undefined {
  if (!s) return undefined;
  return {
    type: str(s, "candidateType"),
    protocol: str(s, "protocol"),
    relayProtocol: str(s, "relayProtocol"),
  };
}

// 每秒的增量；任一采样缺失、计数器回退（换了 PeerConnection）时为 undefined。
function rate(
  cur: Stat,
  prev: Stat | undefined,
  key: string,
  scale = 1,
): number | undefined {
  const a = num(cur, key);
  const b = num(prev, key);
  const t1 = num(cur, "timestamp");
  const t0 = num(prev, "timestamp");
  if (
    a === undefined ||
    b === undefined ||
    t1 === undefined ||
    t0 === undefined
  )
    return undefined;
  if (t1 <= t0 || a < b) return undefined;
  return ((a - b) * scale * 1000) / (t1 - t0);
}

// 两次采样之间的平均（总量的增量除以次数的增量）；没有上一次采样时用全程平均，期间没有新的帧时为 undefined。
function average(
  cur: Stat,
  prev: Stat | undefined,
  total: string,
  count: string,
  scale = 1000,
): number | undefined {
  const t = num(cur, total);
  const n = num(cur, count);
  if (t === undefined || n === undefined) return undefined;
  const dt = t - (num(prev, total) ?? 0);
  const dn = n - (num(prev, count) ?? 0);
  return dn > 0 && dt >= 0 ? (dt / dn) * scale : undefined;
}

function selectedPair(report: RTCStatsReport): Stat | undefined {
  let pair: Stat | undefined;
  report.forEach((s: Stat) => {
    if (s.type === "transport" && !pair)
      pair = get(report, s.selectedCandidatePairId);
  });
  if (pair) return pair;
  // Firefox 没有 transport.selectedCandidatePairId。
  // ICE Restart 后旧的 nominated 对可能排在前面：先找 selected。
  report.forEach((s: Stat) => {
    if (s.type === "candidate-pair" && s.selected) pair ??= s;
  });
  report.forEach((s: Stat) => {
    if (s.type === "candidate-pair" && s.nominated && s.state === "succeeded")
      pair ??= s;
  });
  return pair;
}

// skipTrack 是色度辅助轨的 track id：它的 inbound-rtp 不算（画面统计只看主视频轨）。
function inboundVideo(
  report: RTCStatsReport | undefined,
  skipTrack?: string,
  mainMid?: string | null,
): Stat | undefined {
  let found: Stat | undefined;
  report?.forEach((s: Stat) => {
    if (!found && isMainVideo(s, skipTrack, mainMid)) found = s;
  });
  return found;
}

export function summarizeStats(
  report: RTCStatsReport,
  prev?: RTCStatsReport,
  skipTrack?: string,
  mainMid?: string | null,
): StatsSummary {
  const pair = selectedPair(report);
  const network: NetworkStats | null = pair
    ? {
        local: candidate(get(report, pair.localCandidateId)),
        remote: candidate(get(report, pair.remoteCandidateId)),
        rttMs: ms(num(pair, "currentRoundTripTime")),
        bytesReceived: num(pair, "bytesReceived"),
      }
    : null;

  const v = inboundVideo(report, skipTrack, mainMid);
  if (!v) return { network, video: null };
  const before = inboundVideo(prev, skipTrack, mainMid);
  const p = before && before.id === v.id ? before : undefined;
  const codec = get(report, v.codecId);
  const video: VideoStats = {
    mimeType: str(codec, "mimeType"),
    payloadType: num(codec, "payloadType"),
    sdpFmtpLine: str(codec, "sdpFmtpLine"),
    decoderImplementation: str(v, "decoderImplementation"),
    powerEfficientDecoder: bool(v, "powerEfficientDecoder"),
    width: num(v, "frameWidth"),
    height: num(v, "frameHeight"),
    fps: num(v, "framesPerSecond") ?? rate(v, p, "framesDecoded"),
    bitrate: rate(v, p, "bytesReceived", 8),
    framesDecoded: num(v, "framesDecoded"),
    framesDropped: num(v, "framesDropped"),
    keyFramesDecoded: num(v, "keyFramesDecoded"),
    packetsReceived: num(v, "packetsReceived"),
    packetsLost: num(v, "packetsLost"),
    jitterMs: ms(num(v, "jitter")),
    nackCount: num(v, "nackCount"),
    pliCount: num(v, "pliCount"),
    firCount: num(v, "firCount"),
    freezeCount: num(v, "freezeCount"),
    totalFreezesDuration: num(v, "totalFreezesDuration"),
    jitterBufferDelayMs: average(
      v,
      p,
      "jitterBufferDelay",
      "jitterBufferEmittedCount",
    ),
    decodeTimeMs: average(v, p, "totalDecodeTime", "framesDecoded"),
  };
  return { network, video };
}

function ms(seconds: number | undefined): number | undefined {
  return seconds === undefined ? undefined : seconds * 1000;
}
