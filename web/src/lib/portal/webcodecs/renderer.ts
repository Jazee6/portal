// 接收路径 B 的绘制：WebGPU importExternalTexture 把解码出的 VideoFrame 画满 canvas（YUV 转 RGB 由浏览器完成）。
// canvas 的像素尺寸跟着帧走，页面上的缩放交给 CSS（object-contain），和 <video> 一样。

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

export class GpuRenderer {
  private constructor(
    private readonly canvas: HTMLCanvasElement,
    private readonly device: GPUDevice,
    private readonly context: GPUCanvasContext,
    private readonly pipeline: GPURenderPipeline,
    private readonly sampler: GPUSampler,
  ) {}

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
    const r = new GpuRenderer(canvas, device, context, pipeline, sampler);
    void device.lost.then((info) => {
      if (info.reason !== "destroyed") onLost();
    });
    return r;
  }

  // draw 画一帧，返回 canvas 尺寸是否因此改变。调用方负责 close 这一帧。
  draw(frame: VideoFrame): boolean {
    const w = frame.displayWidth;
    const h = frame.displayHeight;
    const resized = this.canvas.width !== w || this.canvas.height !== h;
    if (resized) {
      this.canvas.width = w;
      this.canvas.height = h;
    }
    const bind = this.device.createBindGroup({
      layout: this.pipeline.getBindGroupLayout(0),
      entries: [
        { binding: 0, resource: this.sampler },
        {
          binding: 1,
          resource: this.device.importExternalTexture({ source: frame }),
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
    return resized;
  }

  destroy(): void {
    this.context.unconfigure();
    this.device.destroy();
  }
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
