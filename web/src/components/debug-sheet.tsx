// 调试面板：连接、网络与视频的实时指标，打开期间每秒刷新一次，可以复制成 JSON 贴进 issue。
import { Capability } from "@portal/proto/common";
import { Quality } from "@portal/proto/control";
import { PROTOCOL_MAJOR, PROTOCOL_MINOR } from "@portal/proto/protocol";
import { CopyIcon } from "lucide-react";
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { toast } from "sonner";
import { usePortal } from "@/components/portal-context";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet";
import { accessName, capabilityName } from "@/lib/i18n";
import { type PortalClient, WEB_VERSION } from "@/lib/portal/client";
import {
  type CandidateInfo,
  type StatsSummary,
  summarizeStats,
} from "@/lib/portal/debug";
import {
  type Desktop,
  type DesktopSnapshot,
  desktop,
} from "@/lib/portal/desktop";
import {
  type LatencySnapshot,
  latencyMeter,
  type Spread,
} from "@/lib/portal/latency";
import { m } from "@/paraglide/messages.js";
import { getLocale } from "@/paraglide/runtime.js";

const REFRESH_MS = 1000;

type Value = string | number | boolean | null | undefined;
type Row = [label: string, value: Value];

// 行名的翻译；没有列出的（RTT、NACK 等术语与专名）原样显示。复制出来的 JSON 一律用英文行名。
const ROW_LABELS: Record<string, () => string> = {
  Protocol: m.debug_row_protocol,
  Signaling: m.debug_row_signaling,
  Route: m.debug_row_route,
  Local: m.debug_row_local,
  Remote: m.debug_row_remote,
  Received: m.debug_row_received,
  Codec: m.debug_row_codec,
  Decoder: m.debug_row_decoder,
  "Power efficient": m.debug_row_power_efficient,
  Resolution: m.debug_row_resolution,
  FPS: m.debug_row_fps,
  Bitrate: m.debug_row_bitrate,
  "Frames decoded": m.debug_row_frames_decoded,
  "Frames dropped": m.debug_row_frames_dropped,
  "Key frames": m.debug_row_key_frames,
  "Packets received": m.debug_row_packets_received,
  "Packets lost": m.debug_row_packets_lost,
  Jitter: m.debug_row_jitter,
  "Jitter buffer": m.debug_row_jitter_buffer,
  "Decode time": m.debug_row_decode_time,
  Freezes: m.debug_row_freezes,
  "Freeze time": m.debug_row_freeze_time,
  "Capture → display": m.debug_row_capture_display,
  "Host queue": m.debug_row_host_queue,
  "Host encode": m.debug_row_host_encode,
  "Host → RTP": m.debug_row_host_rtp,
  "Clock RTT": m.debug_row_clock_rtt,
  Display: m.debug_row_display,
  Quality: m.debug_row_quality,
  "Codec preference": m.debug_row_codec_preference,
  "AV1 decode": m.debug_row_av1_decode,
  "HEVC decode": m.debug_row_hevc_decode,
  "HEVC Main10 decode": m.debug_row_hevc10_decode,
  "Jitter target": m.debug_row_jitter_target,
  "Receive path": m.debug_row_receive_path,
  "WebCodecs codec": m.debug_row_wc_codec,
  "WebCodecs decoded": m.debug_row_wc_decoded,
  "WebCodecs dropped": m.debug_row_wc_dropped,
  "WebCodecs errors": m.debug_row_wc_errors,
  "Keyframe requests": m.debug_row_keyframe_requests,
  "Last decode error": m.debug_row_last_decode_error,
};

function fmt(v: Value, digits = 0, unit = ""): string {
  if (v === undefined || v === null || v === "") return "—";
  if (typeof v === "boolean") return v ? "yes" : "no";
  if (typeof v === "string") return v;
  const n = new Intl.NumberFormat(getLocale(), {
    maximumFractionDigits: digits,
  }).format(v);
  return unit ? `${n} ${unit}` : n;
}

function mbps(bps: number | undefined): string {
  return bps === undefined ? "—" : fmt(bps / 1e6, 2, "Mbps");
}

function spreadText(s: Spread | null | undefined): string {
  if (!s) return "—";
  return `${fmt(s.p50, 1)} / ${fmt(s.p95, 1)} ms`;
}

function candidateText(c: CandidateInfo | undefined): string {
  if (!c?.type) return "—";
  const proto = [c.protocol, c.relayProtocol && `via ${c.relayProtocol}`]
    .filter(Boolean)
    .join(" ");
  return proto ? `${c.type} (${proto})` : c.type;
}

