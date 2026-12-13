// 主线程与接收路径 B 的 worker 之间的消息。

export type ReceiveMode = "decode" | "passthrough";

// new RTCRtpScriptTransform(worker, options, [port]) 的 options。
export interface TransformOptions {
  port: MessagePort;
  mode: ReceiveMode;
  // payload type → MIME 类型（取自接收端协商出的编码）；浏览器在帧的 metadata 里给出 mimeType 时以它为准。
  codecs: Record<number, string>;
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
