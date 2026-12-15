// 接收路径 B 的绘制：WebGPU importExternalTexture 把解码出的 VideoFrame 画满 canvas（YUV 转 RGB 由浏览器完成）。
// canvas 的像素尺寸跟着帧走，页面上的缩放交给 CSS（object-contain），和 <video> 一样。
// 有 4:4:4 色度辅助帧时（见 ./chroma.ts）改用 drawChroma：Y、U、V 三个全分辨率平面逐像素换算（BT.709 有限范围）。
// HDR（PQ、HLG）帧先经 2D canvas 转一道：Chrome 159 的 importExternalTexture、copyExternalImageToTexture 与 createImageBitmap
// 都没有按 PQ 曲线换算，画出来发灰；2D canvas 的 drawImage 会按浏览器的 HDR → SDR 映射画（2026-12-13 Apple M4 实测）。
import type { ChromaPlanes, Plane } from "./chroma";

const SHADER = `
@group(0) @binding(0) var samp: sampler;
@group(0) @binding(1) var tex: texture_external;

struct Out {
  @builtin(position) pos: vec4f,
  @location(0) uv: vec2f,
};

@vertex fn vs(@builtin(vertex_index) i: u32) -> Out {
  var p = array<vec2f, 3>(vec2f(-1.0, -1.0), vec2f(3.0, -1.0), vec2f(-1.0, 3.0));
  var o: Out;
  o.pos = vec4f(p[i], 0.0, 1.0);
  o.uv = vec2f((p[i].x + 1.0) * 0.5, (1.0 - p[i].y) * 0.5);
  return o;
}

@fragment fn fs(o: Out) -> @location(0) vec4f {
  return textureSampleBaseClampToEdge(tex, samp, o.uv);
}
`;

// 4:4:4：canvas 与平面同尺寸，按像素取值；系数与 Host 的 nv12ToRGBA 相同（BT.709 有限范围）。
const CHROMA_SHADER = `
@group(0) @binding(0) var ty: texture_2d<f32>;
@group(0) @binding(1) var tu: texture_2d<f32>;
@group(0) @binding(2) var tv: texture_2d<f32>;

@vertex fn vs(@builtin(vertex_index) i: u32) -> @builtin(position) vec4f {
  var p = array<vec2f, 3>(vec2f(-1.0, -1.0), vec2f(3.0, -1.0), vec2f(-1.0, 3.0));
  return vec4f(p[i], 0.0, 1.0);
}

@fragment fn fs(@builtin(position) pos: vec4f) -> @location(0) vec4f {
  let p = vec2i(pos.xy);
  let y = (textureLoad(ty, p, 0).r * 255.0 - 16.0) * 1.164383;
  let u = textureLoad(tu, p, 0).r * 255.0 - 128.0;
  let v = textureLoad(tv, p, 0).r * 255.0 - 128.0;
  let rgb = vec3f(y + 1.792741 * v, y - 0.213249 * u - 0.532909 * v, y + 2.112402 * u);
  return vec4f(clamp(rgb / 255.0, vec3f(0.0), vec3f(1.0)), 1.0);
}
`;

export class GpuRenderer {
  private constructor(
    private readonly canvas: HTMLCanvasElement,
    private readonly device: GPUDevice,
    private readonly context: GPUCanvasContext,
    private readonly pipeline: GPURenderPipeline,
    private readonly sampler: GPUSampler,
    private readonly chroma: GPURenderPipeline,
  ) {}

  // 4:4:4 的三个平面纹理，尺寸变化时重建。
  private planes: { w: number; h: number; tex: GPUTexture[] } | null = null;
  // HDR 帧的中转画布（见文件开头）。
  private sdr: OffscreenCanvasRenderingContext2D | null = null;

  // create 打开 GPU 设备；拿不到时抛错（调用方回落到 <video>）。onLost 在设备丢失时调用（主动 destroy 不算）。
  static async create(
    canvas: HTMLCanvasElement,
    onLost: () => void,
  ): Promise<GpuRenderer> {
    const adapter = await navigator.gpu?.requestAdapter();
    if (!adapter) throw new Error("no WebGPU adapter");
    const device = await adapter.requestDevice();
    const context = canvas.getContext("webgpu") as GPUCanvasContext | null;
    if (!context) {
      device.destroy();
      throw new Error("no WebGPU canvas context");
    }
    const format = navigator.gpu.getPreferredCanvasFormat();
    context.configure({ device, format, alphaMode: "opaque" });
    const module = device.createShaderModule({ code: SHADER });
    const pipeline = device.createRenderPipeline({
      layout: "auto",
      vertex: { module, entryPoint: "vs" },
      fragment: { module, entryPoint: "fs", targets: [{ format }] },
      primitive: { topology: "triangle-list" },
    });
    const sampler = device.createSampler({
      magFilter: "linear",
      minFilter: "linear",
    });
    const chromaModule = device.createShaderModule({ code: CHROMA_SHADER });
    const chroma = device.createRenderPipeline({
      layout: "auto",
      vertex: { module: chromaModule, entryPoint: "vs" },
      fragment: {
        module: chromaModule,
        entryPoint: "fs",
        targets: [{ format }],
      },
      primitive: { topology: "triangle-list" },
    });
    const r = new GpuRenderer(
      canvas,
      device,
      context,
      pipeline,
      sampler,
      chroma,
    );
    void device.lost.then((info) => {
      if (info.reason !== "destroyed") onLost();
    });
    return r;
  }

