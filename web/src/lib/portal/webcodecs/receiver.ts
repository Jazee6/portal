// 接收路径 B 的主线程一侧：在视频接收端挂上 RTCRtpScriptTransform（worker 见 ./worker.ts），
// 把 worker 解出的帧交给画面组件，把关键帧请求经 control 发给 Host（RequestKeyframe）。
// 每次 P2P 连通是新的接收端；挂上之后不再摘下，切回路径 A 时让 worker 原样写回（passthrough）。
import type { PortalClient } from "../client";
import type {
  DecodeStats,
  ReceiveMode,
  ToMain,
  ToWorker,
  TransformOptions,
} from "./messages";
import { STALL_CHECK_MS, StallWatch } from "./gate";

// aux 为真时是色度辅助轨（4:4:4）的帧，rtp 与主视频轨用同一个时钟（见 ./chroma.ts）。
export type FrameListener = (
  frame: VideoFrame,
  rtp: number,
  aux: boolean,
) => void;

// 视频接收端上的 transform：没挂（none）、原样写回（passthrough，开过路径 B 又关掉的连接），或自己解码（decode）。
export type TransformState = "none" | "passthrough" | "decode";

export interface WebCodecsStats extends DecodeStats {
  // 当前解码器的 codec 字符串，还没配置时为 null。
  codec: string | null;
  lastError: string | null;
}

const EMPTY_STATS: WebCodecsStats = {
  decoded: 0,
  dropped: 0,
  errors: 0,
  keyframeRequests: 0,
  codec: null,
  lastError: null,
};

export class WebCodecsReceiver {
  private worker: Worker | null = null;
  private receiver: RTCRtpReceiver | null = null;
  private port: MessagePort | null = null;
  // 色度辅助轨的接收端与 transform（Host 带了辅助视频段时才有），和主视频轨一样挂上之后不摘。
  private auxReceiver: RTCRtpReceiver | null = null;
  private auxPort: MessagePort | null = null;
  private enabled = false;
  private frameListener: FrameListener | null = null;
  private failListeners = new Set<(reason: string) => void>();
  private stats: WebCodecsStats = EMPTY_STATS;
  // worker 发来的消息数（有帧到达就有消息），看门狗据此判断是否还有帧到达 worker。
  private heard = 0;
  private watchdog: ReturnType<typeof setInterval> | undefined;

  constructor(private readonly client: PortalClient) {
    client.onDispose(() => {
      this.frameListener = null;
      clearInterval(this.watchdog);
      this.port = this.auxPort = null;
      this.worker?.terminate();
      this.worker = null;
    });
    client.onVideo(() => this.onVideo());
    // 视频轨可能早于这里就到了（Desktop 之前先打开了别的视图）。
    this.onVideo();
  }

  // 打开或关闭自己解码。关闭时 Host 那边要先改回响应 PLI（由调用方发 SetReceiveOptions），再请求关键帧。
  setEnabled(on: boolean): void {
    if (on === this.enabled) return;
    this.enabled = on;
    this.stats = EMPTY_STATS;
    clearInterval(this.watchdog);
    if (on) this.startWatchdog();
    this.apply();
  }

  // 收包在涨但没有帧到达 worker 时请求关键帧（见 StallWatch）。
  private startWatchdog() {
    let watch = new StallWatch();
    let watched: RTCRtpReceiver | null = null;
    this.watchdog = setInterval(() => {
      const r = this.receiver;
      if (!r || !this.port) return;
      if (r !== watched) {
        watched = r;
        watch = new StallWatch();
      }
      const w = watch;
      const heard = this.heard;
      void r.getStats().then(
        (stats) => {
          let packets = 0;
          stats.forEach((s) => {
            if (s.type === "inbound-rtp") packets += s.packetsReceived ?? 0;
          });
          if (w.check(packets, heard) && this.enabled && r === this.receiver)
            this.requestKeyframe();
        },
        () => {},
      );
    }, STALL_CHECK_MS);
  }

  private requestKeyframe() {
    void this.client
      .request({ request: { case: "requestKeyframe", value: {} } })
      .catch(() => {});
  }

  // 画面组件接收解出的帧；同一时刻只有一个组件。没有组件时帧直接丢掉。
  setFrameListener(l: FrameListener | null): void {
    this.frameListener = l;
  }

  // 路径 B 用不了（不支持的编码、GPU 设备丢失等），调用方回落到 <video>。
  onFailure(l: (reason: string) => void): () => void {
    this.failListeners.add(l);
    return () => this.failListeners.delete(l);
  }

  fail(reason: string): void {
    for (const l of this.failListeners) l(reason);
  }

  // P2P 连通后调用：挂 transform 时（ontrack）接收端可能还没有协商出的编码表，这时补发给 worker。
  refreshCodecs(): void {
    if (this.port && this.receiver)
      this.send({ type: "codecs", codecs: codecMap(this.receiver) });
    if (this.auxPort && this.auxReceiver)
      this.sendAux({ type: "codecs", codecs: codecMap(this.auxReceiver) });
  }

