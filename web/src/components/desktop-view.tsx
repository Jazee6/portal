import { AccessLevel } from "@portal/proto/common";
import type { Display } from "@portal/proto/control";
import { MaximizeIcon, MinimizeIcon, MonitorIcon } from "lucide-react";
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { toast } from "sonner";
import { usePortal } from "@/components/portal-context";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/ui/spinner";
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import { desktop } from "@/lib/portal/desktop";
import { m } from "@/paraglide/messages.js";

function displayLabel(d: Display): string {
  return m.desktop_display_item({
    name: d.name,
    width: d.width,
    height: d.height,
  });
}

export function DesktopView() {
  const { client, state } = usePortal();
  const store = desktop(client);
  const snap = useSyncExternalStore(store.subscribe, store.getSnapshot);
  const stream = useSyncExternalStore(client.onVideo, client.getVideo);
  const containerRef = useRef<HTMLDivElement>(null);
  const videoRef = useRef<HTMLVideoElement>(null);
  // 当前画面（视频轨 + 显示器）已出第一帧：切换显示器或续连后重新等待。
  const [played, setPlayed] = useState<{
    stream: MediaStream | null;
    displayId: string;
  } | null>(null);
  const playing =
    played?.stream === stream && played.displayId === snap.displayId;
  const onFrame = () => setPlayed({ stream, displayId: snap.displayId });
  const [fullscreen, setFullscreen] = useState(false);

  // 视图打开期间才观看。
  useEffect(() => store.start(), [store]);

  useEffect(() => {
    const v = videoRef.current;
    if (!v) return;
    v.srcObject = stream;
  }, [stream]);

  useEffect(() => {
    const onChange = () =>
      setFullscreen(document.fullscreenElement === containerRef.current);
    document.addEventListener("fullscreenchange", onChange);
    return () => document.removeEventListener("fullscreenchange", onChange);
  }, []);

  const toggleFullscreen = () => {
    if (document.fullscreenElement) void document.exitFullscreen();
    else void containerRef.current?.requestFullscreen();
  };

  const empty = snap.unsupported
    ? {
        title: m.desktop_unsupported(),
        description: m.desktop_unsupported_description(),
      }
    : snap.loaded && snap.displays.length === 0
      ? {
          title: m.desktop_no_display(),
          description: m.desktop_no_display_description(),
        }
      : null;
  if (empty) {
    return (
      <div className="flex flex-1 items-center justify-center p-6">
        <Empty>
          <EmptyHeader>
            <EmptyMedia variant="icon">
              <MonitorIcon />
            </EmptyMedia>
            <EmptyTitle>{empty.title}</EmptyTitle>
            <EmptyDescription>{empty.description}</EmptyDescription>
          </EmptyHeader>
        </Empty>
      </div>
    );
  }

  const current = snap.displays.find((d) => d.id === snap.displayId);

  return (
    <div className="flex flex-1 flex-col">
      <div className="flex h-12 shrink-0 items-center gap-2 border-b px-3">
        {snap.displays.length > 1 && current && (
          <DropdownMenu>
            <DropdownMenuTrigger
              render={<Button variant="outline" size="sm" />}
            >
              <MonitorIcon />
              {displayLabel(current)}
            </DropdownMenuTrigger>
            <DropdownMenuContent align="start">
              <DropdownMenuRadioGroup
                value={snap.displayId}
                onValueChange={(v) => store.select(v as string)}
              >
                {snap.displays.map((d) => (
                  <DropdownMenuRadioItem key={d.id} value={d.id}>
                    {displayLabel(d)}
                  </DropdownMenuRadioItem>
                ))}
              </DropdownMenuRadioGroup>
            </DropdownMenuContent>
          </DropdownMenu>
        )}
        <div className="ml-auto flex items-center gap-2">
          <DriverControls requested={snap.requested} />
          <Tooltip>
            <TooltipTrigger
              render={
                <Button
                  variant="ghost"
                  size="icon"
                  aria-label={
                    fullscreen
                      ? m.desktop_exit_fullscreen()
                      : m.desktop_fullscreen()
                  }
                  onClick={toggleFullscreen}
                />
              }
            >
              {fullscreen ? <MinimizeIcon /> : <MaximizeIcon />}
            </TooltipTrigger>
            <TooltipContent>
              {fullscreen
                ? m.desktop_exit_fullscreen()
                : m.desktop_fullscreen()}
            </TooltipContent>
          </Tooltip>
        </div>
      </div>
      <div
        ref={containerRef}
        className="relative flex min-h-0 flex-1 items-center justify-center bg-black"
      >
        <video
          ref={videoRef}
          autoPlay
          muted
          playsInline
          className="size-full object-contain"
          onPlaying={onFrame}
          onResize={onFrame}
        />
        {(!playing || state.rtc !== "connected") && (
          <Skeleton className="absolute inset-0 rounded-none" />
        )}
      </div>
    </div>
  );
}

// 输入权：申请、让出与当前 Driver。
function DriverControls({ requested }: { requested: boolean }) {
  const { client, state } = usePortal();
  const store = desktop(client);
  const [busy, setBusy] = useState(false);
  const driver = state.driver;

  if (state.access !== AccessLevel.FULL) {
    return <Badge variant="secondary">{m.desktop_view_only()}</Badge>;
  }
  if (!driver || state.rtc !== "connected") return null;

  const run = async (f: () => Promise<void>) => {
    setBusy(true);
    try {
      await f();
    } catch {
      toast.error(m.desktop_request_failed());
    } finally {
      setBusy(false);
    }
  };

  if (driver.you) {
    return (
      <>
        <Badge>{m.desktop_you_control()}</Badge>
        <Button
          variant="ghost"
          size="sm"
          disabled={busy}
          onClick={() => run(() => store.releaseDriver())}
        >
          {busy && <Spinner />}
          {m.desktop_release()}
        </Button>
      </>
    );
  }

  let status: string | null = null;
  if (driver.hostLocked) status = m.desktop_host_locked();
  else if (driver.hasDriver)
    status = m.desktop_controlled_by({ name: driver.name });
  const free = !driver.hasDriver && !driver.hostLocked;
  return (
    <>
      {status && <Badge variant="outline">{status}</Badge>}
      <Button
        variant={free ? "default" : "outline"}
        size="sm"
        disabled={busy || requested}
        onClick={() => run(() => store.requestDriver())}
      >
        {busy && <Spinner />}
        {requested
          ? m.desktop_requested()
          : free
            ? m.desktop_take_control()
            : m.desktop_request_control()}
      </Button>
    </>
  );
}

// 作为 Driver 时，别人的申请以 Toast 提示，可以直接交出。挂在工作区上，其他视图中也能收到。
export function DriverRequestToasts() {
  const { client, state } = usePortal();
  const store = desktop(client);
  const you = state.driver?.you ?? false;
  useEffect(() => {
    if (!you) return;
    return store.onDriverRequested((r) => {
      toast.info(m.desktop_driver_request({ name: r.displayName }), {
        id: `driver-request-${r.controllerId}`,
        duration: 15_000,
        action: {
          label: m.desktop_give(),
          onClick: () => {
            store
              .releaseDriver(r.controllerId)
              .catch(() => toast.error(m.desktop_request_failed()));
          },
        },
      });
    });
  }, [store, you]);
  return null;
}
