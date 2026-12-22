import { AccessLevel } from "@portal/proto/common";
import {
  type AudioBitRate,
  type Display,
  Quality,
} from "@portal/proto/control";
import { MouseButton } from "@portal/proto/input";
import {
  ClipboardIcon,
  EllipsisIcon,
  GaugeIcon,
  HandIcon,
  KeyboardIcon,
  CommandIcon,
  LockIcon,
  MaximizeIcon,
  MinimizeIcon,
  MonitorIcon,
  MousePointer2Icon,
  Volume2Icon,
  VolumeXIcon,
} from "lucide-react";
import {
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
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
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuShortcut,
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
import {
  clipFromDataTransfer,
  desktopClipboard,
  isMac,
  isPasteShortcut,
} from "@/lib/portal/clipboard";
import { StreamSettingsDialog } from "@/components/stream-settings-dialog";
import type { CodecPreference } from "@/lib/portal/codecs";
import { cssCursor, cursorScale, hostCursor } from "@/lib/portal/cursor";
import { desktop, presetCaps } from "@/lib/portal/desktop";
import {
  displayMode,
  type EncodeSettings,
  type PresetCaps,
  type ReceiveSettings,
  streamModes,
  type StreamMode,
} from "@/lib/portal/stream-mode";
import { latencyMeter } from "@/lib/portal/latency";
import {
  auxNewer,
  type Plane,
  readAux,
  readLuma,
} from "@/lib/portal/webcodecs/chroma";
import { GpuRenderer } from "@/lib/portal/webcodecs/renderer";
import {
  desktopInput,
  hostKeyCode,
  isMetaCode,
  mouseButton,
  videoPoint,
  videoToClient,
  wheelPixels,
} from "@/lib/portal/input";
import { type ButtonChange, MouseButtons } from "@/lib/portal/mouse";
import {
  charToKey,
  clampView,
  contentBox,
  followView,
  type GestureSink,
  IDENTITY,
  MOD_CODES,
  MOD_ORDER,
  type Mod,
  SOFT_KEYS,
  StickyMods,
  TouchGestures,
  type TouchMode,
  type View,
  zoomView,
} from "@/lib/portal/touch";
import { cn } from "@/lib/utils";
import { m } from "@/paraglide/messages.js";

// playAudio 开始播放 System Audio；被自动播放策略拒绝时报告 blocked，由画面上的提示在用户手势里重试。
async function playAudio(
  a: HTMLAudioElement,
  setBlocked: (blocked: boolean) => void,
): Promise<void> {
  try {
    await a.play();
    setBlocked(false);
  } catch (e) {
    if (e instanceof DOMException && e.name === "NotAllowedError")
      setBlocked(true);
  }
}

function touchModeLabel(mode: TouchMode): string {
  return mode === "trackpad"
    ? m.desktop_touch_trackpad()
    : m.desktop_touch_direct();
}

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
  const audioStream = useSyncExternalStore(client.onAudio, client.getAudio);
  const audioRef = useRef<HTMLAudioElement>(null);
  // 浏览器的自动播放策略挡住了这条音频轨的有声播放：在画面上提示，点击后在这次用户手势里播放。
  const [blockedAudio, setBlockedAudio] = useState<MediaStream | null>(null);
  const audioBlocked = audioStream !== null && blockedAudio === audioStream;
  const containerRef = useRef<HTMLDivElement>(null);
  const videoRef = useRef<HTMLVideoElement>(null);
  // 接收路径 B：画面画在 canvas 上（见 WebCodecsCanvas），<video> 不挂载。
  const canvasRef = useRef<HTMLCanvasElement>(null);
  const webcodecs = snap.receive.webcodecs;
  // 当前画面（视频轨 + 显示器 + 接收路径）已出第一帧：切换显示器、接收路径或续连后重新等待。
  const [played, setPlayed] = useState<{
    stream: MediaStream | null;
    displayId: string;
    webcodecs: boolean;
  } | null>(null);
  const playing =
    played?.stream === stream &&
    played.displayId === snap.displayId &&
    played.webcodecs === webcodecs;
  const onFrame = () =>
    setPlayed({ stream, displayId: snap.displayId, webcodecs });
  // 切换显示器：同一条视频轨上换了内容，Host 确认之前到的还是旧画面。
  const switching =
    played?.stream === stream &&
    played.webcodecs === webcodecs &&
    played.displayId !== snap.displayId;
  const watchedAt = snap.watchedAt;
  const [fullscreen, setFullscreen] = useState(false);
  const input = desktopInput(client);
  const inputOn = useSyncExternalStore(input.subscribe, input.getEnabled);
  const coarse = useMediaQuery(COARSE_QUERY);
  // 小屏放不下整排按钮：次要操作收进菜单。
  const compact = useMediaQuery(COMPACT_QUERY);
  const [touchMode, setTouchMode] = useState(loadTouchMode);
  const [ime, setIme] = useState(loadIme);
  const changeIme = (next: ImeMode) => {
    setIme(next);
    try {
      localStorage.setItem(IME_KEY, next);
    } catch {}
  };
  const [mods] = useState(() => new StickyMods());
  const textRef = useRef<HTMLTextAreaElement>(null);
  const [focused, setKeyboardOpen] = useState(false);
  const keyboardOpen = focused && inputOn;
  // 失去输入权时 textarea 随之卸载，不会触发 blur。
  useEffect(() => {
    if (inputOn) return;
    mods.clear();
  }, [inputOn, mods]);
  const changeTouchMode = (next: TouchMode) => {
    setTouchMode(next);
    try {
      localStorage.setItem(TOUCH_MODE_KEY, next);
    } catch {}
  };
  // 在点击处理函数里同步调用 focus，iOS 才会弹出软键盘。
  const toggleKeyboard = () => {
    const t = textRef.current;
    if (!t) return;
    if (keyboardOpen) t.blur();
    else t.focus({ preventScroll: true });
  };

  // 视图打开期间才观看。
  useEffect(() => store.start(), [store]);

  // 页面重新获得焦点时同步剪贴板（见 lib/portal/clipboard.ts）。
  const clipboard = desktopClipboard(client);
  useEffect(() => {
    const onFocus = () => void clipboard.onFocus(inputOn);
    window.addEventListener("focus", onFocus);
    return () => window.removeEventListener("focus", onFocus);
  }, [clipboard, inputOn]);

  // 没有显示器（或不支持）时下面提前返回 <Empty>，<video> / <audio> 随之卸载；恢复后是新元素，要重新接上。
  const blank = snap.unsupported || (snap.loaded && snap.displays.length === 0);

  useEffect(() => {
    // 切回路径 A 时是新挂载的 <video>，要重新接上视频轨。
    const v = webcodecs ? null : videoRef.current;
    if (!v) return;
    v.srcObject = stream;
    // blank 只用来在 <video> / <audio> 重新挂载后再跑一次。
    // oxlint-disable-next-line react/exhaustive-deps, react/exhaustive-effect-dependencies
  }, [stream, webcodecs, blank]);

  // 切换显示器时 Host 沿用同一条视频轨：<video> 一直在播，不会再有 playing；两台显示器分辨率相同时
  // 也没有 resize。用下一帧的回调确认新画面已经到了。
  const displayId = snap.displayId;
  useEffect(() => {
    const v = webcodecs ? null : videoRef.current;
    if (!v || !stream || playing || blank) return;
    if (switching && watchedAt === null) return;
    const mark = () => setPlayed({ stream, displayId, webcodecs: false });
    if (typeof v.requestVideoFrameCallback === "function") {
      // 确认之前收到、还在抖动缓冲里的旧画面不算（receiveTime 只有 WebRTC 的帧才有）。
      const onVideoFrame: VideoFrameRequestCallback = (_, meta) => {
        if (switching && (meta.receiveTime ?? Infinity) < (watchedAt ?? 0))
          h = v.requestVideoFrameCallback(onVideoFrame);
        else mark();
      };
      let h = v.requestVideoFrameCallback(onVideoFrame);
      return () => v.cancelVideoFrameCallback(h);
    }
    const t = setInterval(() => {
      if (v.readyState >= HTMLMediaElement.HAVE_CURRENT_DATA && !v.paused)
        mark();
    }, 500);
    return () => clearInterval(t);
  }, [stream, displayId, webcodecs, playing, blank, switching, watchedAt]);

  // 新显示器的画面可能赶在确认之前就到了，静止时不会再有下一帧：过一会儿就当作已经换好。
  useEffect(() => {
    if (!switching || watchedAt === null) return;
    const t = setTimeout(
      () => setPlayed({ stream, displayId, webcodecs }),
      SWITCH_SETTLE_MS,
    );
    return () => clearTimeout(t);
  }, [switching, watchedAt, stream, displayId, webcodecs]);

  useEffect(
    () => store.onWatchFailed(() => toast.error(m.desktop_switch_failed())),
    [store],
  );

  // System Audio 用单独的 <audio> 播放，两条接收路径都一样；不和画面同步，优先低延迟。
  useEffect(() => {
    const a = audioRef.current;
    if (!a) return;
    // 重新赋值（哪怕是同一条流）会重新加载，打断 unmute 在用户手势里刚开始的 play()。
    if (a.srcObject !== audioStream) a.srcObject = audioStream;
    if (!audioStream || snap.audioMuted) return;
    void playAudio(a, (b) => setBlockedAudio(b ? audioStream : null));
    // blank 只用来在 <video> / <audio> 重新挂载后再跑一次。
    // oxlint-disable-next-line react/exhaustive-deps, react/exhaustive-effect-dependencies
  }, [audioStream, snap.audioMuted, blank]);
  const unmute = () => {
    store.setAudioMuted(false);
    // 在点击处理函数里同步调用 play，Safari 才算用户手势。
    const a = audioRef.current;
    if (a?.srcObject) {
      a.muted = false;
      void playAudio(a, (b) => setBlockedAudio(b ? audioStream : null));
    }
  };

  // 延迟测量在这个 <video> 上取每帧的显示时刻（调试面板打开期间）；路径 B 由 WebCodecsCanvas 在绘制时上报。
  useEffect(() => {
    const meter = latencyMeter(client);
    meter.setVideo(webcodecs ? null : videoRef.current);
    return () => meter.setVideo(null);
    // blank 只用来在 <video> / <audio> 重新挂载后再跑一次。
    // oxlint-disable-next-line react/exhaustive-deps, react/exhaustive-effect-dependencies
  }, [client, webcodecs, blank]);

  useEffect(
    () =>
      store.onWebCodecsFailed(() => toast.error(m.desktop_webcodecs_failed())),
    [store],
  );

  useEffect(() => {
    const onChange = () =>
      // 显示器列表变空时容器已经卸载，两边都是 null，不能当作仍在全屏。
      setFullscreen(
        document.fullscreenElement !== null &&
          document.fullscreenElement === containerRef.current,
      );
    document.addEventListener("fullscreenchange", onChange);
    return () => document.removeEventListener("fullscreenchange", onChange);
  }, []);

  // 全屏且能输入时用 Keyboard Lock 捕获系统快捷键（仅 Chromium）；按住 Esc 退出全屏。
  useEffect(() => {
    const kb = keyboard();
    if (!fullscreen || !inputOn || !kb?.lock) return;
    let active = true;
    kb.lock().then(
      // 锁定决议前已退出全屏或停用输入：cleanup 的 unlock 先跑了，这里补一次。
      () => {
        if (!active) kb.unlock?.();
      },
      () => {},
    );
    return () => {
      active = false;
      kb.unlock?.();
    };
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
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex h-12 shrink-0 items-center gap-1 border-b px-3 sm:gap-2">
        {snap.displays.length > 1 && current && (
          <DropdownMenu>
            <DropdownMenuTrigger
              render={
                <Button
                  variant="outline"
                  size="sm"
                  aria-label={displayLabel(current)}
                />
              }
            >
              <MonitorIcon />
              <span className="hidden sm:inline">{displayLabel(current)}</span>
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
        <div className="ml-auto flex min-w-0 items-center gap-1 sm:gap-2">
          {coarse && inputOn && !compact && (
            <Tooltip>
              <TooltipTrigger
                render={
                  <Button
                    variant="ghost"
                    size="icon"
                    aria-label={touchModeLabel(touchMode)}
                    onClick={() =>
                      changeTouchMode(
                        touchMode === "trackpad" ? "direct" : "trackpad",
                      )
                    }
                  />
                }
              >
                {touchMode === "trackpad" ? (
                  <MousePointer2Icon />
                ) : (
                  <HandIcon />
                )}
              </TooltipTrigger>
              <TooltipContent>{touchModeLabel(touchMode)}</TooltipContent>
            </Tooltip>
          )}
          {coarse && inputOn && (
            <Tooltip>
              <TooltipTrigger
                render={
                  <Button
                    variant={keyboardOpen ? "secondary" : "ghost"}
                    size="icon"
                    aria-label={m.desktop_keyboard()}
                    aria-pressed={keyboardOpen}
                    onPointerDown={(e) => e.preventDefault()}
                    onMouseDown={(e) => e.preventDefault()}
                    onClick={toggleKeyboard}
                  />
                }
              >
                <KeyboardIcon />
              </TooltipTrigger>
              <TooltipContent>{m.desktop_keyboard()}</TooltipContent>
            </Tooltip>
          )}
          {inputOn && (
            <ShortcutControls
              mods={mods}
              textRef={textRef}
              coarse={coarse}
              hostOs={state.phase === "admitted" ? state.hostOs : ""}
              ime={ime}
              onIme={changeIme}
            />
          )}
          {snap.audioHost && !compact && (
            <Tooltip>
              <TooltipTrigger
                render={
                  <Button
                    variant="ghost"
                    size="icon"
                    aria-label={
                      snap.audioMuted
                        ? m.desktop_audio_unmute()
                        : m.desktop_audio_mute()
                    }
                    onClick={() =>
                      snap.audioMuted ? unmute() : store.setAudioMuted(true)
                    }
                  />
                }
              >
                {snap.audioMuted ? <VolumeXIcon /> : <Volume2Icon />}
              </TooltipTrigger>
              <TooltipContent>
                {snap.audioMuted
                  ? m.desktop_audio_unmute()
                  : m.desktop_audio_mute()}
              </TooltipContent>
            </Tooltip>
          )}
          <QualityControls
            quality={snap.quality}
            codecPreference={snap.codecPreference}
            av1={snap.av1}
            hevc={snap.hevcSdr}
            stream={snap.stream}
            receive={snap.receive}
            webcodecs={snap.webcodecs === true && snap.webcodecsHost}
            highQuality={snap.highQualityHost}
            caps={presetCaps(snap)}
            audio={snap.audioHost}
            audioBitRate={snap.audioBitRate}
          />
          <ClipboardControls canSend={inputOn} />
          <DriverControls requested={snap.requested} />
          {compact && (
            <MoreMenu
              touchMode={coarse && inputOn ? touchMode : null}
              onTouchMode={changeTouchMode}
              audioMuted={snap.audioHost ? snap.audioMuted : null}
              onAudio={() =>
                snap.audioMuted ? unmute() : store.setAudioMuted(true)
              }
              fullscreen={fullscreen}
              onFullscreen={toggleFullscreen}
            />
          )}
          {document.fullscreenEnabled && !compact && (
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
          )}
        </div>
      </div>
      <div
        ref={containerRef}
        className="relative flex min-h-0 flex-1 items-center justify-center overflow-hidden bg-black"
      >
        {webcodecs ? (
          <WebCodecsCanvas
            canvasRef={canvasRef}
            onFrame={(resized) => {
              if (resized || (!playing && (!switching || watchedAt !== null)))
                onFrame();
            }}
          />
        ) : (
          <video
            ref={videoRef}
            autoPlay
            muted
            playsInline
            className="size-full object-contain"
            onPlaying={onFrame}
            onResize={onFrame}
          />
        )}
        {playing && (
          <Surface
            videoRef={webcodecs ? canvasRef : videoRef}
            displayId={snap.displayId}
            displayWidth={current?.width ?? 0}
            textRef={textRef}
            inputOn={inputOn}
            mode={touchMode}
            ime={ime}
            mods={mods}
            keyboardOpen={keyboardOpen}
            onKeyboard={setKeyboardOpen}
          />
        )}
        {(!playing || state.rtc !== "connected") && (
          <Skeleton className="absolute inset-0 rounded-none" />
        )}
        <audio ref={audioRef} muted={snap.audioMuted} />
        {audioBlocked && !snap.audioMuted && (
          <Button
            variant="secondary"
            size="sm"
            className="absolute bottom-4 left-1/2 z-10 -translate-x-1/2"
            onClick={unmute}
          >
            <Volume2Icon />
            {m.desktop_audio_blocked()}
          </Button>
        )}
      </div>
    </div>
  );
}

// 小屏上收起来的次要操作：触控模式、静音、全屏。null 表示这一项不适用。
function MoreMenu({
  touchMode,
  onTouchMode,
  audioMuted,
  onAudio,
  fullscreen,
  onFullscreen,
}: {
  touchMode: TouchMode | null;
  onTouchMode: (mode: TouchMode) => void;
  audioMuted: boolean | null;
  onAudio: () => void;
  fullscreen: boolean;
  onFullscreen: () => void;
}) {
  const actions = audioMuted !== null || document.fullscreenEnabled;
  if (touchMode === null && !actions) return null;
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        render={
          <Button variant="ghost" size="icon" aria-label={m.desktop_more()} />
        }
      >
        <EllipsisIcon />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        {touchMode !== null && (
          <DropdownMenuRadioGroup
            value={touchMode}
            onValueChange={(v) => onTouchMode(v as TouchMode)}
          >
            {(["trackpad", "direct"] as const).map((mode) => (
              <DropdownMenuRadioItem key={mode} value={mode}>
                {touchModeLabel(mode)}
              </DropdownMenuRadioItem>
            ))}
          </DropdownMenuRadioGroup>
        )}
        {touchMode !== null && actions && <DropdownMenuSeparator />}
        {audioMuted !== null && (
          <DropdownMenuItem onClick={onAudio}>
            {audioMuted ? <Volume2Icon /> : <VolumeXIcon />}
            {audioMuted ? m.desktop_audio_unmute() : m.desktop_audio_mute()}
          </DropdownMenuItem>
        )}
        {document.fullscreenEnabled && (
          <DropdownMenuItem onClick={onFullscreen}>
            {fullscreen ? <MinimizeIcon /> : <MaximizeIcon />}
            {fullscreen ? m.desktop_exit_fullscreen() : m.desktop_fullscreen()}
          </DropdownMenuItem>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

// 接收路径 B 的画面：worker 解出的帧在下一次 rAF 里用 WebGPU 画到 canvas，只画最新的一帧，被跳过的帧直接 close。
// 用不了 WebGPU（或设备丢失）时报告失败，由 Desktop 回落到 <video>。onFrame 在每次绘制后调用，resized 表示画面尺寸变了。
function WebCodecsCanvas({
  canvasRef,
  onFrame,
}: {
  canvasRef: RefObject<HTMLCanvasElement | null>;
  onFrame: (resized: boolean) => void;
}) {
  const { client, state } = usePortal();
  const connected = state.phase === "admitted" && state.rtc === "connected";
  const onFrameRef = useRef(onFrame);
  useLayoutEffect(() => {
    onFrameRef.current = onFrame;
  });
  // 连通后迟迟画不出第一帧（worker 跑不起来、截不到帧等静默失败）：回落到 <video>。
  // 开始观看时 Host 总会出一个关键帧，画面静止也一样，所以这里只看第一帧。
  const drew = useRef(false);
  useEffect(() => {
    drew.current = false;
    if (!connected) return;
    // 标签页在后台时 rAF 不运行，画不出来不算失败：只在可见时计时，重新可见时从头算。
    let timer: ReturnType<typeof setTimeout> | undefined;
    const arm = () => {
      clearTimeout(timer);
      if (document.hidden || drew.current) return;
      timer = setTimeout(() => {
        if (!drew.current)
          desktop(client).webcodecsReceiver.fail("no frame drawn in time");
      }, FIRST_FRAME_TIMEOUT_MS);
    };
    arm();
    document.addEventListener("visibilitychange", arm);
    return () => {
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", arm);
    };
  }, [client, connected]);
  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas) return;
    const rx = desktop(client).webcodecsReceiver;
    const meter = latencyMeter(client);
    let renderer: GpuRenderer | null = null;
    let pending: { frame: VideoFrame; rtp: number } | null = null;
    let raf: number | null = null;
    let first = true;
    let disposed = false;
    // 4:4:4（见 chroma.ts）：Host 带了色度辅助轨时留着最近画出的主码流帧（shown），之后到达、比它晚的辅助帧
    // 和它的 Y 拼起来重画；luma 是 shown 的 Y 平面（同一帧只读一次）。
    let shown: { frame: VideoFrame; rtp: number } | null = null;
    let auxPending: { frame: VideoFrame; rtp: number } | null = null;
    let luma: { rtp: number; plane: Plane } | null = null;
    let composing = false;
    const draw = () => {
      raf = null;
      // 渲染器还没准备好：留着这一帧（画面静止时可能不会再有新帧）。
      if (!renderer || !pending) return;
      const p = pending;
      pending = null;
      let resized = false;
      let keep = false;
      try {
        resized = renderer.draw(p.frame);
        keep = client.getAuxReceiver() !== null;
      } catch (e) {
        rx.fail(String(e));
        return;
      } finally {
        shown?.frame.close();
        shown = null;
        if (keep) shown = p;
        else {
          p.frame.close();
          // 没有辅助轨了：不再留着上一帧的 Y 平面。
          luma = null;
        }
      }
      drew.current = true;
      meter.drawn(p.rtp, performance.now());
      onFrameRef.current(resized || first);
      first = false;
    };
    const compose = async () => {
      if (composing) return;
      composing = true;
      try {
        for (;;) {
          if (!auxPending || !renderer || disposed) break;
          const a = auxPending;
          auxPending = null;
          const s = shown;
          if (!s || !auxNewer(a.rtp, s.rtp)) {
            a.frame.close();
            continue;
          }
          const w = s.frame.visibleRect?.width ?? s.frame.codedWidth;
          const h = s.frame.visibleRect?.height ?? s.frame.codedHeight;
          // 读的过程中 draw 或卸载可能 close 掉 shown：读的是自己的克隆。
          const sf = luma?.rtp !== s.rtp ? s.frame.clone() : null;
          let c: Awaited<ReturnType<typeof readAux>> = null;
          try {
            if (sf) {
              const plane = await readLuma(sf);
              luma = plane && { rtp: s.rtp, plane };
            }
            c = await readAux(a.frame, w, h);
          } finally {
            sf?.close();
            a.frame.close();
          }
          // 读的时候有了新的主码流帧：辅助帧已经作废。
          if (!luma || !c || disposed || shown !== s || pending) continue;
          renderer.drawChroma({ width: w, height: h, y: luma.plane, ...c });
        }
      } catch (e) {
        console.warn("4:4:4 compose failed:", e);
      } finally {
        composing = false;
      }
    };
    rx.setFrameListener((frame, rtp, aux) => {
      if (aux) {
        if (!shown || !auxNewer(rtp, shown.rtp)) {
          frame.close();
          return;
        }
        auxPending?.frame.close();
        auxPending = { frame, rtp };
        void compose();
        return;
      }
      pending?.frame.close();
      pending = { frame, rtp };
      raf ??= requestAnimationFrame(draw);
    });
    GpuRenderer.create(canvas, () => rx.fail("GPU device lost")).then(
      (r) => {
        if (disposed) {
          r.destroy();
          return;
        }
        renderer = r;
        if (pending) raf ??= requestAnimationFrame(draw);
      },
      (e) => {
        if (!disposed) rx.fail(String(e));
      },
    );
    return () => {
      disposed = true;
      rx.setFrameListener(null);
      if (raf !== null) cancelAnimationFrame(raf);
      pending?.frame.close();
      shown?.frame.close();
      auxPending?.frame.close();
      renderer?.destroy();
    };
  }, [client, canvasRef]);
  return <canvas ref={canvasRef} className="size-full object-contain" />;
}

// 接收路径 B 连通后多久还没画出第一帧就回落到 <video>（Host 打开采集失败时会按 1～10 秒退避重试，所以放宽一些）。
const FIRST_FRAME_TIMEOUT_MS = 8000;

// Host 确认切换显示器后，最多再等这么久新画面。
const SWITCH_SETTLE_MS = 1000;

// 粘贴快捷键的按键最多为等剪贴板发送扣留这么久。
const PASTE_HOLD_MAX_MS = 8000;

const noop = () => {};

// mediaSize 返回画面元素的固有尺寸：<video> 是解码出的尺寸，canvas（接收路径 B）是最近一帧的尺寸。
function mediaSize(el: HTMLVideoElement | HTMLCanvasElement): {
  w: number;
  h: number;
} {
  return el instanceof HTMLVideoElement
    ? { w: el.videoWidth, h: el.videoHeight }
    : { w: el.width, h: el.height };
}

interface KeyboardLock {
  lock?: (codes?: string[]) => Promise<void>;
  unlock?: () => void;
}

function keyboard(): KeyboardLock | undefined {
  return (navigator as Navigator & { keyboard?: KeyboardLock }).keyboard;
}

// 本地鼠标移动后 Host 光标仍然隐藏多久，才提示锁定鼠标（毫秒）。
const LOCK_PROMPT_DELAY = 300;

function lockedOn(el: Element | null): boolean {
  return !!el && document.pointerLockElement === el;
}

// 触控设备（手机、平板）上显示触控模式切换、键盘按钮与修饰键工具条。看主要指针：
// 带触摸屏的电脑（any-pointer 为 coarse）主要用鼠标和实体键盘，工具条只会挡住画面。
const COARSE_QUERY = "(pointer: coarse)";
// 与 Tailwind 的 sm 断点一致。
const COMPACT_QUERY = "(width < 40rem)";
function useMediaQuery(query: string): boolean {
  const subscribe = useCallback(
    (l: () => void) => {
      const q = matchMedia(query);
      q.addEventListener("change", l);
      return () => q.removeEventListener("change", l);
    },
    [query],
  );
  return useSyncExternalStore(subscribe, () => matchMedia(query).matches);
}

// 物理键盘的输入法：host 时按键原样转发，由 Host 的输入法组合；local 时由本机输入法组合，结果作为文字发送。
// 触屏总是用本机的（只读会收起软键盘）。
type ImeMode = "host" | "local";
const IME_KEY = "portal.ime";
function loadIme(): ImeMode {
  try {
    return localStorage.getItem(IME_KEY) === "local" ? "local" : "host";
  } catch {
    return "host";
  }
}

const TOUCH_MODE_KEY = "portal.touchMode";
function loadTouchMode(): TouchMode {
  try {
    return localStorage.getItem(TOUCH_MODE_KEY) === "direct"
      ? "direct"
      : "trackpad";
  } catch {
    return "trackpad";
  }
}

// 软键盘挡住的高度：iOS 弹出键盘时不缩小布局视口，工具条要按 visualViewport 抬高。
function useKeyboardInset(): number {
  const [inset, setInset] = useState(0);
  useEffect(() => {
    const vv = window.visualViewport;
    if (!vv) return;
    const update = () =>
      setInset(Math.max(0, window.innerHeight - vv.height - vv.offsetTop));
    update();
    vv.addEventListener("resize", update);
    vv.addEventListener("scroll", update);
    return () => {
      vv.removeEventListener("resize", update);
      vv.removeEventListener("scroll", update);
    };
  }, []);
  return inset;
}

// 软键盘的这些输入不经过 keydown 的 code，按 inputType 换算为按键。
const INPUT_KEYS: Record<string, string> = {
  insertLineBreak: "Enter",
  insertParagraph: "Enter",
  deleteContentBackward: "Backspace",
  deleteContentForward: "Delete",
};

const MODIFIER_CODES = new Set(Object.values(MOD_CODES));

// textarea 里始终留一个空格：Android 键盘在空输入框里按退格不产生任何事件。
const SENTINEL = " ";
function resetText(t: HTMLTextAreaElement) {
  t.value = SENTINEL;
  t.setSelectionRange(SENTINEL.length, SENTINEL.length);
}

// touchGestures 按需创建手势识别器，通过 sink 调用最新的处理逻辑。
function touchGestures(
  ref: RefObject<TouchGestures | null>,
  sink: RefObject<GestureSink | null>,
): TouchGestures {
  ref.current ??= new TouchGestures({
    moveBy: (dx, dy) => sink.current?.moveBy(dx, dy),
    moveTo: (x, y, clamp) => sink.current?.moveTo(x, y, clamp) ?? false,
    button: (b, down) => sink.current?.button(b, down),
    scroll: (dx, dy, x, y) => sink.current?.scroll(dx, dy, x, y),
    zoom: (f, x, y, dx, dy) => sink.current?.zoom(f, x, y, dx, dy),
    longPress: () => sink.current?.longPress?.(),
  });
  return ref.current;
}

// 指针离可见区域边缘不足此距离时，放大的视图跟着平移。
const FOLLOW_MARGIN = 32;

// 覆盖在画面上。触摸：缩放本地视图，作为 Driver 时按触控模式转为键鼠（见 lib/portal/touch.ts）。
// 鼠标与键盘只在作为 Driver 时采集；键盘事件由隐藏的 textarea 接收，这样输入法可以组合，组合结果作为文本发送。
function Surface({
  videoRef,
  displayId,
  displayWidth,
  textRef,
  inputOn,
  mode,
  ime,
  mods,
  keyboardOpen,
  onKeyboard,
}: {
  videoRef: RefObject<HTMLVideoElement | HTMLCanvasElement | null>;
  displayId: string;
  displayWidth: number;
  textRef: RefObject<HTMLTextAreaElement | null>;
  inputOn: boolean;
  mode: TouchMode;
  ime: ImeMode;
  mods: StickyMods;
  keyboardOpen: boolean;
  onKeyboard: (open: boolean) => void;
}) {
  const { client, state } = usePortal();
  const input = desktopInput(client);
  const clipboard = desktopClipboard(client);
  const clip = useSyncExternalStore(clipboard.subscribe, clipboard.getSnapshot);
  const coarse = useMediaQuery(COARSE_QUERY);
  const modState = useSyncExternalStore(mods.subscribe, mods.getSnapshot);
  // 物理键盘用 Host 的输入法，或者有粘滞修饰键（如“Win + 下一个按键”）时，textarea 设为只读，本地输入法不接管按键；
  // 触屏上不这样做，只读会收起软键盘。
  const imeOff =
    !coarse &&
    (ime === "host" || Object.values(modState).some((s) => s !== "off"));
  const imeOffRef = useRef(imeOff);
  useEffect(() => {
    imeOffRef.current = imeOff;
  }, [imeOff]);
  const surfaceRef = useRef<HTMLDivElement>(null);
  const cursorRef = useRef<HTMLDivElement>(null);
  // 按下粘贴快捷键后，先把本地剪贴板发给 Host，Host 写入后再转发按键；期间的按键依次排队。
  const held = useRef<{ keys: (() => void)[]; timer: number } | null>(null);
  // 卸载后不能再补发暂存的按键（Host 上会留下没有 keyup 的 KeyV）。
  useEffect(
    () => () => {
      if (held.current) clearTimeout(held.current.timer);
      held.current = null;
    },
    [],
  );
  const [mac] = useState(isMac);
  const hostOs = state.phase === "admitted" ? state.hostOs : "";
  // 本地视图的缩放与平移，以及触控板模式下的指针位置（归一化坐标）。直接改 DOM，不触发渲染。
  const view = useRef<View>(IDENTITY);
  const cursor = useRef({ x: 0.5, y: 0.5 });
  // 触摸按下按键时一并按下的粘滞修饰键，松开时释放。
  const heldMods = useRef<string[]>([]);
  const [touched, setTouched] = useState(false);
  const showCursor = touched && inputOn && mode === "trackpad";
  // Host 推送的光标（见 lib/portal/cursor.ts）：Driver 的鼠标在画面上时用 CSS 光标跟着本地鼠标走；
  // 其他情况（观看者、触屏、鼠标移出画面）按 Host 推送的位置画。Host 没有推送时不画（光标在画面里）。
  const cursorStore = hostCursor(client);
  const hostCursorRef = useRef<HTMLImageElement>(null);
  const padImgRef = useRef<HTMLImageElement>(null);
  const padIconRef = useRef<HTMLSpanElement>(null);
  const [hover, setHover] = useState(false);
  const localCursor = inputOn && hover;
  // 相对鼠标：Host 光标在这个显示器上被隐藏（游戏捕获了鼠标），本地鼠标移动之后仍然隐藏，就提示锁定鼠标
  // （Pointer Lock）；打字时隐藏指针、播放器隐藏光标这类情况，一移动鼠标 Host 光标就会重新出现，不会提示。
  // Host 光标重新出现时自动退出锁定，Esc 也能退出。
  const [locked, setLocked] = useState(false);
  const [lockPrompt, setLockPrompt] = useState(false);
  const hiddenTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const hostHidden = () => {
    const st = cursorStore.get();
    return !!st && st.displayId === displayId && st.hidden;
  };
  const hostHiddenRef = useRef(hostHidden);
  const isLocked = () => lockedOn(surfaceRef.current);
  // Host 光标重新出现（或到了别的显示器上）：取消提示，退出锁定。
  const syncLock = () => {
    if (hostHidden()) return;
    if (hiddenTimer.current !== null) {
      clearTimeout(hiddenTimer.current);
      hiddenTimer.current = null;
    }
    setLockPrompt(false);
    if (isLocked()) document.exitPointerLock();
  };

  const geometry = () => {
    const v = videoRef.current;
    const box = v?.parentElement;
    const size = v && mediaSize(v);
    if (!v || !box || !size?.w || !size.h) return null;
    const rect = v.getBoundingClientRect();
    const boxRect = box.getBoundingClientRect();
    // 0×0（切到后台、刚卸载）时之后的除法会把指针位置变成 NaN。
    if (!rect.width || !rect.height || !boxRect.width || !boxRect.height)
      return null;
    return { video: v, rect, box: boxRect, vw: size.w, vh: size.h };
  };
  const boxOf = (g: NonNullable<ReturnType<typeof geometry>>) =>
    contentBox(g.box.width, g.box.height, g.vw, g.vh);

  // 输入法的候选窗跟着隐藏的 textarea 走：把它放到最近一次点击的位置（通常就是 Host 上的输入框），
  // 而不是画面左上角。Host 的文本插入点拿不到，点击位置是最接近的估计。
  const placeText = (clientX: number, clientY: number) => {
    const t = textRef.current;
    const g = geometry();
    if (!t || !g) return;
    t.style.transform = `translate(${clientX - g.box.left}px, ${clientY - g.box.top}px)`;
  };

  const placeCursor = () => {
    const el = cursorRef.current;
    const g = geometry();
    if (!el || !g) return;
    const p = videoToClient(
      g.rect,
      g.vw,
      g.vh,
      cursor.current.x,
      cursor.current.y,
    );
    if (p)
      el.style.transform = `translate(${p.x - g.box.left}px, ${p.y - g.box.top}px)`;
  };

  const paintCursor = () => {
    const surface = surfaceRef.current;
    const g = geometry();
    const st = cursorStore.get();
    const cur = st && st.displayId === displayId ? st : null;
    const scale = g ? cursorScale(g.rect, g.vw, g.vh, displayWidth) : 0;
    const shape = cur?.visible && scale > 0 ? cur.shape : null;
    if (surface) {
      if (!cur || !localCursor) surface.style.cursor = "";
      else if (!cur.visible) surface.style.cursor = "none";
      else if (shape) {
        // 不支持的取值（如 image-set）被忽略，保留上一条。
        const values = cssCursor(shape, scale, devicePixelRatio);
        if (!values.length) surface.style.cursor = "";
        for (const v of values) surface.style.cursor = v;
      } else if (surface.style.cursor === "none") {
        // 刚从隐藏切回可见、新形状还没解码好：先用本地默认光标。
        surface.style.cursor = "";
      }
    }
    const place = (img: HTMLImageElement | null, x: number, y: number) => {
      if (!img || !shape) return;
      if (img.src !== shape.url) img.src = shape.url;
      img.style.width = `${shape.width * scale}px`;
      img.style.height = `${shape.height * scale}px`;
      img.style.transform = `translate(${x - shape.hotX * scale}px, ${y - shape.hotY * scale}px)`;
    };
    // 触控板模式的指针：有 Host 形状时画形状，否则画图标。
    const padImg = padImgRef.current;
    if (padImg) padImg.hidden = !shape;
    if (padIconRef.current) padIconRef.current.hidden = !!shape;
    place(padImg, 0, 0);
    const img = hostCursorRef.current;
    if (!img) return;
    const p =
      g && cur && shape && !localCursor && !showCursor
        ? videoToClient(g.rect, g.vw, g.vh, cur.x, cur.y)
        : null;
    img.hidden = !p;
    if (p && g) place(img, p.x - g.box.left, p.y - g.box.top);
  };

  const applyView = (v: View) => {
    view.current = v;
    const video = videoRef.current;
    if (video) {
      video.style.transformOrigin = "0 0";
      video.style.transform =
        v.s === 1 ? "" : `translate(${v.x}px, ${v.y}px) scale(${v.s})`;
    }
    placeCursor();
    paintCursor();
  };

  // 修饰键：粘滞修饰键在按键或点击前按下，之后松开。用单独的 source：实体键盘上还按着同一个键时不替它松开。
  const modsDown = (extra: string[] = []) => {
    const codes = [
      ...mods.codes(),
      ...extra.filter((c) => !mods.codes().includes(c)),
    ];
    for (const c of codes) input.key(c, true, false, undefined, `sticky:${c}`);
    return codes;
  };
  const modsUp = (codes: string[]) => {
    for (const c of codes.toReversed())
      input.key(c, false, false, undefined, `sticky:${c}`);
    mods.consume();
  };
  const press = (code: string, shift = false) => {
    const codes = modsDown(shift ? [MOD_CODES.shift] : []);
    input.key(code, true);
    input.key(code, false);
    modsUp(codes);
  };
  const typeText = (text: string) => {
    if (mods.codes().length === 0) return input.text(text);
    for (const ch of text) {
      const k = charToKey(ch);
      if (k) press(k.code, k.shift);
      else input.text(ch);
    }
  };

  const sink = useRef<GestureSink>(null);
  useLayoutEffect(() => {
    sink.current = {
      moveBy: (dx, dy) => {
        const g = geometry();
        if (!g) return;
        const scale = Math.min(g.rect.width / g.vw, g.rect.height / g.vh);
        const c = cursor.current;
        c.x = Math.min(1, Math.max(0, c.x + dx / (g.vw * scale)));
        c.y = Math.min(1, Math.max(0, c.y + dy / (g.vh * scale)));
        input.move(c.x, c.y);
        const p = videoToClient(g.rect, g.vw, g.vh, c.x, c.y);
        if (p && view.current.s > 1) {
          applyView(
            followView(
              view.current,
              p.x - g.box.left,
              p.y - g.box.top,
              boxOf(g),
              FOLLOW_MARGIN,
            ),
          );
        } else placeCursor();
      },
      moveTo: (x, y, clamp) => {
        const g = geometry();
        const p = g && videoPoint(g.rect, g.vw, g.vh, x, y, clamp);
        if (!p) return false;
        cursor.current = p;
        input.move(p.x, p.y);
        return true;
      },
      button: (b, down) => {
        const button = b === "left" ? MouseButton.LEFT : MouseButton.RIGHT;
        const { x, y } = cursor.current;
        if (down) {
          const g = geometry();
          const p = g && videoToClient(g.rect, g.vw, g.vh, x, y);
          if (p) placeText(p.x, p.y);
          heldMods.current = modsDown();
          input.button(button, true, x, y);
        } else {
          input.button(button, false, x, y);
          modsUp(heldMods.current);
          heldMods.current = [];
        }
      },
      scroll: (dx, dy, x, y) => {
        const g = geometry();
        const p =
          mode === "trackpad"
            ? cursor.current
            : g && videoPoint(g.rect, g.vw, g.vh, x, y);
        if (p) input.wheel(p.x, p.y, dx, dy);
      },
      zoom: (factor, x, y, dx, dy) => {
        const g = geometry();
        if (!g) return;
        applyView(
          zoomView(
            view.current,
            factor,
            x - g.box.left,
            y - g.box.top,
            dx,
            dy,
            boxOf(g),
          ),
        );
      },
      longPress: () => navigator.vibrate?.(10),
    };
  });
  const gesturesRef = useRef<TouchGestures>(null);
  const gestures = () => touchGestures(gesturesRef, sink);

  useEffect(() => {
    const g = touchGestures(gesturesRef, sink);
    g.reset();
    g.mode = mode;
    g.input = inputOn;
  }, [mode, inputOn]);

  // 卸载（切换显示器、断线）时复原视图。
  useEffect(() => {
    const video = videoRef.current;
    const g = touchGestures(gesturesRef, sink);
    return () => {
      g.reset();
      if (video) video.style.transform = "";
      view.current = IDENTITY;
    };
  }, [videoRef]);

  // 容器尺寸变化（旋转屏幕、全屏）时重新限制视图。回调经 ref 取最新的闭包，观察者只建一次。
  const onBoxResize = useRef(noop);
  useLayoutEffect(() => {
    onBoxResize.current = () => {
      const g = geometry();
      if (g) applyView(clampView(view.current, boxOf(g)));
    };
  });
  useEffect(() => {
    const box = videoRef.current?.parentElement;
    if (!box) return;
    const ro = new ResizeObserver(() => onBoxResize.current());
    ro.observe(box);
    return () => ro.disconnect();
  }, [videoRef]);

  // 光标变化频繁，直接改 DOM，不触发渲染。
  const paintRef = useRef(paintCursor);
  const syncLockRef = useRef(syncLock);
  useLayoutEffect(() => {
    paintRef.current = paintCursor;
    syncLockRef.current = syncLock;
    hostHiddenRef.current = hostHidden;
    if (showCursor) placeCursor();
    paintCursor();
  });
  useEffect(
    () =>
      cursorStore.subscribe(() => {
        paintRef.current();
        syncLockRef.current();
      }),
    [cursorStore],
  );

  // 阻止 iOS 的页面缩放和长按菜单。
  useEffect(() => {
    const el = surfaceRef.current;
    if (!el) return;
    const prevent = (e: Event) => e.preventDefault();
    el.addEventListener("gesturestart", prevent);
    el.addEventListener("touchmove", prevent, { passive: false });
    return () => {
      el.removeEventListener("gesturestart", prevent);
      el.removeEventListener("touchmove", prevent);
    };
  }, []);

  const runKey = (f: () => void) => {
    if (held.current) held.current.keys.push(f);
    else f();
  };
  const releaseHeld = () => {
    const h = held.current;
    if (!h) return;
    held.current = null;
    clearTimeout(h.timer);
    // 粘贴时临时取消的只读（见 onKeyDown）改回来。
    if (textRef.current) textRef.current.readOnly = imeOffRef.current;
    for (const f of h.keys) f();
  };

  const point = (e: { clientX: number; clientY: number }, clamp = false) => {
    const v = videoRef.current;
    if (!v) return null;
    const size = mediaSize(v);
    return videoPoint(
      v.getBoundingClientRect(),
      size.w,
      size.h,
      e.clientX,
      e.clientY,
      clamp,
    );
  };

  useEffect(() => {
    const el = surfaceRef.current;
    if (!el || !inputOn) return;
    // React 的 onWheel 是 passive 的，不能阻止页面滚动。
    const onWheel = (e: WheelEvent) => {
      const v = videoRef.current;
      const size = v && mediaSize(v);
      const p =
        v &&
        size &&
        videoPoint(
          v.getBoundingClientRect(),
          size.w,
          size.h,
          e.clientX,
          e.clientY,
        );
      if (!p) return;
      e.preventDefault();
      const d = wheelPixels(e);
      input.wheel(p.x, p.y, d.dx, d.dy);
    };
    // 系统手势（上滑切应用、下拉控制中心）打断触控时可能收不到 pointerup / pointercancel：
    // 残留的触点会让手势机一直停在 ignore。
    const release = () => {
      input.releaseAll();
      gesturesRef.current?.reset();
    };
    const onVisibility = () => {
      if (document.hidden) release();
    };
    const onLockedWheel = (e: WheelEvent) => {
      if (document.pointerLockElement !== el) return onWheel(e);
      e.preventDefault();
      const d = wheelPixels(e);
      input.wheelHere(d.dx, d.dy);
    };
    el.addEventListener("wheel", onLockedWheel, { passive: false });
    window.addEventListener("blur", release);
    document.addEventListener("visibilitychange", onVisibility);
    // 触控设备上不自动聚焦，免得弹出软键盘；由工具栏的键盘按钮打开。
    const t = textRef.current;
    if (t) {
      resetText(t);
      if (!matchMedia("(pointer: coarse)").matches)
        t.focus({ preventScroll: true });
    }
    return () => {
      el.removeEventListener("wheel", onLockedWheel);
      window.removeEventListener("blur", release);
      document.removeEventListener("visibilitychange", onVisibility);
      release();
      // textarea 卸载时不触发 blur。
      onKeyboard(false);
    };
  }, [input, videoRef, textRef, inputOn, onKeyboard]);

  // 软键盘：文字、回车和退格以 beforeinput 到达（keydown 没有 code）。
  const softInput = useRef({ press, typeText });
  useLayoutEffect(() => {
    softInput.current = { press, typeText };
  });
  useEffect(() => {
    const t = textRef.current;
    if (!t || !inputOn) return;
    const onBeforeInput = (e: InputEvent) => {
      const key = INPUT_KEYS[e.inputType];
      if (key) {
        e.preventDefault();
        softInput.current.press(key);
      } else if (e.inputType === "insertText" && e.data) {
        e.preventDefault();
        softInput.current.typeText(e.data);
      }
    };
    t.addEventListener("beforeinput", onBeforeInput);
    return () => t.removeEventListener("beforeinput", onBeforeInput);
  }, [textRef, inputOn]);

  // 锁定期间只上报。退出锁定时松开锁定期间按下的鼠标按键。
  useEffect(() => {
    const el = surfaceRef.current;
    let was = false;
    const onChange = () => {
      const on = lockedOn(el);
      setLocked(on);
      if (on) setLockPrompt(false);
      else if (was) input.releaseButtonsHere();
      was = on;
    };
    document.addEventListener("pointerlockchange", onChange);
    return () => document.removeEventListener("pointerlockchange", onChange);
  }, [input]);
  // 不再能输入、切换显示器、卸载时退出锁定。
  useEffect(() => {
    const el = surfaceRef.current;
    if (!inputOn || !el || !displayId) return;
    return () => {
      if (hiddenTimer.current !== null) clearTimeout(hiddenTimer.current);
      hiddenTimer.current = null;
      setLockPrompt(false);
      if (document.pointerLockElement === el) document.exitPointerLock();
    };
  }, [inputOn, displayId]);

  const lockPointer = () => {
    const el = surfaceRef.current;
    if (!el) return;
    textRef.current?.focus({ preventScroll: true });
    // 优先取原始位移（不经本机的鼠标加速）；不支持时 Chromium 拒绝，退回普通锁定。Safari 返回 undefined。
    const plain = () => {
      try {
        void Promise.resolve(el.requestPointerLock()).catch(() => {});
      } catch {}
    };
    try {
      const p = el.requestPointerLock({ unadjustedMovement: true });
      if (p) p.catch(plain);
    } catch {
      plain();
    }
  };

  // 非锁定时已按下的鼠标键，只含在画面内开始的按压。
  const [mouse] = useState(() => new MouseButtons());
  const sendButtons = (changes: ButtonChange[], x: number, y: number) => {
    for (const { button, down } of changes) input.button(button, down, x, y);
  };

  const onPointerDown = (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.pointerType === "touch") {
      if (!touched) setTouched(true);
      gestures().down(e.pointerId, e.clientX, e.clientY, e.timeStamp);
      return;
    }
    // 锁定时按键走 mousedown：同时按下第二个键时没有 pointerdown。
    if (!inputOn || isLocked()) return;
    const p = point(e);
    if (!p || mouseButton(e.button) === null) return;
    e.preventDefault();
    placeText(e.clientX, e.clientY);
    textRef.current?.focus({ preventScroll: true });
    e.currentTarget.setPointerCapture(e.pointerId);
    sendButtons(mouse.start(e.buttons), p.x, p.y);
  };
  const onPointerUp = (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.pointerType === "touch") {
      gestures().up(e.pointerId, e.timeStamp, e.type === "pointercancel");
      return;
    }
    if (!inputOn || isLocked()) return;
    const p = point(e, true);
    // pointercancel：松开所有记下的键。
    const buttons = e.type === "pointercancel" ? 0 : e.buttons;
    sendButtons(mouse.sync(buttons), p?.x ?? 0, p?.y ?? 0);
  };
  const onPointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.pointerType === "touch") {
      gestures().move(e.pointerId, e.clientX, e.clientY, e.timeStamp);
      return;
    }
    if (!hover && !isLocked()) setHover(true);
    if (!inputOn) return;
    if (isLocked()) {
      input.moveBy(e.movementX, e.movementY);
      return;
    }
    // 按住按键拖到画面外时收到边缘，松开前不会丢失拖动。
    const p = point(e, mouse.dragging);
    if (p) {
      sendButtons(mouse.sync(e.buttons), p.x, p.y);
      input.move(p.x, p.y);
    }
    if (p && !lockPrompt && hiddenTimer.current === null && hostHidden()) {
      hiddenTimer.current = setTimeout(() => {
        hiddenTimer.current = null;
        if (hostHiddenRef.current()) setLockPrompt(true);
      }, LOCK_PROMPT_DELAY);
    }
  };
  const onLockedButton = (e: React.MouseEvent<HTMLDivElement>) => {
    e.preventDefault();
    if (!inputOn || !isLocked()) return;
    const b = mouseButton(e.button);
    if (b !== null) input.buttonHere(b, e.type === "mousedown");
  };

  // macOS 的浏览器里 CapsLock 打开时只有 keydown、关闭时只有 keyup：每次都发一次完整的按下松开，Host 才会跟着切换。
  const macCapsLock = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (!mac || e.code !== "CapsLock") return false;
    e.preventDefault();
    runKey(() => {
      input.key("CapsLock", true);
      input.key("CapsLock", false);
    });
    return true;
  };
  const onKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (macCapsLock(e)) return;
    // 输入法组合中的按键交给输入法。
    if (e.nativeEvent.isComposing || e.keyCode === 229) return;
    const { key, repeat } = e;
    const code = hostKeyCode(e.code, mac, hostOs);
    // 软键盘的按键没有 code：功能键按 key 换算，文字交给 beforeinput。
    if (!code || key === "Unidentified") {
      const soft = SOFT_KEYS[key];
      if (soft) {
        e.preventDefault();
        runKey(() => press(soft));
      }
      return;
    }
    if (clip.available && !held.current && isPasteShortcut(e, mac)) {
      // 不阻止默认行为，textarea 才会收到 paste 事件；paste 没有到达时照常转发。
      // 只读的 textarea 在有的浏览器里不触发 paste：粘贴期间临时改成可编辑（按下 V 时输入法已经不会接管）。
      e.currentTarget.readOnly = false;
      held.current = {
        keys: [() => input.key(code, true, repeat)],
        timer: window.setTimeout(releaseHeld, 300),
      };
      return;
    }
    e.preventDefault();
    // 有粘滞修饰键时整个按下松开一次发出，之后的 keyup 被忽略。
    if (!MODIFIER_CODES.has(code) && mods.codes().length > 0) {
      runKey(() => press(code));
      return;
    }
    runKey(() =>
      input.key(code, true, repeat, mac && isMetaCode(e.code), e.code),
    );
  };
  const onKeyUp = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (macCapsLock(e)) return;
    const code = hostKeyCode(e.code, mac, hostOs);
    // 组合中的松开交给输入法，但修饰键要照常松开，否则组合前按下的修饰键会卡住。
    if (e.nativeEvent.isComposing && !(code && MODIFIER_CODES.has(code)))
      return;
    e.preventDefault();
    runKey(() =>
      input.key(code, false, false, mac && isMetaCode(e.code), e.code),
    );
  };
  const onPaste = (e: React.ClipboardEvent<HTMLTextAreaElement>) => {
    e.preventDefault();
    const h = held.current;
    if (!h) {
      // 软键盘上的粘贴（建议栏、剪贴板面板）：作为文字输入。
      const text = e.clipboardData.getData("text/plain");
      if (text) typeText(text);
      return;
    }
    clearTimeout(h.timer);
    // 剪贴板发送卡住时也不能一直扣着之后的按键。
    h.timer = window.setTimeout(() => {
      if (held.current === h) releaseHeld();
    }, PASTE_HOLD_MAX_MS);
    // 本地内容需要同步时先发给 Host（见 localAction）；不需要发送或发送失败（不再是 Driver、超时）时直接转发按键，Host 粘贴它原有的内容。
    void clipFromDataTransfer(e.clipboardData)
      .then((c) => clipboard.onPaste(c))
      .catch(() => false)
      .finally(() => {
        if (held.current === h) releaseHeld();
      });
  };

  return (
    <>
      <div
        ref={surfaceRef}
        className={cn(
          "absolute inset-0 touch-none select-none [-webkit-touch-callout:none]",
          inputOn && "cursor-default",
        )}
        onPointerDown={onPointerDown}
        onPointerUp={onPointerUp}
        onPointerCancel={onPointerUp}
        onPointerMove={onPointerMove}
        onPointerEnter={(e) => {
          if (e.pointerType !== "touch") setHover(true);
        }}
        onPointerLeave={(e) => {
          if (e.pointerType !== "touch") setHover(false);
        }}
        onMouseDown={onLockedButton}
        onMouseUp={onLockedButton}
        onContextMenu={(e) => e.preventDefault()}
      >
        {inputOn && (
          <textarea
            ref={textRef}
            aria-label={m.desktop_keyboard_input()}
            tabIndex={-1}
            autoCapitalize="off"
            autoComplete="off"
            autoCorrect="off"
            spellCheck={false}
            readOnly={imeOff}
            className="pointer-events-none absolute top-0 left-0 size-px resize-none text-base opacity-0"
            onKeyDown={onKeyDown}
            onKeyUp={onKeyUp}
            onPaste={onPaste}
            onCompositionEnd={(e) => {
              typeText(e.data);
              resetText(e.currentTarget);
            }}
            onInput={(e) => {
              if (!(e.nativeEvent as InputEvent).isComposing)
                resetText(e.currentTarget);
            }}
            onFocus={() => onKeyboard(true)}
            onBlur={(e) => {
              onKeyboard(false);
              // 粘贴时临时取消的只读（见 onKeyDown）改回来。
              e.currentTarget.readOnly = imeOffRef.current;
              // 工具条随键盘收起，看不到的粘滞修饰键不能继续生效。
              mods.clear();
              if (held.current) {
                clearTimeout(held.current.timer);
                held.current = null;
              }
              input.releaseAll();
            }}
          />
        )}
        {showCursor && (
          <div
            ref={cursorRef}
            className="pointer-events-none absolute top-0 left-0"
          >
            <span ref={padIconRef}>
              <MousePointer2Icon className="size-5 -translate-x-[3px] -translate-y-[2px] fill-background stroke-foreground" />
            </span>
            <img
              ref={padImgRef}
              alt=""
              hidden
              draggable={false}
              className="absolute top-0 left-0 max-w-none"
            />
          </div>
        )}
        <img
          ref={hostCursorRef}
          alt=""
          hidden
          draggable={false}
          className="pointer-events-none absolute top-0 left-0 max-w-none"
        />
        {inputOn && lockPrompt && !locked && (
          <div className="pointer-events-none absolute inset-0 flex items-center justify-center">
            <Button
              className="pointer-events-auto"
              onPointerDown={(e) => {
                e.stopPropagation();
                e.preventDefault();
              }}
              onMouseDown={(e) => {
                e.stopPropagation();
                e.preventDefault();
              }}
              onMouseUp={(e) => e.stopPropagation()}
              onClick={(e) => {
                e.stopPropagation();
                lockPointer();
              }}
            >
              <LockIcon />
              {m.desktop_pointer_lock()}
            </Button>
          </div>
        )}
      </div>
      {inputOn && coarse && keyboardOpen && (
        <KeyBar
          mods={mods}
          hostOs={state.phase === "admitted" ? state.hostOs : ""}
          onKey={(code) => runKey(() => press(code))}
        />
      )}
    </>
  );
}

