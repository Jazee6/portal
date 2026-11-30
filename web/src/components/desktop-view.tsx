import { AccessLevel } from "@portal/proto/common";
import type { Display } from "@portal/proto/control";
import { MaximizeIcon, MinimizeIcon, MonitorIcon } from "lucide-react";
import {
  type RefObject,
  useEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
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
import {
  desktopInput,
  mouseButton,
  videoPoint,
  wheelPixels,
} from "@/lib/portal/input";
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
  const input = desktopInput(client);
  const inputOn = useSyncExternalStore(input.subscribe, input.getEnabled);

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

  // 全屏且能输入时用 Keyboard Lock 捕获系统快捷键（仅 Chromium）；按住 Esc 退出全屏。
  useEffect(() => {
    const kb = keyboard();
    if (!fullscreen || !inputOn || !kb?.lock) return;
    kb.lock().catch(() => {});
    return () => kb.unlock?.();
  }, [fullscreen, inputOn]);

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
        {inputOn && playing && <InputSurface videoRef={videoRef} />}
        {(!playing || state.rtc !== "connected") && (
          <Skeleton className="absolute inset-0 rounded-none" />
        )}
      </div>
    </div>
  );
}

interface KeyboardLock {
  lock?: (codes?: string[]) => Promise<void>;
  unlock?: () => void;
}

function keyboard(): KeyboardLock | undefined {
  return (navigator as Navigator & { keyboard?: KeyboardLock }).keyboard;
}

// 作为 Driver 时覆盖在画面上，采集键鼠。键盘事件由隐藏的 textarea 接收，这样输入法可以组合，组合结果作为文本发送。
function InputSurface({
  videoRef,
}: {
  videoRef: RefObject<HTMLVideoElement | null>;
}) {
  const { client } = usePortal();
  const input = desktopInput(client);
  const surfaceRef = useRef<HTMLDivElement>(null);
  const textRef = useRef<HTMLTextAreaElement>(null);

  const point = (e: { clientX: number; clientY: number }, clamp = false) => {
    const v = videoRef.current;
    if (!v) return null;
    return videoPoint(
      v.getBoundingClientRect(),
      v.videoWidth,
      v.videoHeight,
      e.clientX,
      e.clientY,
      clamp,
    );
  };

  useEffect(() => {
    const el = surfaceRef.current;
    if (!el) return;
    // React 的 onWheel 是 passive 的，不能阻止页面滚动。
    const onWheel = (e: WheelEvent) => {
      const v = videoRef.current;
      const p =
        v &&
        videoPoint(
          v.getBoundingClientRect(),
          v.videoWidth,
          v.videoHeight,
          e.clientX,
          e.clientY,
        );
      if (!p) return;
      e.preventDefault();
      const d = wheelPixels(e);
      input.wheel(p.x, p.y, d.dx, d.dy);
    };
    const release = () => input.releaseAll();
    const onVisibility = () => {
      if (document.hidden) release();
    };
    el.addEventListener("wheel", onWheel, { passive: false });
    window.addEventListener("blur", release);
    document.addEventListener("visibilitychange", onVisibility);
    textRef.current?.focus({ preventScroll: true });
    return () => {
      el.removeEventListener("wheel", onWheel);
      window.removeEventListener("blur", release);
      document.removeEventListener("visibilitychange", onVisibility);
      release();
    };
  }, [input, videoRef]);

  const onPointerDown = (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.pointerType === "touch") return;
    const p = point(e);
    const b = mouseButton(e.button);
    if (!p || b === null) return;
    e.preventDefault();
    textRef.current?.focus({ preventScroll: true });
    e.currentTarget.setPointerCapture(e.pointerId);
    input.button(b, true, p.x, p.y);
  };
  const onPointerUp = (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.pointerType === "touch") return;
    const p = point(e, true);
    const b = mouseButton(e.button);
    if (p && b !== null) input.button(b, false, p.x, p.y);
  };
  const onPointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.pointerType === "touch") return;
    // 按住按键拖到画面外时收到边缘，松开前不会丢失拖动。
    const p = point(e, e.buttons !== 0);
    if (p) input.move(p.x, p.y);
  };

  const onKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    // 输入法组合中的按键交给输入法。
    if (e.nativeEvent.isComposing || e.keyCode === 229) return;
    e.preventDefault();
    input.key(e.code, true, e.repeat);
  };
  const onKeyUp = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.nativeEvent.isComposing) return;
    e.preventDefault();
    input.key(e.code, false);
  };

  return (
    <div
      ref={surfaceRef}
      className="absolute inset-0 cursor-default touch-none select-none"
      onPointerDown={onPointerDown}
      onPointerUp={onPointerUp}
      onPointerCancel={onPointerUp}
      onPointerMove={onPointerMove}
      onMouseDown={(e) => e.preventDefault()}
      onContextMenu={(e) => e.preventDefault()}
    >
      <textarea
        ref={textRef}
        aria-hidden
        tabIndex={-1}
        autoCapitalize="off"
        autoComplete="off"
        autoCorrect="off"
        spellCheck={false}
        className="pointer-events-none absolute top-0 left-0 size-px resize-none opacity-0"
        onKeyDown={onKeyDown}
        onKeyUp={onKeyUp}
        onCompositionEnd={(e) => {
          input.text(e.data);
          e.currentTarget.value = "";
        }}
        onInput={(e) => {
          if (!(e.nativeEvent as InputEvent).isComposing)
            e.currentTarget.value = "";
        }}
        onBlur={() => input.releaseAll()}
      />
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
        {driver.inputUnavailable ? (
          <Badge variant="destructive">{m.desktop_input_unavailable()}</Badge>
        ) : (
          <Badge>{m.desktop_you_control()}</Badge>
        )}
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
