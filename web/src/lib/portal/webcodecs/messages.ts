// 主线程与接收路径 B 的 worker 之间的消息。

export type ReceiveMode = "decode" | "passthrough";

// new RTCRtpScriptTransform(worker, options, [port]) 的 options。
export interface TransformOptions {
  port: MessagePort;
  mode: ReceiveMode;
  // payload type → MIME 类型（取自接收端协商出的编码）；浏览器在帧的 metadata 里给出 mimeType 时以它为准。
  codecs: Record<number, string>;
  // 色度辅助轨（4:4:4）：只解码、交出帧，不请求关键帧（辅助码流每次静止都从关键帧开始，请求会让主码流出关键帧），
  // 也不报告编码与统计、不因解码失败让路径 B 回落。
  aux?: boolean;
}

export type ToWorker =
  | { type: "mode"; mode: ReceiveMode }
  | { type: "codecs"; codecs: Record<number, string> };

export interface DecodeStats {
  decoded: number;
  dropped: number;
  errors: number;
  keyframeRequests: number;
}

export type ToMain =
  | { type: "frame"; frame: VideoFrame; rtp: number }
  | { type: "keyframe" }
  | { type: "codec"; codec: string }
  | { type: "error"; message: string }
  | { type: "unsupported"; codec: string }
  | ({ type: "stats" } & DecodeStats);
