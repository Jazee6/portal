// Shell Session 列表：订阅 Host 推送的 ShellSessionsChanged / ShellSessionExited，
// 每次 P2P 连通（含续连）后重新拉取。React 通过 useSyncExternalStore 订阅 snapshot。
import { AccessLevel, ErrorCode } from "@portal/proto/common";
import type { ShellSession } from "@portal/proto/control";
import type { PortalClient } from "./client";

export interface ShellSnapshot {
  // 第一次拉取完成之前为 false。
  loaded: boolean;
  // 还没拉取成功过、最近一次拉取失败（超时、Host 报错）：页面给出重试。
  failed: boolean;
  sessions: ShellSession[];
}

export type ShellExitListener = (sessionId: string, exitCode: number) => void;

// 请求被 Host 拒绝。
export class ShellError extends Error {
  constructor(readonly code: ErrorCode) {
    super(`shell request failed: ${ErrorCode[code]}`);
    this.name = "ShellError";
  }
}

export class ShellSessions {
  private snapshot: ShellSnapshot = {
    loaded: false,
    failed: false,
    sessions: [],
  };
  private listeners = new Set<() => void>();
  private exitListeners = new Set<ShellExitListener>();
  // 上一次是否可用（P2P 已连通且为 Full）。
  private usable = false;

  constructor(private readonly client: PortalClient) {
    client.onControl((m) => {
      if (m.message.case !== "event") return;
      const e = m.message.value.event;
      if (e.case === "shellSessionsChanged") {
        this.set(e.value.sessions);
      } else if (e.case === "shellSessionExited") {
        const { sessionId, exitCode } = e.value;
        this.set(this.snapshot.sessions.filter((s) => s.id !== sessionId));
        for (const l of this.exitListeners) l(sessionId, exitCode);
      }
    });
    client.subscribe(() => this.onState());
    this.onState();
  }

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  };

  getSnapshot = (): ShellSnapshot => this.snapshot;

  onExit(listener: ShellExitListener): () => void {
    this.exitListeners.add(listener);
    return () => this.exitListeners.delete(listener);
  }

  private set(sessions: ShellSession[]) {
    this.snapshot = { loaded: true, failed: false, sessions };
    for (const l of this.listeners) l();
  }

  // 每次变为可用（连通、续连、升为 Full）时重新拉取：期间可能错过了推送。
  private onState() {
    const s = this.client.getState();
    const usable =
      s.phase === "admitted" &&
      s.rtc === "connected" &&
      s.access === AccessLevel.FULL;
    if (usable && !this.usable) void this.refresh();
    this.usable = usable;
  }

  async refresh(): Promise<void> {
    if (this.snapshot.failed) this.patchFailed(false);
    try {
      const r = await this.client.request({
        request: { case: "listShellSessions", value: {} },
      });
      if (r.result.case === "shellSessions")
        return this.set(r.result.value.sessions);
    } catch {
      // 断线时重新连通后会再拉取；仍连通时（超时）交给页面重试。
    }
    if (!this.snapshot.loaded && this.usable) this.patchFailed(true);
  }

  private patchFailed(failed: boolean) {
    this.snapshot = { ...this.snapshot, failed };
    for (const l of this.listeners) l();
  }

  async create(cols: number, rows: number): Promise<ShellSession> {
    const r = await this.client.request({
      request: { case: "createShellSession", value: { cols, rows } },
    });
    if (r.result.case !== "shellSession") throw shellError(r.result);
    const created = r.result.value;
    // ShellSessionsChanged 可能晚于响应到达：先放进列表。
    if (!this.snapshot.sessions.some((s) => s.id === created.id)) {
      this.set([...this.snapshot.sessions, created]);
    }
    return created;
  }

  async end(sessionId: string): Promise<void> {
    const r = await this.client.request({
      request: { case: "endShellSession", value: { sessionId } },
    });
    if (r.result.case !== "ack") throw shellError(r.result);
  }

  // 上报本 Controller 的终端尺寸，失败无需处理（下次变化时会再上报）。
  resize(sessionId: string, cols: number, rows: number): void {
    this.client
      .request({
        request: {
          case: "resizeShellSession",
          value: { sessionId, cols, rows },
        },
      })
      .catch(() => {});
  }
}

function shellError(result: { case: string | undefined; value?: unknown }) {
  const code =
    result.case === "error"
      ? (result.value as { code: ErrorCode }).code
      : ErrorCode.INTERNAL;
  return new ShellError(code);
}

const stores = new WeakMap<PortalClient, ShellSessions>();

export function shellSessions(client: PortalClient): ShellSessions {
  let s = stores.get(client);
  if (!s) {
    s = new ShellSessions(client);
    stores.set(client, s);
  }
  return s;
}