const MOD_LABELS: Record<"mac" | "other", Record<Mod, string>> = {
  mac: { ctrl: "⌃", alt: "⌥", meta: "⌘", shift: "⇧" },
  other: { ctrl: "Ctrl", alt: "Alt", meta: "Win", shift: "Shift" },
};
const MOD_VARIANT = {
  off: "outline",
  once: "secondary",
  locked: "default",
} as const;
const MAIN_KEYS: [code: string, label: string][] = [
  ["Escape", "Esc"],
  ["Tab", "Tab"],
];
const ARROW_KEYS: [code: string, label: string][] = [
  ["ArrowLeft", "←"],
  ["ArrowUp", "↑"],
  ["ArrowDown", "↓"],
  ["ArrowRight", "→"],
];
const MORE_KEYS: [code: string, label: string][] = [
  ...Array.from({ length: 12 }, (_, i): [string, string] => [
    `F${i + 1}`,
    `F${i + 1}`,
  ]),
  ["Delete", "Del"],
  ["Home", "Home"],
  ["End", "End"],
  ["PageUp", "PgUp"],
  ["PageDown", "PgDn"],
];

// 软键盘上方的修饰键工具条。按钮不获取焦点，软键盘保持打开。
function KeyBar({
  mods,
  hostOs,
  onKey,
}: {
  mods: StickyMods;
  hostOs: string;
  onKey: (code: string) => void;
}) {
  const state = useSyncExternalStore(mods.subscribe, mods.getSnapshot);
  const [more, setMore] = useState(false);
  const inset = useKeyboardInset();
  const labels = MOD_LABELS[hostOs === "darwin" ? "mac" : "other"];
  const key = ([code, label]: [string, string]) => (
    <Button key={code} variant="outline" size="sm" onClick={() => onKey(code)}>
      {label}
    </Button>
  );
  return (
    <div
      className="fixed inset-x-0 z-40 flex flex-col gap-1 border-t bg-background p-1"
      style={{ bottom: inset }}
      onPointerDown={(e) => e.preventDefault()}
      onMouseDown={(e) => e.preventDefault()}
    >
      {more && (
        <div className="flex gap-1 overflow-x-auto [scrollbar-width:none]">
          {MORE_KEYS.map(key)}
        </div>
      )}
      <div className="flex gap-1 overflow-x-auto [scrollbar-width:none]">
        {MAIN_KEYS.map(key)}
        {MOD_ORDER.map((mod) => (
          <Button
            key={mod}
            variant={MOD_VARIANT[state[mod]]}
            size="sm"
            aria-pressed={state[mod] !== "off"}
            onClick={() => mods.tap(mod)}
          >
            {labels[mod]}
          </Button>
        ))}
        {ARROW_KEYS.map(key)}
        <Button
          variant={more ? "secondary" : "ghost"}
          size="icon-sm"
          aria-label={m.desktop_more_keys()}
          aria-pressed={more}
          onClick={() => setMore(!more)}
        >
          <EllipsisIcon />
        </Button>
      </div>
    </div>
  );
}