  // draw 画一帧，返回 canvas 尺寸是否因此改变。调用方负责 close 这一帧。
  draw(frame: VideoFrame): boolean {
    const w = frame.displayWidth;
    const h = frame.displayHeight;
    if (!w || !h) return false;
    const resized = this.canvas.width !== w || this.canvas.height !== h;
    if (resized) {
      this.canvas.width = w;
      this.canvas.height = h;
    }
    const mapped = isHDR(frame) ? this.toSDR(frame) : null;
    try {
      this.submit(mapped ?? frame);
    } finally {
      mapped?.close();
    }
    return resized;
  }

  private submit(source: VideoFrame) {
    const bind = this.device.createBindGroup({
      layout: this.pipeline.getBindGroupLayout(0),
      entries: [
        { binding: 0, resource: this.sampler },
        {
          binding: 1,
          resource: this.device.importExternalTexture({
            source,
          }),
        },
      ],
    });
    const enc = this.device.createCommandEncoder();
    const pass = enc.beginRenderPass({
      colorAttachments: [
        {
          view: this.context.getCurrentTexture().createView(),
          loadOp: "clear",
          storeOp: "store",
          clearValue: { r: 0, g: 0, b: 0, a: 1 },
        },
      ],
    });
    pass.setPipeline(this.pipeline);
    pass.setBindGroup(0, bind);
    pass.draw(3);
    pass.end();
    this.device.queue.submit([enc.finish()]);
  }

  // toSDR 用 2D canvas 把 HDR 帧映射成 SDR，返回新的 VideoFrame（调用方 close）。
  private toSDR(frame: VideoFrame): VideoFrame {
    const w = frame.displayWidth;
    const h = frame.displayHeight;
    let ctx = this.sdr;
    if (!ctx || ctx.canvas.width !== w || ctx.canvas.height !== h) {
      ctx = new OffscreenCanvas(w, h).getContext("2d", { alpha: false });
      if (!ctx) throw new Error("no 2D canvas context");
      this.sdr = ctx;
    }
    ctx.drawImage(frame, 0, 0);
    return new VideoFrame(ctx.canvas, { timestamp: frame.timestamp });
  }

  // drawChroma 用全分辨率的 Y、U、V 画一帧 4:4:4（canvas 尺寸应已是 p.width×p.height，由之前画的主码流帧决定）。
  drawChroma(p: ChromaPlanes): void {
    const { width: w, height: h } = p;
    if (this.canvas.width !== w || this.canvas.height !== h) return;
    if (!this.planes || this.planes.w !== w || this.planes.h !== h) {
      for (const t of this.planes?.tex ?? []) t.destroy();
      const tex = [0, 1, 2].map(() =>
        this.device.createTexture({
          size: [w, h],
          format: "r8unorm",
          // GPUTextureUsage.TEXTURE_BINDING | COPY_DST（DOM lib 里没有这个常量对象）。
          usage: 0x04 | 0x02,
        }),
      );
      this.planes = { w, h, tex };
    }
    const [ty, tu, tv] = this.planes.tex;
    const put = (t: GPUTexture, pl: Plane, y: number) => {
      if (pl.rows <= 0) return;
      this.device.queue.writeTexture(
        { texture: t, origin: [0, y] },
        pl.data,
        { offset: pl.offset, bytesPerRow: pl.stride },
        [w, pl.rows],
      );
    };
    put(ty, p.y, 0);
    put(tu, p.u, 0);
    put(tv, p.vTop, 0);
    put(tv, p.vBottom, p.vTop.rows);
    const bind = this.device.createBindGroup({
      layout: this.chroma.getBindGroupLayout(0),
      entries: [ty, tu, tv].map((t, i) => ({
        binding: i,
        resource: t.createView(),
      })),
    });
    const enc = this.device.createCommandEncoder();
    const pass = enc.beginRenderPass({
      colorAttachments: [
        {
          view: this.context.getCurrentTexture().createView(),
          loadOp: "clear",
          storeOp: "store",
          clearValue: { r: 0, g: 0, b: 0, a: 1 },
        },
      ],
    });
    pass.setPipeline(this.chroma);
    pass.setBindGroup(0, bind);
    pass.draw(3);
    pass.end();
    this.device.queue.submit([enc.finish()]);
  }

  destroy(): void {
    for (const t of this.planes?.tex ?? []) t.destroy();
    this.context.unconfigure();
    this.device.destroy();
  }
}

// isHDR 报告帧是否为 HDR 传递函数（PQ 或 HLG）。
export function isHDR(frame: VideoFrame): boolean {
  // DOM lib 的 VideoTransferCharacteristics 里还没有 pq、hlg。
  const t: string | null | undefined = frame.colorSpace?.transfer;
  return t === "pq" || t === "hlg";
}

// webcodecsSupported 报告本浏览器能否走接收路径 B：RTCRtpScriptTransform、WebCodecs、WebGPU 与 importExternalTexture 都要有。
export async function webcodecsSupported(): Promise<boolean> {
  if (
    typeof RTCRtpScriptTransform === "undefined" ||
    typeof VideoDecoder === "undefined" ||
    typeof Worker === "undefined" ||
    !navigator.gpu ||
    typeof GPUDevice === "undefined" ||
    !("importExternalTexture" in GPUDevice.prototype)
  ) {
    return false;
  }
  try {
    return (await navigator.gpu.requestAdapter()) !== null;
  } catch {
    return false;
  }
}
