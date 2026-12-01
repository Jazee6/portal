// Desktop：显示器列表、观看哪个显示器、输入权申请、编码偏好。视频本身是 PortalClient 的视频轨。
// 只在 Desktop 视图打开期间观看（start / stop 计数），其余时间不占用带宽；每次 P2P 连通（含续连）后先上报编码，再重新拉取并观看。
import { Capability, ErrorCode } from "@portal/proto/common";
import {
  type Display,
  type DriverRequested,
  Quality,
} from "@portal/proto/control";
import type { PortalClient } from "./client";
import { av1Supported, type CodecPreference, reportedCodecs } from "./codecs";

// 观看期间读取当前编码的间隔。
const CODEC_POLL_MS = 2000;

export interface DesktopSnapshot {
  // 第一次拉取完成之前为 false。
  loaded: boolean;
  displays: Display[];
  // 正在观看（或打算观看）的显示器。
  displayId: string;
  // 已申请输入权，等待结果。
  requested: boolean;
  // 浏览器不支持 H.264，协商时没有视频段。
  unsupported: boolean;
  // 画质，所有显示器共用，只有 Driver 能改。
  quality: Quality;
  // 本 Controller 的编码偏好，只保存在内存中。
  codecPreference: CodecPreference;
  // 能否硬件解码 AV1；查询完成之前为 null。
  av1: boolean | null;
  // 正在接收的编码（MIME 类型），没有在看时为 null。
  codec: string | null;
}

export type DriverRequestListener = (r: DriverRequested) => void;

export class DesktopError extends Error {
  constructor(readonly code: ErrorCode) {
    super(`desktop request failed: ${ErrorCode[code]}`);
    this.name = "DesktopError";
  }
}

export class Desktop {
  private snapshot: DesktopSnapshot = {
    loaded: false,
    displays: [],
    displayId: "",
    requested: false,
    unsupported: false,
    quality: Quality.AUTO,
    codecPreference: "auto",
    av1: null,
    codec: null,
  };
  private listeners = new Set<() => void>();
  private requestListeners = new Set<DriverRequestListener>();
  private active = 0;
  private usable = false;
  // Host 上当前在看的显示器（"" 表示没有）。
  private watching = "";
  // 本次连通后的编码上报；WatchDisplay 要等它完成，Host 才能一开始就按正确的编码打开采集。
  private reported: Promise<void> = Promise.resolve();
  private readonly av1 = av1Supported();
  private codecTimer: ReturnType<typeof setInterval> | undefined;

