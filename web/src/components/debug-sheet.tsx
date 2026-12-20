// 调试面板：连接、网络与视频的实时指标，打开期间每秒刷新一次，可以复制成 JSON 贴进 issue。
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
import { WEB_VERSION } from "@/lib/portal/client";
import {
  type CandidateInfo,
  type StatsSummary,
  summarizeStats,
} from "@/lib/portal/debug";
import { desktop } from "@/lib/portal/desktop";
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
              <dt className="text-muted-foreground">{label}</dt>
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
  const { portalId, client, state } = usePortal();
  const store = desktop(client);
  const snap = useSyncExternalStore(store.subscribe, store.getSnapshot);
  const [summary, setSummary] = useState<StatsSummary | null>(null);
  const [info, setInfo] = useState(() => client.debugInfo());
  const prev = useRef<RTCStatsReport | undefined>(undefined);
  const [latency, setLatency] = useState<LatencySnapshot | null>(null);

  useEffect(() => {
    if (!open) return;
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
  }, [open, client]);

  const display = snap.displays.find((d) => d.id === snap.displayId);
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

  const copy = async () => {
    const data = {
      time: new Date().toISOString(),
      userAgent: navigator.userAgent,
      connection: Object.fromEntries(connection),
      network: net ?? null,
      video: video ?? null,
      desktop: Object.fromEntries(desktopRows),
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
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent className="sm:max-w-md">
        <SheetHeader>
          <SheetTitle>{m.debug_title()}</SheetTitle>
        </SheetHeader>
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
          {snap.loaded && (
            <Section title={m.debug_desktop()} rows={desktopRows} />
          )}
          {snap.loaded && (
            <Section title={m.debug_latency()} rows={latencyRows} />
          )}
        </div>
        <SheetFooter>
          <Button variant="outline" onClick={() => void copy()}>
            <CopyIcon />
            {m.debug_copy()}
          </Button>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
