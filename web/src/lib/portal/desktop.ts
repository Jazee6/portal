// Desktop：显示器列表、观看哪个显示器、输入权申请、编码偏好。视频本身是 PortalClient 的视频轨。
// 只在 Desktop 视图打开期间观看（start / stop 计数），其余时间不占用带宽；每次 P2P 连通（含续连）后先上报编码，再重新拉取并观看。
import { Capability, ErrorCode } from "@portal/proto/common";
import {
  AudioBitRate,
  type Display,
  type DriverRequested,
  Quality,
} from "@portal/proto/control";
import type { PortalClient } from "./client";
import {
  av1Supported,
  type CodecPreference,
  hevcHdrSupported,
  hevcSupported,
  reportedCodecs,
} from "./codecs";
import {
  DEFAULT_RECEIVE,
  type EncodeSettings,
  encodeMode,
  normalizeEncode,
  presetEncode,
  type LowJitterParts,
  type PresetCaps,
  pickLowJitterParts,
  presetReceive,
  type ReceiveSettings,
  type StreamMode,
  sameReceive,
} from "./stream-mode";
import { webcodecsSupported } from "./webcodecs/renderer";
import {
  webcodecsReceiver,
  type WebCodecsReceiver,
} from "./webcodecs/receiver";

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
  // 能否硬件解码 HEVC Main10 PQ（HDR）；查询完成之前为 null。
  hevc: boolean | null;
  // 能否硬件解码 SDR 的 HEVC Main；查询完成之前为 null。
  hevcSdr: boolean | null;
  // 屏幕能显示 HDR（dynamic-range: high）；不是时不上报 HEVC Main10（见 reportCodecs）。
  hdrScreen: boolean;
  // 正在接收的编码（MIME 类型），没有在看时为 null。
  codec: string | null;
  // 编码侧单项（模式），所有显示器共用，只有 Driver 能改；Host 没有推送过（旧版）时为 null，不显示模式。
  stream: EncodeSettings | null;
  // 本 Controller 的接收侧单项，只保存在内存中。
  receive: ReceiveSettings;
  // 接收侧改过、和当前模式的预设不一致：Driver 切换模式时不跟着改。
  receiveCustom: boolean;
  // 接收路径 B 是否可用：浏览器支持（查询完成之前为 null；用起来失败后改为 false），并且 Host 推送了支持信号。
  webcodecs: boolean | null;
  webcodecsHost: boolean;
  // Host 支持高画质的单项（编码缓冲约 0.5 秒、码率上限翻倍、不降分辨率）；为假时不提供高画质模式。
  highQualityHost: boolean;
  // Host 支持 4:4:4 色度补清（目前只有 Windows）；为假时面板不显示这一项，高画质也不开它。
  chroma444Host: boolean;
  // Host 支持 HDR（有 HEVC Main10 硬件编码器）；为假时面板不显示这一项，高画质也不开它。
  hdrHost: boolean;
  // 正在看的显示器是否真的在用 HDR 编码；没开 HDR、没在看或旧版 Host 时为 undefined。
  hdrActive: boolean | undefined;
  // Host 确认开始观看 displayId 的时刻（performance.now()）；还没确认时为 null。
  watchedAt: number | null;
  // Host 转发 System Audio（StreamSettingsChanged.audio）；为假时不显示静音按钮和音频码率上限。
  audioHost: boolean;
  // System Audio 的码率上限，所有收听者共用，只有 Driver 能改。
  audioBitRate: AudioBitRate;
  // 本 Controller 把 System Audio 静音了，保存在 localStorage 里。
  audioMuted: boolean;
}

