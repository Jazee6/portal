// 4:4:4 拼合（见 protocol.md §7 4:4:4）：Host 在画面静止、主码流补完后，经第二个视频段发色度辅助帧。
// 辅助帧是 w × auxHeight(h) 的 4:2:0 帧，装着编码尺寸 w×h 的全分辨率 U、V（布局同 host/internal/desktop/auxstream.go）：
//   - Y 平面第 [0, h) 行：U；
//   - Y 平面第 [h, ah) 行：V 的第 [0, ah−h) 行；
//   - UV 平面（NV12 交错；I420 时分在 U、V 两个平面）的前 2h−ah 行：V 的其余各行。
// 主码流只取 Y，色度全部来自辅助帧。两条轨的 RTP 时间戳用同一个时钟：辅助帧晚于正在显示的主码流帧时才适用，
// 之后到达的主码流帧（画面变化、关键帧）一定更晚，辅助帧随之作废。

// auxHeight 返回编码尺寸高为 h 时辅助帧的高度：至少 4h/3，按 16 对齐。
export function auxHeight(h: number): number {
  return (Math.floor((h * 4 + 2) / 3) + 15) & ~15;
}

// auxNewer 报告辅助帧（RTP 时间戳 aux）是否晚于主码流帧 main（32 位回绕）。
export function auxNewer(aux: number, main: number): boolean {
  return ((aux - main) | 0) > 0;
}

// Plane 是一块 8 位平面：从 data 的 offset 开始，每行 stride 字节，共 rows 行（每行用前 width 个字节）。
export interface Plane {
  data: Uint8Array<ArrayBuffer>;
  offset: number;
  stride: number;
  rows: number;
}

// ChromaPlanes 是拼回 4:4:4 要上传的平面：Y、U 各 width×height；V 分成上下两段（vTop 在上）。
export interface ChromaPlanes {
  width: number;
  height: number;
  y: Plane;
  u: Plane;
  vTop: Plane;
  vBottom: Plane;
}

// 拼合支持的解码输出格式：两者的第一个平面都是 8 位的 Y。
function planar(frame: VideoFrame): boolean {
  return frame.format === "NV12" || frame.format === "I420";
}

// readLuma 读出主码流帧的 Y 平面；格式不支持时为 null。
export async function readLuma(frame: VideoFrame): Promise<Plane | null> {
  if (!planar(frame)) return null;
  const data = new Uint8Array(frame.allocationSize());
  const layout = await frame.copyTo(data);
  return {
    data,
    offset: layout[0].offset,
    stride: layout[0].stride,
    rows: frame.visibleRect?.height ?? frame.codedHeight,
  };
}

// readAux 读出辅助帧里的 U、V（主码流的编码尺寸为 w×h）；尺寸对不上或格式不支持时为 null。
export async function readAux(
  frame: VideoFrame,
  w: number,
  h: number,
): Promise<Pick<ChromaPlanes, "u" | "vTop" | "vBottom"> | null> {
  const rect = frame.visibleRect;
  const ah = auxHeight(h);
  // 2h < ah（h 很小）时 V 的下半段行数为负，布局不成立。
  if (
    !planar(frame) ||
    !rect ||
    rect.width !== w ||
    rect.height !== ah ||
    2 * h < ah
  )
    return null;
  const data = new Uint8Array(frame.allocationSize());
  const layout = await frame.copyTo(data);
  const split = ah - h;
  const y = layout[0];
  const u: Plane = { data, offset: y.offset, stride: y.stride, rows: h };
  const vTop: Plane = {
    data,
    offset: y.offset + h * y.stride,
    stride: y.stride,
    rows: split,
  };
  const rows = h - split;
  const vBottom: Plane =
    frame.format === "NV12"
      ? { data, offset: layout[1].offset, stride: layout[1].stride, rows }
      : {
          data: interleave(data, layout[1], layout[2], w, rows),
          offset: 0,
          stride: w,
          rows,
        };
  return { u, vTop, vBottom };
}

// interleave 把 I420 的 U、V 两个半宽平面的前 rows 行按 NV12 的顺序交错成每行 w 个字节（Host 按 NV12 写入）。
export function interleave(
  data: Uint8Array,
  u: PlaneLayout,
  v: PlaneLayout,
  w: number,
  rows: number,
): Uint8Array<ArrayBuffer> {
  const out = new Uint8Array(w * rows);
  const half = w >> 1;
  for (let r = 0; r < rows; r++) {
    const ur = u.offset + r * u.stride;
    const vr = v.offset + r * v.stride;
    const o = r * w;
    for (let i = 0; i < half; i++) {
      out[o + 2 * i] = data[ur + i];
      out[o + 2 * i + 1] = data[vr + i];
    }
  }
  return out;
}
