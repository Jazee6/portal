import type { ShellSession } from "@portal/proto/control";
import { FitAddon } from "@xterm/addon-fit";
import { WebLinksAddon } from "@xterm/addon-web-links";
import { WebglAddon } from "@xterm/addon-webgl";
import { type ITheme, Terminal } from "@xterm/xterm";
import "@xterm/xterm/css/xterm.css";
import { useEffect, useRef, useState } from "react";
import {
  KeyBarFrame,
  KeyButton,
  KeyRow,
  ModButton,
} from "@/components/key-bar";
import { usePortal } from "@/components/portal-context";
import { useKeyboardInset } from "@/hooks/use-keyboard-inset";
import { useCoarsePointer } from "@/hooks/use-media-query";
import { shellSessions } from "@/lib/portal/shell";
import {
  type Arrow,
  arrowSequence,
  type ShellMods,
  withMods,
} from "@/lib/portal/shell-keys";
import { ShellReplay } from "@/lib/portal/shell-replay";
import { StickyMods } from "@/lib/portal/touch";
import { terminalFontSizePreference } from "@/lib/preferences";

// 最近一次测得的终端尺寸，新建 Shell Session 时作为初始尺寸。
export const lastSize = { cols: 80, rows: 24 };

const REPORT_DELAY_MS = 150;
// shell:* 通道上单条消息的上限，两个方向相同。
const MAX_CHUNK = 16 * 1024;
const REATTACH_DELAY_MS = 1000;
const REATTACH_MAX_MS = 30_000;
// 接入保持这么久之后再断开，重连间隔从头算。
const STABLE_MS = 10_000;
// 发送缓冲的上水位与排队上限（粘贴的内容）。
const SEND_HIGH_WATER = 256 * 1024;
const MAX_QUEUED = 8 << 20;

// xterm 只认 rgb/hex：把主题变量（oklch）画到 1×1 画布上读回。
function themeColor(css: string): string {
  const canvas = document.createElement("canvas");
  canvas.width = canvas.height = 1;
  const ctx = canvas.getContext("2d", { willReadFrequently: true });
  if (!ctx) return css;
  ctx.fillStyle = css;
  ctx.fillRect(0, 0, 1, 1);
  const [r, g, b, a] = ctx.getImageData(0, 0, 1, 1).data;
  return `rgba(${r}, ${g}, ${b}, ${(a ?? 255) / 255})`;
}

function terminalTheme(): ITheme {
  const css = getComputedStyle(document.documentElement);
  const v = (name: string) => css.getPropertyValue(name).trim();
  const background = themeColor(v("--background"));
  const foreground = themeColor(v("--foreground"));
  return {
    background,
    foreground,
    cursor: foreground,
    cursorAccent: background,
    selectionBackground: themeColor(
      `color-mix(in oklch, ${v("--foreground")} 25%, transparent)`,
    ),
  };
}

function heldMods(mods: StickyMods): ShellMods {
  const s = mods.getSnapshot();
  return { ctrl: s.ctrl !== "off", alt: s.alt !== "off" };
}

const ARROWS: [Arrow, string][] = [
  ["left", "←"],
  ["up", "↑"],
  ["down", "↓"],
  ["right", "→"],
];