  getStats(): WebCodecsStats {
    return this.stats;
  }

  transformState(): TransformState {
    if (!this.port) return "none";
    return this.enabled ? "decode" : "passthrough";
  }

  private onVideo() {
    const r = this.client.getVideoReceiver();
    const a = this.client.getAuxReceiver();
    if (r === this.receiver && a === this.auxReceiver) return;
    // 新连接上的接收端：旧的 transform 随旧连接一起没了。
    // 旧端口不主动关：已经投递、还没派发的 VideoFrame 会随之丢失而无法 close。
    // 旧连接的 worker 读完后会关掉它那一端，在此之前到达的帧在监听里关掉。
    if (r !== this.receiver) {
      this.receiver = r;
      this.port = null;
    }
    if (a !== this.auxReceiver) {
      this.auxReceiver = a;
      this.auxPort = null;
    }
    this.apply();
  }

  private apply() {
    const mode: ReceiveMode = this.enabled ? "decode" : "passthrough";
    const r = this.receiver;
    if (r && this.port) {
      this.send({ type: "codecs", codecs: codecMap(r) });
      this.send({ type: "mode", mode });
    } else if (r && this.enabled) {
      // 没打开过路径 B 的连接不挂 transform，不影响路径 A。
      this.port = this.attach(r, mode, false);
    }
    const a = this.auxReceiver;
    if (a && this.auxPort) {
      this.sendAux({ type: "codecs", codecs: codecMap(a) });
      this.sendAux({ type: "mode", mode });
    } else if (a && this.enabled && this.port) {
      this.auxPort = this.attach(a, mode, true);
    }
  }

  // attach 在接收端挂上 transform，返回与 worker 通信的端口；失败时（主视频轨）让路径 B 回落。
  private attach(
    r: RTCRtpReceiver,
    mode: ReceiveMode,
    aux: boolean,
  ): MessagePort | null {
    let ch: MessageChannel | null = null;
    try {
      if (!this.worker) {
        const w = new Worker(new URL("./worker.ts", import.meta.url), {
          type: "module",
        });
        // 加载失败（404、被 CSP 拦截）不会抛错，只有 error 事件。
        w.addEventListener("error", (e) => this.fail(`worker: ${e.message}`));
        w.addEventListener("messageerror", () =>
          this.fail("worker messageerror"),
        );
        this.worker = w;
      }
      const port = (ch = new MessageChannel()).port1;
      port.addEventListener("message", (e: MessageEvent<ToMain>) => {
        if (port !== (aux ? this.auxPort : this.port)) {
          if (e.data.type === "frame") e.data.frame.close();
          return;
        }
        if (aux) this.onAuxMessage(e.data);
        else this.onMessage(e.data);
      });
      port.start();
      const options: TransformOptions = {
        port: ch.port2,
        mode,
        codecs: codecMap(r),
        aux,
      };
      r.transform = new RTCRtpScriptTransform(this.worker, options, [ch.port2]);
      return ch.port1;
    } catch (e) {
      ch?.port1.close();
      ch?.port2.close();
      if (aux) console.warn("chroma aux transform failed:", e);
      else this.fail(String(e));
      return null;
    }
  }

  private onAuxMessage(m: ToMain) {
    if (m.type !== "frame") return;
    if (this.enabled && this.frameListener)
      this.frameListener(m.frame, m.rtp, true);
    else m.frame.close();
  }

  private send(m: ToWorker) {
    this.port?.postMessage(m);
  }

  private sendAux(m: ToWorker) {
    this.auxPort?.postMessage(m);
  }

  private onMessage(m: ToMain) {
    this.heard++;
    switch (m.type) {
      case "frame":
        if (this.enabled && this.frameListener)
          this.frameListener(m.frame, m.rtp, false);
        else m.frame.close();
        break;
      case "keyframe":
        this.requestKeyframe();
        break;
      case "codec":
        this.stats = { ...this.stats, codec: m.codec };
        break;
      case "error":
        this.stats = { ...this.stats, lastError: m.message };
        break;
      case "unsupported":
        this.fail(`unsupported codec ${m.codec}`);
        break;
      case "stats": {
        const { type: _, ...s } = m;
        this.stats = { ...this.stats, ...s };
        break;
      }
    }
  }
}

// codecMap 取接收端协商出的编码：payload type → MIME 类型（小写）。
function codecMap(r: RTCRtpReceiver): Record<number, string> {
  const out: Record<number, string> = {};
  try {
    for (const c of r.getParameters().codecs) {
      if (c.payloadType !== undefined)
        out[c.payloadType] = c.mimeType.toLowerCase();
    }
  } catch {
    // 还没协商：worker 用帧 metadata 里的 mimeType，或等下一次更新。
  }
  return out;
}

const receivers = new WeakMap<PortalClient, WebCodecsReceiver>();

export function webcodecsReceiver(client: PortalClient): WebCodecsReceiver {
  let r = receivers.get(client);
  if (!r) {
    r = new WebCodecsReceiver(client);
    receivers.set(client, r);
  }
  return r;
}
