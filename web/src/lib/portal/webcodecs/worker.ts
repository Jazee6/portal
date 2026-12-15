// 接收路径 B 的 worker：RTCRtpScriptTransform 把组好的帧交到这里。
// decode：帧不写回浏览器（原生解码器收不到），送进 VideoDecoder，解出的 VideoFrame 经 port 交给主线程绘制；
// passthrough：原样写回，等同于接收路径 A。从 B 切回 A 时不摘下 transform（各浏览器摘下后能否恢复原生解码不一致），只切到 passthrough。
import type { ToMain, ToWorker, TransformOptions } from "./messages";
import { DecodeGate, decoderCodec, RtpClock } from "./gate";

// tsconfig 只有 DOM lib，worker 里的 RTCTransformEvent 等在这里补上最少的声明。
interface ScriptTransformer {
  readable: ReadableStream<RTCEncodedVideoFrame>;
  writable: WritableStream<RTCEncodedVideoFrame>;
  options: TransformOptions;
}
interface WorkerScope {
  addEventListener(
    type: "rtctransform",
    listener: (e: { transformer: ScriptTransformer }) => void,
  ): void;
}

// 解码器输出与 RTP 时间戳的对应关系最多记这么多帧（解码器只压着很少几帧）。
const PENDING_LIMIT = 64;
// 统计随帧上报的最短间隔。
const STATS_MS = 1000;

(self as unknown as WorkerScope).addEventListener("rtctransform", (e) => {
  void run(e.transformer);
});

async function run(t: ScriptTransformer) {
  const { port } = t.options;
  const aux = t.options.aux === true;
  let mode = t.options.mode;
  let codecs = t.options.codecs;
  const gate = new DecodeGate();
  let clock = new RtpClock();
  // 解码器输入的时间戳（微秒）→ RTP 时间戳。
  const pending = new Map<number, number>();
  // 在回调里也会改，不让 TS 按初值收窄。
  let decoder = null as VideoDecoder | null;
  let codec = "";
  const stats = { decoded: 0, dropped: 0, errors: 0, keyframeRequests: 0 };
  let lastStats = 0;
  const post = (m: ToMain, transfer: Transferable[] = []) => {
    if (aux && m.type !== "frame") return;
    port.postMessage(m, transfer);
  };

  port.addEventListener("message", (ev: MessageEvent<ToWorker>) => {
    const m = ev.data;
    if (m.type === "codecs") codecs = m.codecs;
    if (m.type === "mode" && m.mode !== mode) {
      mode = m.mode;
      if (mode === "decode") {
        // 重新开始自己解码：时间戳与统计从头算。
        gate.reset();
        clock = new RtpClock();
        stats.decoded =
          stats.dropped =
          stats.errors =
          stats.keyframeRequests =
            0;
      } else closeDecoder();
    }
  });
  port.start();

  const closeDecoder = () => {
    if (decoder && decoder.state !== "closed") decoder.close();
    decoder = null;
    codec = "";
    pending.clear();
  };

  const openDecoder = () => {
    const d = new VideoDecoder({
      output: (frame) => {
        const rtp = pending.get(frame.timestamp);
        pending.delete(frame.timestamp);
        if (d !== decoder || rtp === undefined) {
          frame.close();
          return;
        }
        stats.decoded++;
        post({ type: "frame", frame, rtp }, [frame]);
      },
      error: (err) => {
        if (d !== decoder) return;
        stats.errors++;
        gate.failed();
        decoder = null;
        codec = "";
        post({ type: "error", message: String(err) });
      },
    });
    return d;
  };

  // configure 按关键帧（重新）配置解码器；浏览器不支持这个编码时通知主线程回落到路径 A。
  const configure = async (
    mime: string,
    data: Uint8Array,
  ): Promise<boolean> => {
    const want = decoderCodec(mime, data);
    if (!want) return false;
    if (decoder && decoder.state === "configured" && want === codec)
      return true;
    const config: VideoDecoderConfig = {
      codec: want,
      optimizeForLatency: true,
    };
    const ok = await VideoDecoder.isConfigSupported(config).then(
      (s) => s.supported === true,
      () => false,
    );
    // 等待期间可能已切回 passthrough（closeDecoder 已执行），不能再建解码器。
    if (mode !== "decode") return false;
    if (!ok) {
      post({ type: "unsupported", codec: want });
      return false;
    }
    if (!decoder || decoder.state === "closed") decoder = openDecoder();
    try {
      decoder.configure(config);
    } catch (err) {
      stats.errors++;
      closeDecoder();
      post({ type: "error", message: String(err) });
      return false;
    }
    codec = want;
    post({ type: "codec", codec: want });
    return true;
  };

  const reader = t.readable.getReader();
  const writer = t.writable.getWriter();
  try {
    await pump();
  } finally {
    // 读写出错也要释放硬件解码器；关掉端口，主线程那一端随之断开。
    closeDecoder();
    port.close();
  }

  async function pump() {
    for (;;) {
      const { value: f, done } = await reader.read();
      if (done) break;
      if (mode === "passthrough") {
        // 辅助轨没有 <video> 消费：直通时丢掉，不让原生解码器白白解码。
        if (!aux) await writer.write(f);
        continue;
      }
      const meta = f.getMetadata() as RTCEncodedVideoFrameMetadata & {
        mimeType?: string;
        frameId?: number;
        dependencies?: number[];
        rtpTimestamp?: number;
      };
      const payloadType = meta.payloadType ?? -1;
      const mime =
        (meta.mimeType ?? codecs[payloadType] ?? "").toLowerCase() || null;
      const now = performance.now();
      const r = gate.next(
        {
          payloadType,
          mime,
          type: f.type,
          frameId: meta.frameId,
          dependencies: meta.dependencies,
        },
        now,
      );
      if (r.askKeyframe) {
        stats.keyframeRequests++;
        post({ type: "keyframe" });
      }
      if (r.action.kind === "drop") {
        stats.dropped++;
      } else {
        const data = new Uint8Array(f.data);
        let ok = true;
        if (r.action.configure || f.type === "key")
          ok = await configure(mime!, data);
        if (ok && decoder?.state === "configured") {
          const rtp = meta.rtpTimestamp ?? f.timestamp;
          const timestamp = clock.micros(rtp);
          pending.set(timestamp, rtp >>> 0);
          if (pending.size > PENDING_LIMIT)
            pending.delete(pending.keys().next().value!);
          try {
            decoder.decode(
              new EncodedVideoChunk({
                type: f.type === "key" ? "key" : "delta",
                timestamp,
                data,
              }),
            );
          } catch (err) {
            stats.errors++;
            gate.failed();
            closeDecoder();
            post({ type: "error", message: String(err) });
          }
        } else {
          stats.dropped++;
          gate.failed();
        }
      }
      if (now - lastStats >= STATS_MS) {
        lastStats = now;
        post({ type: "stats", ...stats });
      }
    }
  }
}