// 接入一个 Shell Session 的终端：先回放 Host 的回滚缓冲，再接实时输出。
// 显示尺寸取本机可容纳的尺寸与 Shell Session 当前尺寸（所有接入者的最小值）中的较小者。
export function ShellTerminal({ session }: { session: ShellSession }) {
  const { client, state } = usePortal();
  const store = shellSessions(client);
  const container = useRef<HTMLDivElement>(null);
  const terminal = useRef<{ term: Terminal; fit: FitAddon } | null>(null);
  const sessionSize = useRef({ cols: session.cols, rows: session.rows });
  // 调整显示尺寸，并在本机尺寸变化时上报（防抖）。force 用于重新接入后补报。
  const layout = useRef<(force?: boolean) => void>(() => {});
  const connected = state.rtc === "connected";
  const sessionId = session.id;
  const coarse = useCoarsePointer();
  const inset = useKeyboardInset();
  // 按键条上的 Ctrl / Alt，作用于下一个输入的字符。
  const [mods] = useState(() => new StickyMods());

  // 终端实例随 Shell Session 创建与销毁。
  useEffect(() => {
    const el = container.current!;
    const term = new Terminal({
      cursorBlink: true,
      fontFamily: getComputedStyle(el).fontFamily,
      fontSize: terminalFontSizePreference.get(),
      scrollback: 10_000,
      // 命令行程序的配色多半按深色背景选（如 PowerShell 的黄色与浅灰），在浅色主题下看不清：自动调到 WCAG AA。
      minimumContrastRatio: 4.5,
      theme: terminalTheme(),
    });
    const fit = new FitAddon();
    term.loadAddon(fit);
    // 默认处理会带上 Referer（页面地址里有 portalId 与 sessionId）：只开 http(s)，且不带来源。
    term.loadAddon(
      new WebLinksAddon((_, uri) => {
        if (/^https?:\/\//i.test(uri))
          window.open(uri, "_blank", "noopener,noreferrer");
      }),
    );
    term.open(el);
    try {
      const webgl = new WebglAddon();
      webgl.onContextLoss(() => webgl.dispose());
      term.loadAddon(webgl);
    } catch {
      // 没有 WebGL 时使用默认渲染器。
    }
    terminal.current = { term, fit };

    let reported = "";
    let timer: ReturnType<typeof setTimeout> | undefined;
    layout.current = (force = false) => {
      const proposed = fit.proposeDimensions();
      if (!proposed || !proposed.cols || !proposed.rows) return;
      const own = {
        cols: Math.max(2, proposed.cols),
        rows: Math.max(1, proposed.rows),
      };
      Object.assign(lastSize, own);
      const host = sessionSize.current;
      const cols = host.cols ? Math.min(own.cols, host.cols) : own.cols;
      const rows = host.rows ? Math.min(own.rows, host.rows) : own.rows;
      if (cols !== term.cols || rows !== term.rows) term.resize(cols, rows);
      const key = `${own.cols}x${own.rows}`;
      if (!force && key === reported) return;
      clearTimeout(timer);
      timer = setTimeout(() => {
        reported = key;
        store.resize(sessionId, own.cols, own.rows);
      }, REPORT_DELAY_MS);
    };
    const observer = new ResizeObserver(() => layout.current());
    observer.observe(el);
    // 深色模式切换时更新配色。
    const themeObserver = new MutationObserver(() => {
      term.options.theme = terminalTheme();
    });
    themeObserver.observe(document.documentElement, {
      attributes: true,
      attributeFilter: ["class"],
    });
    const offFontSize = terminalFontSizePreference.subscribe(() => {
      term.options.fontSize = terminalFontSizePreference.get();
      layout.current();
    });
    term.focus();
    return () => {
      offFontSize();
      clearTimeout(timer);
      observer.disconnect();
      themeObserver.disconnect();
      layout.current = () => {};
      terminal.current = null;
      term.dispose();
    };
  }, [sessionId, store]);

  // Host 推送的尺寸变化。
  useEffect(() => {
    sessionSize.current = { cols: session.cols, rows: session.rows };
    layout.current();
  }, [session.cols, session.rows]);

  // shell:<id> 通道：P2P 连通时接入，续连后重新接入。
  useEffect(() => {
    const t = terminal.current;
    if (!connected || !t) return;
    const { term } = t;
    const encoder = new TextEncoder();
    let disposed = false;
    let dc: RTCDataChannel | null = null;
    let retry: ReturnType<typeof setTimeout> | undefined;
    // 连续被关的次数：Host 反复拒绝（如接入数已满）时逐步拉长重连间隔。
    let failures = 0;
    let openedAt = 0;
    // 等发送缓冲降下来再发的输入。
    let queue: Uint8Array<ArrayBuffer>[] = [];
    let queued = 0;
    let replay = new ShellReplay();

    const flush = () => {
      const c = dc;
      if (!c || c.readyState !== "open") return;
      while (queue.length && c.bufferedAmount < SEND_HIGH_WATER) {
        const b = queue.shift()!;
        queued -= b.length;
        try {
          c.send(b);
        } catch {
          // 通道正在关闭：剩下的输入丢掉。
          queue = [];
          queued = 0;
          return;
        }
      }
    };

    const attach = () => {
      const ch = client.openChannel(`shell:${sessionId}`);
      if (!ch) return;
      dc = ch;
      queue = [];
      queued = 0;
      const rp = (replay = new ShellReplay());
      ch.bufferedAmountLowThreshold = SEND_HIGH_WATER / 4;
      ch.addEventListener("bufferedamountlow", () => {
        if (!disposed && dc === ch) flush();
      });
      ch.addEventListener("open", () => {
        if (disposed || dc !== ch) return;
        openedAt = Date.now();
        // 回放的是完整的回滚缓冲：先清掉上一次接入时的内容。
        term.reset();
        layout.current(true);
      });
      ch.addEventListener("message", (e) => {
        if (disposed || dc !== ch) return;
        if (typeof e.data === "string") rp.text(e.data);
        else if (e.data instanceof ArrayBuffer)
          rp.write(new Uint8Array(e.data), (b, parsed) =>
            term.write(b, parsed),
          );
      });
      ch.addEventListener("close", () => {
        if (disposed || dc !== ch) return;
        dc = null;
        // 接入后用了一阵才断开的不算连续失败。
        failures =
          openedAt && Date.now() - openedAt > STABLE_MS ? 0 : failures + 1;
        openedAt = 0;
        const delay = Math.min(
          REATTACH_MAX_MS,
          REATTACH_DELAY_MS * 2 ** Math.max(0, failures - 1),
        );
        // Host 关闭了通道（输出积压、权限变化或会话结束）：会话仍在就重新接入。
        retry = setTimeout(() => {
          const exists = store
            .getSnapshot()
            .sessions.some((s) => s.id === sessionId);
          if (!disposed && exists) attach();
        }, delay);
      });
    };
    // 大段粘贴按 MAX_CHUNK 切开：浏览器对单条消息的大小有限制（docs/protocol.md §6）。
    // 发送缓冲满时先排队，超过上限的输入丢掉，不让 send 抛错打断通道。
    const send = (b: Uint8Array<ArrayBuffer>) => {
      if (dc?.readyState !== "open") return;
      for (let i = 0; i < b.length; i += MAX_CHUNK) {
        const chunk = b.subarray(i, i + MAX_CHUNK);
        if (queued + chunk.length > MAX_QUEUED) break;
        queue.push(chunk);
        queued += chunk.length;
      }
      flush();
    };
    const onData = term.onData((d) => {
      if (replay.drops(d)) return;
      // 只改单个字符：终端自己的应答、粘贴和输入法的整段文字不受影响。
      const single = [...d].length === 1;
      send(encoder.encode(single ? withMods(d, heldMods(mods)) : d));
      if (single) mods.consume();
    });
    const onBinary = term.onBinary((d) =>
      send(Uint8Array.from(d, (ch) => ch.charCodeAt(0) & 0xff)),
    );
    attach();
    return () => {
      disposed = true;
      clearTimeout(retry);
      onData.dispose();
      onBinary.dispose();
      dc?.close();
    };
  }, [connected, sessionId, client, store, mods]);

  // 当作用户输入，和键盘走同一条路（上面的 onData）。
  const type = (data: string) => terminal.current?.term.input(data);
  const arrow = (a: Arrow) => {
    const term = terminal.current?.term;
    if (!term) return;
    type(
      arrowSequence(a, heldMods(mods), term.modes.applicationCursorKeysMode),
    );
    mods.consume();
  };

  return (
    <div
      className="flex min-h-0 flex-1 flex-col"
      style={{ paddingBottom: inset }}
    >
      <div className="relative min-h-0 flex-1 bg-background">
        <div className="absolute inset-0 p-2 font-mono">
          <div ref={container} className="size-full" />
        </div>
      </div>
      {coarse && (
        <KeyBarFrame>
          <KeyRow>
            <KeyButton onClick={() => type("\x1b")}>Esc</KeyButton>
            <KeyButton onClick={() => type("\t")}>Tab</KeyButton>
            <ModButton mods={mods} mod="ctrl">
              Ctrl
            </ModButton>
            <ModButton mods={mods} mod="alt">
              Alt
            </ModButton>
            {ARROWS.map(([a, label]) => (
              <KeyButton key={a} onClick={() => arrow(a)}>
                {label}
              </KeyButton>
            ))}
            {["|", "/", "-", "~"].map((ch) => (
              <KeyButton key={ch} onClick={() => type(ch)}>
                {ch}
              </KeyButton>
            ))}
          </KeyRow>
        </KeyBarFrame>
      )}
    </div>
  );
}
