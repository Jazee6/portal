# HDR 用 HEVC Main10，走浏览器原生 `<video>`

高画质模式下，HDR 码流用 HEVC Main10，经 WebRTC 视频轨发送，浏览器用原生 `<video>` 加硬件解码器显示。Host 写 color-space RTP 扩展头，标明 PQ 和色域。按显示器整路决定：Host 显示器是 HDR，而且这个显示器的所有观看者都能硬件解码 HEVC Main10，才发 HDR；否则整路维持现在的 SDR 映射。

选 HEVC 的原因：H.264 没有 10 bit 硬件编码器，而 AV1 只有 Windows 最新一代显卡能编，macOS 完全不能编。HEVC Main10 在 macOS（VideoToolbox）和大多数 Windows 显卡上都能硬件编码。Chrome 从 M136 起、只要有硬件解码器就默认在 WebRTC 里协商 H265；Safari 也默认开启。

## Considered Options

- **WebCodecs + WebGPU 自己显示 HDR**：Chrome 硬件解码的 10 bit `VideoFrame` 的 `format` 为 null，`copyTo` 取不到 10 bit 数据；`importExternalTexture` 只支持 sRGB 和 Display P3，会把 HDR 映射成 SDR。只有 AV1 软件解码（dav1d）能拿到 10 bit 数据，而 Chrome 没有 HEVC 软件解码器，所以 Mac Host 的 HDR 走不通这条路。
- **Windows 用 AV1 10 bit**：只有 RTX 40、RX 7000、Arc 及以后的显卡能编，Media Foundation 的 AV1 MFT 接不接受 P010 输入也没有文档；两个平台还会用不同的 HDR 编码。
- **HDR 和 SDR 同时编两路**：GPU 占用翻倍，也打破了“每个显示器一个编码器”的模型。

## Consequences

- 视频编码从两种变成三种：SDR 仍按 [ADR-0008](./0008-av1-when-both-ends-have-hardware.md) 在 H.264 和 AV1 之间选；开启 HDR 时整路切换到 HEVC，处理方式和切换 AV1 一样（同一条视频轨上改 payload type），offer 里要加上 H265。
- Firefox 不支持 WebRTC H265，有 Firefox 观看者时整路回落 SDR。
- 没有 HDR 显示器的观看者，以及走 WebCodecs 路径的观看者，由浏览器映射成 SDR 显示。
- HDR 和 4:4:4 色度辅助码流同时开启时以 HDR 为准（[ADR-0011](./0011-444-via-chroma-auxiliary-stream.md)）。
- 采集方面，macOS 需要 macOS 15 和 Apple Silicon；Windows 要在 GPU 上把 FP16 转换成 BT.2020 PQ 的 P010。

## 实现时的变化

- 只在观看者的屏幕能显示 HDR（`(dynamic-range: high)`）时上报 HEVC Main10。SDR 屏幕上浏览器把 PQ 映射成 SDR 后明显偏暗（Chrome 159 在 100 尼特约为 135/255），不如直接收 SDR 码流。所以“没有 HDR 显示器的观看者由浏览器映射”不再成立：有这样的观看者时整路维持 SDR。
- 接收路径 B 也能解 HEVC：Chrome 解出的 10 bit 帧直接导入 WebGPU 会发白，改为先画进 2D canvas（浏览器按 PQ 正确映射成 SDR），再导入。高画质在本机能显示 HDR 时仍用 `<video>`。
- macOS 的 ScreenCaptureKit 按 HDR canonical display 输出 BT.2100 PQ（不是 P3），直接按 BT.2020 标记；SDR 白在约 100 尼特。Windows 把 SDR 白放在 203 尼特（BT.2408）。
- Host 显示器是否为 HDR 只在重新选编码时读取；观看中途在系统设置里关掉 HDR 不会立刻切回 SDR（Windows 继续把 SDR 桌面编成 PQ）。