function Section({
  title,
  rows,
  empty,
}: {
  title: string;
  rows: Row[] | null;
  empty?: string;
}) {
  return (
    <section className="flex flex-col gap-2">
      <h3 className="font-medium">{title}</h3>
      {rows ? (
        <dl className="grid grid-cols-[8rem_1fr] gap-x-4 gap-y-1 text-xs">
          {rows.map(([label, value]) => (
            <div key={label} className="contents">
              <dt className="text-muted-foreground">
                {ROW_LABELS[label]?.() ?? label}
              </dt>
              <dd className="font-mono break-all tabular-nums">{fmt(value)}</dd>
            </div>
          ))}
        </dl>
      ) : (
        <p className="text-xs text-muted-foreground">{empty}</p>
      )}
    </section>
  );
}

export function DebugSheet({
  open,
  onOpenChange,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent className="sm:max-w-md">
        <SheetHeader>
          <SheetTitle>{m.debug_title()}</SheetTitle>
        </SheetHeader>
        <DebugContent />
      </SheetContent>
    </Sheet>
  );
}

const noSubscribe = () => () => {};

// 面板内容只在打开期间挂载。
function DebugContent() {
  const { portalId, client, state } = usePortal();
  // 没开放 Desktop 时不创建它的状态（会探测编解码能力、监听 HDR 屏幕）。
  const store = state.capabilities.includes(Capability.DESKTOP)
    ? desktop(client)
    : null;
  const snap = useSyncExternalStore(
    store?.subscribe ?? noSubscribe,
    () => store?.getSnapshot() ?? null,
  );
  const [summary, setSummary] = useState<StatsSummary | null>(null);
  const [info, setInfo] = useState(() => client.debugInfo());
  const prev = useRef<RTCStatsReport | undefined>(undefined);
  const [latency, setLatency] = useState<LatencySnapshot | null>(null);

  useEffect(() => {
    let alive = true;
    const meter = latencyMeter(client);
    meter.start();
    const read = async () => {
      const [report] = await Promise.all([client.stats(), meter.poll()]);
      if (!alive) return;
      setInfo(client.debugInfo());
      setSummary(
        report
          ? summarizeStats(
              report,
              prev.current,
              client.getAuxReceiver()?.track.id,
              client.getVideoMid(),
            )
          : null,
      );
      setLatency(meter.snapshot());
      prev.current = report ?? undefined;
    };
    // 一次读完再排下一次：getStats / 延迟测量可能超过刷新间隔，重叠时旧结果会盖掉 prev。
    let timer: ReturnType<typeof setTimeout> | undefined;
    const loop = () =>
      void read()
        .catch(() => {})
        .finally(() => {
          if (alive) timer = setTimeout(loop, REFRESH_MS);
        });
    loop();
    return () => {
      alive = false;
      clearTimeout(timer);
      meter.stop();
      prev.current = undefined;
    };
  }, [client]);

  const net = summary?.network;
  const video = summary?.video;

  const connection: Row[] = [
    ["Portal", portalId],
    ["Controller", info.controllerId],
    ["Web", WEB_VERSION],
    ["Host", state.hostVersion],
    ["Host OS", state.hostOs],
    ["Protocol", `${PROTOCOL_MAJOR}.${PROTOCOL_MINOR}`],
    ["Access", accessName(state.access)],
    ["Capabilities", state.capabilities.map(capabilityName).join(", ")],
    ["RTC", state.rtc],
    ["PeerConnection", info.connectionState],
    ["ICE", info.iceConnectionState],
    ["Signaling", info.signaling],
  ];
  const network: Row[] | null = net
    ? [
        ["Route", state.route],
        ["Local", candidateText(net.local)],
        ["Remote", candidateText(net.remote)],
        ["RTT", fmt(net.rttMs, 1, "ms")],
        [
          "Received",
          fmt(net.bytesReceived && net.bytesReceived / 1e6, 1, "MB"),
        ],
      ]
    : null;
  const videoRows: Row[] | null = video
    ? [
        ["Codec", video.mimeType],
        ["Payload type", video.payloadType],
        ["fmtp", video.sdpFmtpLine],
        ["Decoder", video.decoderImplementation],
        ["Power efficient", video.powerEfficientDecoder],
        [
          "Resolution",
          video.width && video.height
            ? `${video.width}×${video.height}`
            : undefined,
        ],
        ["FPS", fmt(video.fps, 1)],
        ["Bitrate", mbps(video.bitrate)],
        ["Frames decoded", video.framesDecoded],
        ["Frames dropped", video.framesDropped],
        ["Key frames", video.keyFramesDecoded],
        ["Packets received", video.packetsReceived],
        ["Packets lost", video.packetsLost],
        ["Jitter", fmt(video.jitterMs, 1, "ms")],
        ["Jitter buffer", fmt(video.jitterBufferDelayMs, 1, "ms")],
        ["Decode time", fmt(video.decodeTimeMs, 2, "ms")],
        ["NACK", video.nackCount],
        ["PLI", video.pliCount],
        ["FIR", video.firCount],
        ["Freezes", video.freezeCount],
        ["Freeze time", fmt(video.totalFreezesDuration, 1, "s")],
      ]
    : null;
  // 采集到显示：p50 / p95，不含 Host 采集前的合成延迟与显示器的扫描延迟。
  const latencyRows: Row[] = [
    [
      "Capture → display",
      latency?.rtpTimestamp === false
        ? "unsupported"
        : spreadText(latency?.latency),
    ],
    ["Host queue", spreadText(latency?.host?.queue)],
    ["Host encode", spreadText(latency?.host?.encode)],
    ["Host → RTP", spreadText(latency?.host?.send)],
    ["Clock RTT", fmt(latency?.clockRttMs, 1, "ms")],
  ];
  const desktopRows = store && snap ? desktopInfo(store, snap, info) : null;

  const copy = async () => {
    const data = {
      time: new Date().toISOString(),
      userAgent: navigator.userAgent,
      connection: Object.fromEntries(connection),
      network: net ?? null,
      video: video ?? null,
      desktop: desktopRows && Object.fromEntries(desktopRows),
      latency: latency ?? null,
    };
    try {
      await navigator.clipboard.writeText(JSON.stringify(data, null, 2));
      toast.success(m.debug_copied());
    } catch {
      toast.error(m.debug_copy_failed());
    }
  };

  return (
    <>
      <div className="flex min-h-0 flex-1 flex-col gap-6 overflow-y-auto px-6">
        <Section title={m.debug_connection()} rows={connection} />
        <Section
          title={m.debug_network()}
          rows={network}
          empty={m.debug_no_network()}
        />
        <Section
          title={m.debug_video()}
          rows={videoRows}
          empty={m.debug_no_video()}
        />
        {snap?.loaded && (
          <>
            <Section title={m.debug_desktop()} rows={desktopRows} />
            <Section title={m.debug_latency()} rows={latencyRows} />
          </>
        )}
      </div>
      <SheetFooter>
        <Button variant="outline" onClick={() => void copy()}>
          <CopyIcon />
          {m.debug_copy()}
        </Button>
      </SheetFooter>
    </>
  );
}

