// 按扩展名决定预览方式。Blob 的 MIME 只从这张白名单里取：blob: URL 与页面同源，
// HTML 之类能执行脚本的类型绝不能交给 iframe 或新标签页。SVG 能内嵌脚本，预览时改用 data: URL（见 file-viewer）。

export type MediaKind = "image" | "video" | "audio" | "pdf";

export type PreviewKind =
  | { kind: MediaKind; mime: string }
  | { kind: "markdown" }
  // 其余文件：不超过文本上限时读出来，是 UTF-8 文本就用编辑器打开。
  | { kind: "text" };

const MEDIA: Record<string, [MediaKind, string]> = {
  png: ["image", "image/png"],
  jpg: ["image", "image/jpeg"],
  jpeg: ["image", "image/jpeg"],
  gif: ["image", "image/gif"],
  webp: ["image", "image/webp"],
  avif: ["image", "image/avif"],
  bmp: ["image", "image/bmp"],
  ico: ["image", "image/x-icon"],
  svg: ["image", "image/svg+xml"],
  mp4: ["video", "video/mp4"],
  m4v: ["video", "video/mp4"],
  webm: ["video", "video/webm"],
  mov: ["video", "video/quicktime"],
  ogv: ["video", "video/ogg"],
  mp3: ["audio", "audio/mpeg"],
  wav: ["audio", "audio/wav"],
  ogg: ["audio", "audio/ogg"],
  oga: ["audio", "audio/ogg"],
  opus: ["audio", "audio/ogg"],
  m4a: ["audio", "audio/mp4"],
  aac: ["audio", "audio/aac"],
  flac: ["audio", "audio/flac"],
  pdf: ["pdf", "application/pdf"],
};

const MARKDOWN = new Set(["md", "markdown", "mdown", "mkd"]);

// 文本编辑的上限。
export const TEXT_MAX = 5 << 20;
// 图片、音视频、PDF 读进内存预览的上限。
export const MEDIA_MAX = 100 << 20;

export function extension(name: string): string {
  const i = name.lastIndexOf(".");
  return i > 0 ? name.slice(i + 1).toLowerCase() : "";
}

export function previewKind(name: string): PreviewKind {
  const ext = extension(name);
  const media = MEDIA[ext];
  if (media) return { kind: media[0], mime: media[1] };
  if (MARKDOWN.has(ext)) return { kind: "markdown" };
  return { kind: "text" };
}
