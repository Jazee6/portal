import { AccessLevel } from "@portal/proto/common";
import { type Display, Quality } from "@portal/proto/control";
import {
  ClipboardCopyIcon,
  ClipboardIcon,
  ClipboardPasteIcon,
  CommandIcon,
  EllipsisIcon,
  GaugeIcon,
  HandIcon,
  KeyboardIcon,
  MaximizeIcon,
  MinimizeIcon,
  MonitorIcon,
  MousePointer2Icon,
  Volume2Icon,
  VolumeXIcon,
} from "lucide-react";
import {
  type ReactNode,
  type RefObject,
  useState,
  useSyncExternalStore,
} from "react";
import { toast } from "sonner";
import { usePortal } from "@/components/portal-context";
import { openSettings } from "@/components/settings";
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
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Spinner } from "@/components/ui/spinner";
import {
  Tooltip,
  TooltipContent,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import { desktopClipboard } from "@/lib/portal/clipboard";
import {
  desktop,
  type DesktopSnapshot,
  presetCaps,
} from "@/lib/portal/desktop";
import { desktopInput } from "@/lib/portal/input";
import {
  displayMode,
  streamModes,
  type StreamMode,
} from "@/lib/portal/stream-mode";
import type { StickyMods, TouchMode } from "@/lib/portal/touch";
import { touchModePreference, usePreference } from "@/lib/preferences";
import { m } from "@/paraglide/messages.js";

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

function ToolbarButton({
  label,
  children,
  ...props
}: { label: string } & React.ComponentProps<typeof Button>) {
  return (
    <Tooltip>
      <TooltipTrigger
        render={
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={label}
            {...props}
          />
        }
      >
        {children}
      </TooltipTrigger>
      <TooltipContent>{label}</TooltipContent>
    </Tooltip>
  );
}

function ToolbarMenu({
  label,
  icon,
  children,
  finalFocus,
  ...button
}: {
  label: string;
  icon: ReactNode;
  finalFocus?: RefObject<HTMLElement | null>;
} & React.ComponentProps<typeof Button>) {
  return (
    <DropdownMenu>
      <Tooltip>
        <TooltipTrigger
          render={
            <DropdownMenuTrigger
              render={
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label={label}
                  {...button}
                />
              }
            />
          }
        >
          {icon}
        </TooltipTrigger>
        <TooltipContent>{label}</TooltipContent>
      </Tooltip>
      <DropdownMenuContent align="end" className="w-64" finalFocus={finalFocus}>
        {children}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

// Desktop 的工具：平时在工作区顶栏里，全屏时在 FullscreenToolbar 里。
// 小屏（compact）只外露控制权与键盘，其余收进“更多”。
export function DesktopToolbar({
  snap,
  inputOn,
  coarse,
  compact,
  mods,
  textRef,
  keyboardOpen,
  onKeyboard,
  onAudio,
  fullscreen,
  onFullscreen,
}: {
  snap: DesktopSnapshot;
  inputOn: boolean;
  coarse: boolean;
  compact: boolean;
  mods: StickyMods;
  textRef: RefObject<HTMLTextAreaElement | null>;
  keyboardOpen: boolean;
  onKeyboard: () => void;
  onAudio: () => void;
  fullscreen: boolean;
  onFullscreen: () => void;
}) {
  const { client, state } = usePortal();
  const touchMode = usePreference(touchModePreference);
  const clipboard = desktopClipboard(client);
  const clip = useSyncExternalStore(clipboard.subscribe, clipboard.getSnapshot);
  const modState = useSyncExternalStore(mods.subscribe, mods.getSnapshot);
  const current = snap.displays.find((d) => d.id === snap.displayId);
  const displays = snap.displays.length > 1 && current;
  // 这些快捷键只对 Windows / Linux 有意义。
  const shortcuts = inputOn && !!state.hostOs && state.hostOs !== "darwin";
  const winHeld = modState.meta !== "off";
  const audioLabel = snap.audioMuted
    ? m.desktop_audio_unmute()
    : m.desktop_audio_mute();
  const audioIcon = snap.audioMuted ? <VolumeXIcon /> : <Volume2Icon />;
  const fullscreenLabel = fullscreen
    ? m.desktop_exit_fullscreen()
    : m.desktop_fullscreen();
  const fullscreenIcon = fullscreen ? <MinimizeIcon /> : <MaximizeIcon />;
  const pendingDot = clip.available && clip.pending && (
    <span className="absolute top-1 right-1 size-2 rounded-full bg-primary" />
  );

  const keyboardButton = coarse && inputOn && (
    <ToolbarButton
      label={m.desktop_keyboard()}
      variant={keyboardOpen ? "secondary" : "ghost"}
      aria-pressed={keyboardOpen}
      onPointerDown={(e) => e.preventDefault()}
      onMouseDown={(e) => e.preventDefault()}
      onClick={onKeyboard}
    >
      <KeyboardIcon />
    </ToolbarButton>
  );

  if (compact) {
    return (
      <div className="ml-auto flex min-w-0 items-center gap-1">
        <DriverControls requested={snap.requested} />
        {keyboardButton}
        <ToolbarMenu
          label={m.desktop_more()}
          className="relative"
          icon={
            <>
              <EllipsisIcon />
              {pendingDot}
            </>
          }
        >
          {displays && (
            <DropdownMenuSub>
              <DropdownMenuSubTrigger>
                <MonitorIcon />
                {m.desktop_display()}
              </DropdownMenuSubTrigger>
              <DropdownMenuSubContent>
                <DisplayItems snap={snap} />
              </DropdownMenuSubContent>
            </DropdownMenuSub>
          )}
          <DropdownMenuSub>
            <DropdownMenuSubTrigger>
              <GaugeIcon />
              {m.desktop_quality()}
            </DropdownMenuSubTrigger>
            <DropdownMenuSubContent className="w-64">
              <QualityItems snap={snap} />
            </DropdownMenuSubContent>
          </DropdownMenuSub>
          {shortcuts && (
            <DropdownMenuSub>
              <DropdownMenuSubTrigger>
                <CommandIcon />
                {m.desktop_shortcuts()}
              </DropdownMenuSubTrigger>
              <DropdownMenuSubContent className="w-64">
                <ShortcutItems mods={mods} />
              </DropdownMenuSubContent>
            </DropdownMenuSub>
          )}
          {coarse && inputOn && (
            <DropdownMenuSub>
              <DropdownMenuSubTrigger>
                {touchMode === "trackpad" ? (
                  <MousePointer2Icon />
                ) : (
                  <HandIcon />
                )}
                {m.settings_touch()}
              </DropdownMenuSubTrigger>
              <DropdownMenuSubContent>
                <DropdownMenuRadioGroup
                  value={touchMode}
                  onValueChange={(v) => touchModePreference.set(v as TouchMode)}
                >
                  {(["trackpad", "direct"] as const).map((mode) => (
                    <DropdownMenuRadioItem key={mode} value={mode}>
                      {touchModeLabel(mode)}
                    </DropdownMenuRadioItem>
                  ))}
                </DropdownMenuRadioGroup>
              </DropdownMenuSubContent>
            </DropdownMenuSub>
          )}
          {clip.available && (
            <>
              <DropdownMenuSeparator />
              <ClipboardItems canSend={inputOn} />
            </>
          )}
          {(snap.audioHost || document.fullscreenEnabled) && (
            <DropdownMenuSeparator />
          )}
          {snap.audioHost && (
            <DropdownMenuItem onClick={onAudio}>
              {audioIcon}
              {audioLabel}
            </DropdownMenuItem>
          )}
          {document.fullscreenEnabled && (
            <DropdownMenuItem onClick={onFullscreen}>
              {fullscreenIcon}
              {fullscreenLabel}
            </DropdownMenuItem>
          )}
        </ToolbarMenu>
      </div>
    );
  }

  return (
    <div className="ml-auto flex min-w-0 items-center gap-1">
      <DriverControls requested={snap.requested} />
      {displays && (
        <ToolbarMenu
          label={displayLabel(current)}
          size="sm"
          className="min-w-0 shrink"
          icon={
            <>
              <MonitorIcon />
              <span className="hidden max-w-32 truncate lg:inline">
                {current.name}
              </span>
            </>
          }
        >
          <DisplayItems snap={snap} />
        </ToolbarMenu>
      )}
      {coarse && inputOn && (
        <ToolbarButton
          label={touchModeLabel(touchMode)}
          onClick={() =>
            touchModePreference.set(
              touchMode === "trackpad" ? "direct" : "trackpad",
            )
          }
        >
          {touchMode === "trackpad" ? <MousePointer2Icon /> : <HandIcon />}
        </ToolbarButton>
      )}
      {keyboardButton}
      {shortcuts && (
        <ToolbarMenu
          label={
            winHeld ? m.desktop_shortcut_win_waiting() : m.desktop_shortcuts()
          }
          variant={winHeld ? "secondary" : "ghost"}
          icon={<CommandIcon />}
          // 桌面端关闭菜单后把焦点还给画面，接着按键就能发出；触屏上不弹出软键盘。
          finalFocus={coarse ? undefined : textRef}
        >
          <ShortcutItems mods={mods} />
        </ToolbarMenu>
      )}
      {clip.available && (
        <ToolbarMenu
          label={
            clip.pending ? m.desktop_clipboard_updated() : m.desktop_clipboard()
          }
          className="relative"
          icon={
            <>
              <ClipboardIcon />
              {pendingDot}
            </>
          }
        >
          <ClipboardItems canSend={inputOn} />
        </ToolbarMenu>
      )}
      <ToolbarMenu
        label={m.desktop_quality()}
        size="sm"
        icon={
          <>
            <GaugeIcon />
            <span className="hidden lg:inline">
              {qualityName(snap.quality)}
            </span>
          </>
        }
      >
        <QualityItems snap={snap} />
      </ToolbarMenu>
      {snap.audioHost && (
        <ToolbarButton label={audioLabel} onClick={onAudio}>
          {audioIcon}
        </ToolbarButton>
      )}
      {document.fullscreenEnabled && (
        <ToolbarButton label={fullscreenLabel} onClick={onFullscreen}>
          {fullscreenIcon}
        </ToolbarButton>
      )}
    </div>
  );
}

// 执行一次请求：期间 busy，失败时提示。
function useRequest() {
  const [busy, setBusy] = useState(false);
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
  return { busy, run };
}

function DisplayItems({ snap }: { snap: DesktopSnapshot }) {
  const { client } = usePortal();
  const store = desktop(client);
  return (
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
  );
}

async function clipboardAction(f: () => Promise<boolean>, done: string) {
  if (await f()) toast.success(done);
  else toast.error(m.desktop_clipboard_failed());
}

// 剪贴板：Host 支持时才有。
function ClipboardItems({ canSend }: { canSend: boolean }) {
  const { client } = usePortal();
  const clipboard = desktopClipboard(client);
  const snap = useSyncExternalStore(clipboard.subscribe, clipboard.getSnapshot);
  return (
    <>
      <DropdownMenuItem
        disabled={!snap.hasRemote}
        onClick={() =>
          clipboardAction(
            () => clipboard.copyToLocal(),
            m.desktop_clipboard_copied(),
          )
        }
      >
        <ClipboardCopyIcon />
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
        <ClipboardPasteIcon />
        {m.desktop_clipboard_send()}
      </DropdownMenuItem>
    </>
  );
}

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

// “Win + 下一个按键”借用粘滞修饰键：下一次按键或点击时带上 Win。
function ShortcutItems({ mods }: { mods: StickyMods }) {
  const { client, state } = usePortal();
  const input = desktopInput(client);
  const modState = useSyncExternalStore(mods.subscribe, mods.getSnapshot);
  const winHeld = modState.meta !== "off";
  const send = (keys: string[]) => {
    for (const k of keys) input.key(k, true);
    for (const k of keys.toReversed()) input.key(k, false);
  };
  return (
    <>
      {SHORTCUTS.filter((s) => !s.os || s.os === state.hostOs).map((s) => (
        <DropdownMenuItem key={s.hint} onClick={() => send(s.keys)}>
          {s.label()}
          <DropdownMenuShortcut>{s.hint}</DropdownMenuShortcut>
        </DropdownMenuItem>
      ))}
      <DropdownMenuSeparator />
      <DropdownMenuItem
        onClick={() => (winHeld ? mods.clearMod("meta") : mods.tap("meta"))}
      >
        {winHeld
          ? m.desktop_shortcut_win_cancel()
          : m.desktop_shortcut_win_next()}
      </DropdownMenuItem>
    </>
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

// 画质与模式：所有人都能看到，只有 Driver 能改。Host 没有推送过模式（旧版）时不显示模式。
// 编码偏好与各单项在设置的 Desktop 页。
function QualityItems({ snap }: { snap: DesktopSnapshot }) {
  const { client, state } = usePortal();
  const store = desktop(client);
  const { busy, run } = useRequest();
  const canSet = !!state.driver?.you && state.rtc === "connected";
  const mode = snap.stream
    ? displayMode(snap.stream, snap.receive, presetCaps(snap))
    : null;
  return (
    <>
      <DropdownMenuGroup>
        <DropdownMenuLabel>
          {canSet ? m.desktop_quality() : m.desktop_quality_driver_only()}
        </DropdownMenuLabel>
        <DropdownMenuRadioGroup
          value={snap.quality}
          onValueChange={(v) => {
            const q = v as Quality;
            if (q !== snap.quality) void run(() => store.setQuality(q));
          }}
        >
          {QUALITIES.map((q) => (
            <DescribedItem
              key={q}
              value={q}
              disabled={!canSet || busy}
              label={qualityName(q)}
              description={qualityDescription(q)}
            />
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
                if (v !== "custom" && v !== mode)
                  void run(() => store.setMode(v as StreamMode));
              }}
            >
              {streamModes(snap.highQualityHost).map((md) => (
                <DescribedItem
                  key={md}
                  value={md}
                  disabled={!canSet || busy}
                  label={modeName(md)}
                  description={modeDescription(md)}
                />
              ))}
              <DropdownMenuRadioItem
                value="custom"
                closeOnClick
                onClick={() => openSettings("desktop")}
              >
                {m.desktop_mode_custom()}
              </DropdownMenuRadioItem>
            </DropdownMenuRadioGroup>
          </DropdownMenuGroup>
        </>
      )}
    </>
  );
}

function DescribedItem({
  value,
  disabled,
  label,
  description,
}: {
  value: string | number;
  disabled: boolean;
  label: string;
  description: string;
}) {
  return (
    <DropdownMenuRadioItem value={value} disabled={disabled}>
      <div className="flex flex-col">
        <span>{label}</span>
        <span className="text-xs text-muted-foreground">{description}</span>
      </div>
    </DropdownMenuRadioItem>
  );
}

// 输入权：申请、让出与当前 Driver。
function DriverControls({ requested }: { requested: boolean }) {
  const { client, state } = usePortal();
  const store = desktop(client);
  const { busy, run } = useRequest();
  const driver = state.driver;

  // 顶栏已经标出 Access Level。
  if (state.access !== AccessLevel.FULL) return null;
  if (!driver || state.rtc !== "connected") return null;

  if (driver.you) {
    return (
      <>
        {driver.inputUnavailable ? (
          <Badge variant="destructive">{m.desktop_input_unavailable()}</Badge>
        ) : (
          // 小屏放不下：“让出控制”已经说明了。
          <Badge className="hidden lg:inline-flex">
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