// presetCaps 是预设里取决于两端能力的部分（见 PresetCaps）。
export function presetCaps(s: DesktopSnapshot): PresetCaps {
  return {
    chroma444: s.chroma444Host,
    webcodecs: s.webcodecs === true && s.webcodecsHost,
    hdr: s.hdrHost,
    hdrView: s.hevc === true && s.hdrScreen && s.hdrActive !== false,
  };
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
    hevc: null,
    hevcSdr: null,
    hdrScreen: hdrMedia()?.matches ?? false,
    codec: null,
    stream: null,
    receive: DEFAULT_RECEIVE,
    receiveCustom: false,
    webcodecs: null,
    webcodecsHost: false,
    highQualityHost: false,
    chroma444Host: false,
    hdrHost: false,
    hdrActive: undefined,
    watchedAt: null,
    audioHost: false,
    audioBitRate: AudioBitRate.AUDIO_BIT_RATE_96K,
    audioMuted: loadAudioMuted(),
  };
  private listeners = new Set<() => void>();
  private requestListeners = new Set<DriverRequestListener>();
  private active = 0;
  private usable = false;
  // Host 上当前在看的显示器（"" 表示没有）。
  private watching = "";
  // Host 确认过、正在发送的显示器。
  private acked = "";
  private syncSeq = 0;
  // 本次连通后的编码上报；WatchDisplay 要等它完成，Host 才能一开始就按正确的编码打开采集。
  private reported: Promise<void> = Promise.resolve();
  private readonly av1 = av1Supported();
  private readonly hevc = hevcHdrSupported();
  private readonly hevcSdr = hevcSupported();
  private codecTimer: ReturnType<typeof setInterval> | undefined;
  private readonly rx: WebCodecsReceiver;
  private failListeners = new Set<() => void>();
  private watchFailListeners = new Set<() => void>();

  constructor(private readonly client: PortalClient) {
    void this.av1.then((av1) => this.patch({ av1 }));
    void this.hevcSdr.then((hevcSdr) => this.patch({ hevcSdr }));
    // 能否显示 HDR 影响高画质的接收路径（见 PresetCaps）。
    void this.hevc.then((hevc) => {
      this.patch({ hevc });
      this.followPreset();
    });
    // 全局监听会一直钉住这个实例（和 PortalClient）：dispose 时摘掉。
    const onHdr = (e: MediaQueryListEvent) => {
      this.patch({ hdrScreen: e.matches });
      this.followPreset();
      if (this.usable) this.reported = this.reportCodecs();
    };
    const media = hdrMedia();
    media?.addEventListener("change", onHdr);
    client.onDispose(() => {
      media?.removeEventListener("change", onHdr);
      clearInterval(this.codecTimer);
      this.codecTimer = undefined;
    });
    this.rx = webcodecsReceiver(client);
    void webcodecsSupported().then((ok) => {
      if (this.snapshot.webcodecs !== null) return;
      this.patch({ webcodecs: ok });
      this.followPreset();
    });
    // 路径 B 用不了（不支持的编码、GPU 设备丢失等）：这次会话里回落到 <video>，不再提供这条路径。
    this.rx.onFailure((reason) => {
      console.warn("WebCodecs receive path failed:", reason);
      this.patch({ webcodecs: false });
      if (!this.snapshot.receive.webcodecs) return;
      // 高画质的预设随之改回 <video>，所以这样改不算自定义。
      this.setReceive({ ...this.snapshot.receive, webcodecs: false });
      for (const l of this.failListeners) l();
    });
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
      } else if (e.case === "streamSettingsChanged") {
        if (e.value.webcodecsReceive !== this.snapshot.webcodecsHost)
          this.patch({ webcodecsHost: e.value.webcodecsReceive });
        if (e.value.highQuality !== this.snapshot.highQualityHost)
          this.patch({ highQualityHost: e.value.highQuality });
        if (e.value.chroma444 !== this.snapshot.chroma444Host)
          this.patch({ chroma444Host: e.value.chroma444 });
        if (e.value.hdr !== this.snapshot.hdrHost)
          this.patch({ hdrHost: e.value.hdr });
        if (e.value.hdrActive !== this.snapshot.hdrActive)
          this.patch({ hdrActive: e.value.hdrActive });
        const audioBitRate =
          e.value.settings?.audioBitRate || AudioBitRate.AUDIO_BIT_RATE_96K;
        if (
          e.value.audio !== this.snapshot.audioHost ||
          audioBitRate !== this.snapshot.audioBitRate
        )
          this.patch({ audioHost: e.value.audio, audioBitRate });
        this.onStreamSettings(normalizeEncode(e.value.settings));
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

  // 接收路径 B 中途失败、已回落到 <video>（画面组件据此提示一次）。
  onWebCodecsFailed(listener: () => void): () => void {
    this.failListeners.add(listener);
    return () => this.failListeners.delete(listener);
  }

  // 切换显示器失败（画面组件据此提示）。
  onWatchFailed(listener: () => void): () => void {
    this.watchFailListeners.add(listener);
    return () => this.watchFailListeners.delete(listener);
  }

  // 接收路径 B 的解码器与渲染器（画面组件从这里取帧）。
  get webcodecsReceiver(): WebCodecsReceiver {
    return this.rx;
  }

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

  // 切换模式（仅 Driver）：自己的接收侧一起改，再把编码侧交给 Host（结果以 StreamSettingsChanged 推送）。
  async setMode(mode: StreamMode): Promise<void> {
    const caps = presetCaps(this.snapshot);
    const { receive, receiveCustom } = this.snapshot;
    this.setReceiveState(presetReceive(mode, caps), false);
    try {
      await this.setStreamSettings(presetEncode(mode, caps));
    } catch (e) {
      // 失去 Driver、超时：编码侧没变，接收侧也改回去。
      this.setReceiveState(receive, receiveCustom);
      throw e;
    }
  }

  // 修改编码侧单项（仅 Driver）。结果以 StreamSettingsChanged 推送。
  async setStreamSettings(settings: EncodeSettings): Promise<void> {
    const r = await this.client.request({
      request: { case: "setStreamSettings", value: { settings } },
    });
    if (r.result.case !== "ack") throw desktopError(r.result);
  }

  // 修改 System Audio 的码率上限（仅 Driver）。编码侧其他单项原样带上，Host 只改音频，不重新采集画面。
  async setAudioBitRate(audioBitRate: AudioBitRate): Promise<void> {
    const { stream } = this.snapshot;
    if (!stream) return;
    const r = await this.client.request({
      request: {
        case: "setStreamSettings",
        value: { settings: { ...stream, audioBitRate } },
      },
    });
    if (r.result.case !== "ack") throw desktopError(r.result);
  }

  // 本 Controller 静音或取消静音（任何人都能改）。所有收听者都静音时 Host 停止采集音频。
  setAudioMuted(audioMuted: boolean): void {
    if (audioMuted === this.snapshot.audioMuted) return;
    this.patch({ audioMuted });
    try {
      localStorage.setItem(AUDIO_MUTED_KEY, audioMuted ? "1" : "0");
    } catch {
      // 隐私模式等：只在这次会话里生效。
    }
    if (this.usable) void this.reportReceive();
  }

  // 修改本 Controller 的接收侧单项（任何人都能改）。和当前模式的预设不一致时记为自定义。
  setReceive(receive: ReceiveSettings): void {
    const caps = presetCaps(this.snapshot);
    const mode = this.snapshot.stream && encodeMode(this.snapshot.stream, caps);
    const custom = !mode || !sameReceive(receive, presetReceive(mode, caps));
    this.setReceiveState(receive, custom);
  }

  // Host 推送了新的编码侧单项：对应某个预设、而接收侧没有自定义时，接收侧跟着这个预设走。
  private onStreamSettings(stream: EncodeSettings) {
    this.patch({ stream });
    this.followPreset();
  }

  // 接收侧没有自定义时，按当前模式的预设设定（能力查询完成后预设可能变化，如高画质改走接收路径 B）。
  private followPreset() {
    const { stream, receiveCustom } = this.snapshot;
    if (!stream || receiveCustom) return;
    const caps = presetCaps(this.snapshot);
    const mode = encodeMode(stream, caps);
    if (mode) this.setReceiveState(presetReceive(mode, caps), false);
  }

  private setReceiveState(receive: ReceiveSettings, receiveCustom: boolean) {
    const prev = this.snapshot.receive;
    const changed = !sameReceive(receive, prev);
    this.patch({ receive, receiveCustom });
    if (!changed) return;
    const parts = lowJitterParts();
    this.client.setJitterBufferTarget(
      receive.lowLatencyJitter && parts.target ? 0 : null,
    );
    this.rx.setEnabled(receive.webcodecs);
    if (!this.usable) return;
    const sent = this.reportReceive();
    // 切回 <video>：原生解码器没见过最近的关键帧。等 Host 改回响应 PLI 之后再主动要一个，比等浏览器的 PLI 快。
    if (prev.webcodecs && !receive.webcodecs) {
      void sent.then(() =>
        this.client
          .request({ request: { case: "requestKeyframe", value: {} } })
          .catch(() => {}),
      );
    }
  }

  // 把接收侧单项告诉 Host（只对当前 P2P 连接有效，每次连通后重新发送）。
  private async reportReceive(): Promise<void> {
    try {
      // 旧版 Host 不认识这个请求，返回错误，只在本地生效。
      await this.client.request({
        request: {
          case: "setReceiveOptions",
          value: {
            lowLatencyJitterBuffer:
              this.snapshot.receive.lowLatencyJitter &&
              lowJitterParts().playout,
            webcodecs: this.snapshot.receive.webcodecs,
            audioMuted: this.snapshot.audioMuted,
          },
        },
      });
    } catch {
      // 断线：重新连通后再发送。
    }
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
    // 换了显示器：等 Host 重新确认。
    const watchedAt =
      p.displayId !== undefined && p.displayId !== this.snapshot.displayId
        ? null
        : this.snapshot.watchedAt;
    this.snapshot = { ...this.snapshot, watchedAt, ...p };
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
      this.watching = this.acked = "";
      if (
        this.snapshot.watchedAt !== null ||
        this.snapshot.hdrActive !== undefined
      )
        this.patch({ watchedAt: null, hdrActive: undefined });
      if (this.snapshot.requested) this.patch({ requested: false });
    }
    if (usable && !this.usable) {
      this.rx.refreshCodecs();
      this.reported = this.reportCodecs();
      // 新连接上 Host 按默认处理，只有不是默认值时需要重新发送。
      if (
        !sameReceive(this.snapshot.receive, DEFAULT_RECEIVE) ||
        this.snapshot.audioMuted
      )
        void this.reportReceive();
      void this.refresh();
    }
    this.usable = usable;
    this.pollCodec();
  }

  private async reportCodecs(): Promise<void> {
    // HEVC Main10 只在屏幕能显示 HDR 时上报：SDR 屏幕上浏览器把 PQ 映射成 SDR 时高光压缩得很重，
    // SDR 内容（100–200 尼特）只到 135–187 / 255，比直接看 SDR 流暗得多（2026-12-13 Chrome 159 实测）。
    const hevcHdr = (await this.hevc) && this.snapshot.hdrScreen;
    const value = reportedCodecs(this.snapshot.codecPreference, {
      av1: await this.av1,
      hevc: await this.hevcSdr,
      hevcHdr,
    });
    try {
      // 旧版 Host 不认识这个请求，返回错误，按只用 H.264 处理；认识这个请求的旧版 Host 忽略 H265_MAIN 与 preferred。
      await this.client.request({
        request: { case: "setVideoCodecs", value },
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

  private notifyWatchFailed() {
    for (const l of this.watchFailListeners) l();
  }

  // 让 Host 上的观看状态与视图一致。
  private async sync(): Promise<void> {
    if (!this.usable) return;
    await this.reported;
    if (!this.usable) return;
    const want = this.active > 0 ? this.snapshot.displayId : "";
    if (want === this.watching) {
      // 很快切走又切回来：Host 一直在发这个显示器。
      if (want && want === this.acked && this.snapshot.watchedAt === null)
        this.patch({ watchedAt: performance.now() });
      return;
    }
    this.watching = want;
    // 快速连续切屏：只有最后一次请求的结果算数。
    const seq = ++this.syncSeq;
    this.pollCodec();
    try {
      const r = await this.client.request({
        request: { case: "watchDisplay", value: { displayId: want } },
      });
      if (r.result.case === "ack") this.acked = want;
      if (seq !== this.syncSeq) return;
      if (r.result.case === "ack") {
        if (want && want === this.snapshot.displayId)
          this.patch({ watchedAt: performance.now() });
      }
      const unsupported =
        r.result.case === "error" &&
        r.result.value.code === ErrorCode.CAPABILITY_DISABLED;
      if (unsupported !== this.snapshot.unsupported)
        this.patch({ unsupported });
      if (r.result.case !== "ack" && this.watching === want) {
        // Host 仍在发原来的显示器：回到它，不停在骨架屏上。
        const back = this.snapshot.displays.some((d) => d.id === this.acked)
          ? this.acked
          : "";
        this.watching = this.acked = back;
        if (back) this.patch({ displayId: back, watchedAt: performance.now() });
        if (want && !unsupported) this.notifyWatchFailed();
      }
    } catch {
      if (seq === this.syncSeq && this.watching === want) {
        this.watching = this.acked = "";
        // 断线会自动重来，超时才需要提示。
        if (want && this.usable) this.notifyWatchFailed();
      }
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

// 低延迟抖动缓冲实际开哪几部分（见 stream-mode.ts 的 pickLowJitterParts），按本浏览器与调试开关。
function lowJitterParts(): LowJitterParts {
  let v: string | null = null;
  try {
    v = localStorage.getItem("portal.lowJitter");
  } catch {
    // 隐私模式等：按默认。
  }
  return pickLowJitterParts(v, navigator.userAgent);
}

const AUDIO_MUTED_KEY = "portal.audioMuted";

function loadAudioMuted(): boolean {
  try {
    return localStorage.getItem(AUDIO_MUTED_KEY) === "1";
  } catch {
    return false;
  }
}

// 屏幕是否能显示 HDR；没有 matchMedia（测试环境等）时为 undefined。
function hdrMedia(): MediaQueryList | undefined {
  return globalThis.matchMedia?.("(dynamic-range: high)");
}