async function clipboardAction(f: () => Promise<boolean>, done: string) {
  if (await f()) toast.success(done);
  else toast.error(m.desktop_clipboard_failed());
}

// 剪贴板：Host 支持时显示。远端内容没能自动写入本机时按钮上有标记。
function ClipboardControls({ canSend }: { canSend: boolean }) {
  const { client } = usePortal();
  const clipboard = desktopClipboard(client);
  const snap = useSyncExternalStore(clipboard.subscribe, clipboard.getSnapshot);
  if (!snap.available) return null;

  const label = snap.pending
    ? m.desktop_clipboard_updated()
    : m.desktop_clipboard();
  return (
    <DropdownMenu>
      <Tooltip>
        <TooltipTrigger
          render={
            <DropdownMenuTrigger
              render={
                <Button
                  variant="ghost"
                  size="icon"
                  className="relative"
                  aria-label={label}
                />
              }
            />
          }
        >
          <ClipboardIcon />
          {snap.pending && (
            <span className="absolute top-1.5 right-1.5 size-2 rounded-full bg-primary" />
          )}
        </TooltipTrigger>
        <TooltipContent>{label}</TooltipContent>
      </Tooltip>
      <DropdownMenuContent align="end">
        <DropdownMenuItem
          disabled={!snap.hasRemote}
          onClick={() =>
            clipboardAction(
              () => clipboard.copyToLocal(),
              m.desktop_clipboard_copied(),
            )
          }
        >
          {m.desktop_clipboard_copy()}
        </DropdownMenuItem>
        <DropdownMenuItem
          disabled={!canSend}
          onClick={() =>
            clipboardAction(
              () => clipboard.sendLocal(),
              m.desktop_clipboard_sent(),
            )
          }
        >
          {m.desktop_clipboard_send()}
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

// 输入权：申请、让出与当前 Driver。
// 快捷键菜单：Mac 键盘按不出或会被本机拦下的组合。
type Shortcut = {
  label: () => string;
  keys: string[];
  hint: string;
  os?: "windows";
};
const SHORTCUTS: Shortcut[] = [
  { label: () => m.desktop_shortcut_start(), keys: ["MetaLeft"], hint: "Win" },
  {
    label: () => m.desktop_shortcut_show_desktop(),
    keys: ["MetaLeft", "KeyD"],
    hint: "Win+D",
  },
  {
    label: () => m.desktop_shortcut_explorer(),
    keys: ["MetaLeft", "KeyE"],
    hint: "Win+E",
    os: "windows",
  },
  {
    label: () => m.desktop_shortcut_screenshot(),
    keys: ["MetaLeft", "ShiftLeft", "KeyS"],
    hint: "Win+Shift+S",
    os: "windows",
  },
  {
    label: () => m.desktop_shortcut_task_manager(),
    keys: ["ControlLeft", "ShiftLeft", "Escape"],
    hint: "Ctrl+Shift+Esc",
    os: "windows",
  },
  {
    label: () => m.desktop_shortcut_switch_window(),
    keys: ["AltLeft", "Tab"],
    hint: "Alt+Tab",
  },
  {
    label: () => m.desktop_shortcut_close_window(),
    keys: ["AltLeft", "F4"],
    hint: "Alt+F4",
  },
];

// 快捷键菜单，只在操作 Windows / Linux 且自己是 Driver 时显示。
// “Win + 下一个按键”借用粘滞修饰键：下一次按键或点击时带上 Win。
function ShortcutControls({
  mods,
  textRef,
  coarse,
  hostOs,
  ime,
  onIme,
}: {
  mods: StickyMods;
  textRef: RefObject<HTMLTextAreaElement | null>;
  coarse: boolean;
  hostOs: string;
  ime: ImeMode;
  onIme: (ime: ImeMode) => void;
}) {
  const { client } = usePortal();
  const input = desktopInput(client);
  const modState = useSyncExternalStore(mods.subscribe, mods.getSnapshot);
  // Windows 的快捷键只在 Host 不是 macOS 时有；输入法的选择只在物理键盘上有。
  const shortcuts = !!hostOs && hostOs !== "darwin";
  if (!shortcuts && coarse) return null;
  const winHeld = modState.meta !== "off";
  const send = (keys: string[]) => {
    for (const k of keys) input.key(k, true);
    for (const k of keys.toReversed()) input.key(k, false);
  };
  const label = winHeld
    ? m.desktop_shortcut_win_waiting()
    : shortcuts
      ? m.desktop_shortcuts()
      : m.desktop_keyboard();
  return (
    <DropdownMenu>
      <Tooltip>
        <TooltipTrigger
          render={
            <DropdownMenuTrigger
              render={
                <Button
                  variant={winHeld ? "secondary" : "ghost"}
                  size="icon"
                  aria-label={label}
                />
              }
            />
          }
        >
          {shortcuts ? <CommandIcon /> : <KeyboardIcon />}
        </TooltipTrigger>
        <TooltipContent>{label}</TooltipContent>
      </Tooltip>
      {/* 桌面端关闭菜单后把焦点还给画面，接着按键就能发出；触屏上不弹出软键盘。 */}
      <DropdownMenuContent
        align="end"
        className="w-64"
        finalFocus={coarse ? undefined : textRef}
      >
        {shortcuts && (
          <>
            {SHORTCUTS.filter((s) => !s.os || s.os === hostOs).map((s) => (
              <DropdownMenuItem key={s.hint} onClick={() => send(s.keys)}>
                {s.label()}
                <DropdownMenuShortcut>{s.hint}</DropdownMenuShortcut>
              </DropdownMenuItem>
            ))}
            <DropdownMenuSeparator />
            <DropdownMenuItem
              onClick={() =>
                winHeld ? mods.clearMod("meta") : mods.tap("meta")
              }
            >
              {winHeld
                ? m.desktop_shortcut_win_cancel()
                : m.desktop_shortcut_win_next()}
            </DropdownMenuItem>
          </>
        )}
        {!coarse && (
          <>
            {shortcuts && <DropdownMenuSeparator />}
            <DropdownMenuGroup>
              <DropdownMenuLabel>{m.desktop_ime()}</DropdownMenuLabel>
              <DropdownMenuRadioGroup
                value={ime}
                onValueChange={(v) => onIme(v as ImeMode)}
              >
                <DropdownMenuRadioItem value="host">
                  {m.desktop_ime_host()}
                </DropdownMenuRadioItem>
                <DropdownMenuRadioItem value="local">
                  {m.desktop_ime_local()}
                </DropdownMenuRadioItem>
              </DropdownMenuRadioGroup>
            </DropdownMenuGroup>
          </>
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

const QUALITIES = [Quality.AUTO, Quality.NATIVE, Quality.CLEAR, Quality.SMOOTH];

function qualityName(q: Quality): string {
  if (q === Quality.AUTO) return m.desktop_quality_auto();
  if (q === Quality.NATIVE) return m.desktop_quality_native();
  if (q === Quality.SMOOTH) return m.desktop_quality_smooth();
  return m.desktop_quality_clear();
}

function qualityDescription(q: Quality): string {
  if (q === Quality.AUTO) return m.desktop_quality_auto_description();
  if (q === Quality.NATIVE) return m.desktop_quality_native_description();
  if (q === Quality.SMOOTH) return m.desktop_quality_smooth_description();
  return m.desktop_quality_clear_description();
}

function modeName(mode: StreamMode): string {
  switch (mode) {
    case "balanced":
      return m.desktop_mode_balanced();
    case "lowLatency":
      return m.desktop_mode_low_latency();
    case "highQuality":
      return m.desktop_mode_high_quality();
  }
}

function modeDescription(mode: StreamMode): string {
  switch (mode) {
    case "balanced":
      return m.desktop_mode_balanced_description();
    case "lowLatency":
      return m.desktop_mode_low_latency_description();
    case "highQuality":
      return m.desktop_mode_high_quality_description();
  }
}

const CODEC_PREFERENCES: CodecPreference[] = ["auto", "av1", "hevc", "h264"];

function codecPreferenceName(p: CodecPreference): string {
  switch (p) {
    case "auto":
      return m.desktop_codec_auto();
    case "av1":
      return m.desktop_codec_av1();
    case "hevc":
      return m.desktop_codec_hevc();
    case "h264":
      return m.desktop_codec_h264();
  }
}

function codecPreferenceDescription(
  p: CodecPreference,
  av1: boolean | null,
  hevc: boolean | null,
): string {
  switch (p) {
    case "auto":
      return av1 === false && hevc === false
        ? m.desktop_codec_auto_unsupported()
        : m.desktop_codec_auto_description();
    case "av1":
    case "hevc":
      return (p === "av1" ? av1 : hevc) === false
        ? m.desktop_codec_prefer_unsupported()
        : m.desktop_codec_prefer_description();
    case "h264":
      return m.desktop_codec_h264_description();
  }
}

// 画质与模式：所有人都能看到，只有 Driver 能改；模式的接收侧单项与编码偏好每个 Controller 自己设定。
// Host 没有推送过模式（旧版）时不显示模式。
function QualityControls({
  quality,
  codecPreference,
  av1,
  hevc,
  stream,
  receive,
  webcodecs,
  highQuality,
  caps,
  audio,
  audioBitRate,
}: {
  quality: Quality;
  codecPreference: CodecPreference;
  av1: boolean | null;
  hevc: boolean | null;
  stream: EncodeSettings | null;
  receive: ReceiveSettings;
  // 接收路径 B 可选（浏览器与 Host 都支持）。
  webcodecs: boolean;
  // Host 支持高画质的单项。
  highQuality: boolean;
  // 预设里取决于两端能力的部分（4:4:4、高画质的接收路径）。
  caps: PresetCaps;
  // Host 转发 System Audio；audioBitRate 是它的码率上限。
  audio: boolean;
  audioBitRate: AudioBitRate;
}) {
  const { client, state } = usePortal();
  const store = desktop(client);
  const [busy, setBusy] = useState(false);
  const [panel, setPanel] = useState(false);
  const canSet = !!state.driver?.you && state.rtc === "connected";
  const mode = stream ? displayMode(stream, receive, caps) : null;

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
  const change = (q: Quality) => {
    if (q !== quality) void run(() => store.setQuality(q));
  };
  const changeMode = (next: StreamMode) => {
    if (next !== mode) void run(() => store.setMode(next));
  };

  return (
    <>
      <DropdownMenu>
        <DropdownMenuTrigger
          render={
            <Button
              variant="ghost"
              size="sm"
              aria-label={m.desktop_quality()}
              disabled={busy}
            />
          }
        >
          {busy ? <Spinner /> : <GaugeIcon />}
          <span className="hidden sm:inline">{qualityName(quality)}</span>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" className="w-64">
          <DropdownMenuGroup>
            <DropdownMenuLabel>
              {canSet ? m.desktop_quality() : m.desktop_quality_driver_only()}
            </DropdownMenuLabel>
            <DropdownMenuRadioGroup
              value={quality}
              onValueChange={(v) => void change(v as Quality)}
            >
              {QUALITIES.map((q) => (
                <DropdownMenuRadioItem key={q} value={q} disabled={!canSet}>
                  <div className="flex flex-col">
                    <span>{qualityName(q)}</span>
                    <span className="text-muted-foreground text-xs">
                      {qualityDescription(q)}
                    </span>
                  </div>
                </DropdownMenuRadioItem>
              ))}
            </DropdownMenuRadioGroup>
          </DropdownMenuGroup>
          {mode && (
            <>
              <DropdownMenuSeparator />
              <DropdownMenuGroup>
                <DropdownMenuLabel>
                  {canSet ? m.desktop_mode() : m.desktop_mode_driver_only()}
                </DropdownMenuLabel>
                <DropdownMenuRadioGroup
                  value={mode}
                  onValueChange={(v) => {
                    if (v !== "custom") changeMode(v as StreamMode);
                  }}
                >
                  {streamModes(highQuality).map((md) => (
                    <DropdownMenuRadioItem
                      key={md}
                      value={md}
                      disabled={!canSet}
                    >
                      <div className="flex flex-col">
                        <span>{modeName(md)}</span>
                        <span className="text-muted-foreground text-xs">
                          {modeDescription(md)}
                        </span>
                      </div>
                    </DropdownMenuRadioItem>
                  ))}
                  <DropdownMenuRadioItem
                    value="custom"
                    closeOnClick
                    onClick={() => setPanel(true)}
                  >
                    {m.desktop_mode_custom()}
                  </DropdownMenuRadioItem>
                </DropdownMenuRadioGroup>
              </DropdownMenuGroup>
            </>
          )}
          <DropdownMenuSeparator />
          <DropdownMenuGroup>
            <DropdownMenuLabel>{m.desktop_codec()}</DropdownMenuLabel>
            <DropdownMenuRadioGroup
              value={codecPreference}
              onValueChange={(v) =>
                store.setCodecPreference(v as CodecPreference)
              }
            >
              {CODEC_PREFERENCES.map((p) => (
                <DropdownMenuRadioItem key={p} value={p}>
                  <div className="flex flex-col">
                    <span>{codecPreferenceName(p)}</span>
                    <span className="text-muted-foreground text-xs">
                      {codecPreferenceDescription(p, av1, hevc)}
                    </span>
                  </div>
                </DropdownMenuRadioItem>
              ))}
            </DropdownMenuRadioGroup>
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
      {stream && (
        <StreamSettingsDialog
          open={panel}
          onOpenChange={setPanel}
          store={store}
          stream={stream}
          receive={receive}
          canSet={canSet}
          webcodecs={webcodecs}
          highQuality={highQuality}
          chroma444={caps.chroma444}
          hdr={caps.hdr}
          audio={audio}
          audioBitRate={audioBitRate}
        />
      )}
    </>
  );
}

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
          // 小屏放不下：“让出控制”已经说明了。
          <Badge className="hidden sm:inline-flex">
            {m.desktop_you_control()}
          </Badge>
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
      {status && (
        <Badge variant="outline" className="min-w-0 shrink">
          <span className="truncate">{status}</span>
        </Badge>
      )}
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