  constructor(private readonly client: PortalClient) {
    void this.av1.then((av1) => this.patch({ av1 }));
    client.onControl((m) => {
      if (m.message.case !== "event") return;
      const e = m.message.value.event;
      if (e.case === "displaysChanged") {
        this.setDisplays(e.value.displays);
      } else if (e.case === "driverRequested") {
        for (const l of this.requestListeners) l(e.value);
      } else if (e.case === "driverChanged") {
        if (this.snapshot.requested) this.patch({ requested: false });
      } else if (e.case === "qualityChanged") {
        this.patch({ quality: e.value.quality || Quality.AUTO });
      }
    });
    client.subscribe(() => this.onState());
    this.onState();
  }

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener);
    return () => this.listeners.delete(listener);
  };

  getSnapshot = (): DesktopSnapshot => this.snapshot;

  onDriverRequested(listener: DriverRequestListener): () => void {
    this.requestListeners.add(listener);
    return () => this.requestListeners.delete(listener);
  }

  // Desktop 视图打开时调用，返回的函数在关闭时调用。
  start(): () => void {
    this.active++;
    void this.sync();
    let stopped = false;
    return () => {
      if (stopped) return;
      stopped = true;
      this.active--;
      void this.sync();
    };
  }

  select(displayId: string): void {
    this.patch({ displayId });
    void this.sync();
  }

  async requestDriver(): Promise<void> {
    this.patch({ requested: true });
    try {
      const r = await this.client.request({
        request: { case: "requestDriver", value: {} },
      });
      if (r.result.case !== "ack") throw desktopError(r.result);
    } catch (e) {
      this.patch({ requested: false });
      throw e;
    }
  }

  // 修改画质（仅 Driver）。结果以 QualityChanged 推送。
  async setQuality(quality: Quality): Promise<void> {
    const r = await this.client.request({
      request: { case: "setQuality", value: { quality } },
    });
    if (r.result.case !== "ack") throw desktopError(r.result);
  }

  // 修改本 Controller 的编码偏好，立即重新上报。
  setCodecPreference(codecPreference: CodecPreference): void {
    if (codecPreference === this.snapshot.codecPreference) return;
    this.patch({ codecPreference });
    if (this.usable) this.reported = this.reportCodecs();
  }

  // 让出输入权；to 为空时不交给任何人。
  async releaseDriver(to = ""): Promise<void> {
    const r = await this.client.request({
      request: { case: "releaseDriver", value: { toControllerId: to } },
    });
    if (r.result.case !== "ack") throw desktopError(r.result);
  }

  private patch(p: Partial<DesktopSnapshot>) {
    this.snapshot = { ...this.snapshot, ...p };
    for (const l of this.listeners) l();
  }

  private setDisplays(displays: Display[]) {
    let { displayId } = this.snapshot;
    if (!displays.some((d) => d.id === displayId)) {
      displayId = (displays.find((d) => d.primary) ?? displays[0])?.id ?? "";
    }
    this.patch({ loaded: true, displays, displayId });
    void this.sync();
  }

  private onState() {
    const s = this.client.getState();
    const usable =
      s.phase === "admitted" &&
      s.rtc === "connected" &&
      s.capabilities.includes(Capability.DESKTOP);
    if (!usable) {
      // 新的 PeerConnection 上 Host 没有在发送。
      this.watching = "";
      if (this.snapshot.requested) this.patch({ requested: false });
    }
    if (usable && !this.usable) {
      this.reported = this.reportCodecs();
      void this.refresh();
    }
    this.usable = usable;
    this.pollCodec();
  }

  private async reportCodecs(): Promise<void> {
    const codecs = reportedCodecs(
      this.snapshot.codecPreference,
      await this.av1,
    );
    try {
      // 旧版 Host 不认识这个请求，返回错误，按只用 H.264 处理。
      await this.client.request({
        request: { case: "setVideoCodecs", value: { codecs } },
      });
    } catch {
      // 断线：重新连通后再上报。
    }
  }

  // 观看期间定时读取正在接收的编码。
  private pollCodec() {
    const on = this.usable && this.watching !== "";
    if (!on) {
      clearInterval(this.codecTimer);
      this.codecTimer = undefined;
      if (this.snapshot.codec !== null) this.patch({ codec: null });
      return;
    }
    if (this.codecTimer !== undefined) return;
    const read = async () => {
      const codec = await this.client.videoCodec();
      if (this.codecTimer !== undefined && codec !== this.snapshot.codec)
        this.patch({ codec });
    };
    this.codecTimer = setInterval(() => void read(), CODEC_POLL_MS);
    void read();
  }

  private async refresh(): Promise<void> {
    try {
      const r = await this.client.request({
        request: { case: "listDisplays", value: {} },
      });
      if (r.result.case === "displays")
        this.setDisplays(r.result.value.displays);
    } catch {
      // 断线：重新连通后再拉取。
    }
  }

  // 让 Host 上的观看状态与视图一致。
  private async sync(): Promise<void> {
    if (!this.usable) return;
    await this.reported;
    if (!this.usable) return;
    const want = this.active > 0 ? this.snapshot.displayId : "";
    if (want === this.watching) return;
    this.watching = want;
    this.pollCodec();
    try {
      const r = await this.client.request({
        request: { case: "watchDisplay", value: { displayId: want } },
      });
      if (r.result.case !== "ack" && this.watching === want) this.watching = "";
      const unsupported =
        r.result.case === "error" &&
        r.result.value.code === ErrorCode.CAPABILITY_DISABLED;
      if (unsupported !== this.snapshot.unsupported)
        this.patch({ unsupported });
    } catch {
      if (this.watching === want) this.watching = "";
    }
    this.pollCodec();
  }
}

function desktopError(result: { case: string | undefined; value?: unknown }) {
  const code =
    result.case === "error"
      ? (result.value as { code: ErrorCode }).code
      : ErrorCode.INTERNAL;
  return new DesktopError(code);
}

const stores = new WeakMap<PortalClient, Desktop>();

export function desktop(client: PortalClient): Desktop {
  let s = stores.get(client);
  if (!s) {
    s = new Desktop(client);
    stores.set(client, s);
  }
  return s;
}