function desktopInfo(
  store: Desktop,
  snap: DesktopSnapshot,
  info: ReturnType<PortalClient["debugInfo"]>,
): Row[] {
  const display = snap.displays.find((d) => d.id === snap.displayId);
  const desktopRows: Row[] = [
    [
      "Display",
      display
        ? `${display.name} (${display.width}×${display.height})`
        : snap.displayId,
    ],
    ["Quality", Quality[snap.quality]],
    ["Codec preference", snap.codecPreference],
    ["AV1 decode", snap.av1],
    ["HEVC decode", snap.hevcSdr],
    ["HEVC Main10 decode", snap.hevc],
    [
      "Jitter target",
      info.jitterBufferTarget === null
        ? "default"
        : typeof info.jitterBufferTarget === "number"
          ? fmt(info.jitterBufferTarget, 0, "ms")
          : info.jitterBufferTarget,
    ],
    ["Playout-delay", info.playoutDelay],
    ["Receive path", snap.receive.webcodecs ? "webcodecs" : "video"],
    // 开过路径 B 又关掉的连接一直挂着原样写回的 transform，测路径 A 的延迟时要刷新页面换成 none。
    ["Transform", store.webcodecsReceiver.transformState()],
    [
      "WebCodecs",
      snap.webcodecs === null
        ? undefined
        : !snap.webcodecs
          ? "unsupported"
          : snap.webcodecsHost
            ? "available"
            : "host unsupported",
    ],
  ];
  // 接收路径 B 的解码统计（随面板每秒刷新）；没有走这条路径时不显示。
  const wc = store.webcodecsReceiver.getStats();
  if (snap.receive.webcodecs) {
    desktopRows.push(
      ["WebCodecs codec", wc.codec ?? undefined],
      ["WebCodecs decoded", wc.decoded],
      ["WebCodecs dropped", wc.dropped],
      ["WebCodecs errors", wc.errors],
      ["Keyframe requests", wc.keyframeRequests],
      ["Last decode error", wc.lastError ?? undefined],
    );
  }

  return desktopRows;
}
