---
status: 部分被 ADR-0012 修订（SDR 加入 HEVC，顺序可由 Driver 调整）
---

# 两端都是硬件编解码时自动用 AV1，H.264 保底

Desktop 画面以 H.264 为保底编码。只有同时满足以下条件时，某个显示器的码流才用 AV1，否则整路用 H.264：Host 有硬件 AV1 编码器；观看这个显示器的每个 Controller 都能硬件解码 AV1，而且没有选“仅 H.264”。只用硬件编码器，不做软件 AV1。所以 macOS 永远发 H.264，因为没有任何 Apple 芯片能编码 AV1（截至 M5，VideoToolbox 只能解码 AV1）。M3 只做 Windows 的 Media Foundation AV1 MFT。这样做是为了技术储备：硬件 AV1 比硬件 H.264 在屏幕内容上省多少码率，目前没有实测数据，所以先在条件最好的组合上启用，并做测量。

## Considered Options

- **默认 H.264，AV1 手动开启**：最稳妥。最后选择了条件满足时自动启用，同时把风险限定在两端都是硬件编解码的组合上：浏览器软解耗电，稳定版 Safari 只在 M3 / A17 Pro 及以后的设备上支持 AV1。
- **软件 AV1（SVT-AV1 / libaom）**：可以覆盖 macOS，但在屏幕分辨率下 CPU 开销很大，还要按需下载一个新库。
- **观看者支持情况不一致时，同一个显示器同时编两路**：GPU 占用翻倍，也打破了 Hub“每个显示器一个编码器、观看者共享码流”的模型。
- **只按 Driver 的能力决定**：不支持 AV1 的观看者会看不到画面。

## Consequences

- offer 同时包含 H.264 和 AV1。切换编码不重新协商，也不换轨：Host 的视频轨是自己实现的 `TrackLocal`，只有一个 SSRC，RTP 序号和时间戳连续，每帧按自己的编码选择 payloader 并写上协商出的 payload type，切换后从关键帧开始。最初打算用 `RTPSender.ReplaceTrack`，但 Hub 以视频轨对象识别观看者，换轨会让对应关系失效；Pion 的 `TrackLocalStaticSample` 拿不到当前的序号和时间戳，新轨接不上；`TrackLocalStaticRTP` 又会把每个包的 payload type 改回绑定时的值。视频编码不注册 RTX：RTX 的 payload type 与主编码一一对应，切换编码后重传会对不上。
- 只要有一个观看者不支持，整路就降回 H.264，所有观看者都要等一个新的关键帧。
- Controller 进入时用 `mediaCapabilities.decodingInfo` 按 Portal 可能发送的最大帧（4096×2304@60）查询一次，`supported` 和 `powerEfficient` 都为真才算支持；查询不到，或者网页是没有上报这一项的旧版，都按不支持处理。
- 各画质档位的分辨率和码率上限对两种编码完全相同，原生档的帧大小仍按 H.264 Level 5.2 封顶，所以切换编码时分辨率不会变。
- Windows 上沿用 H.264 MFT 的 CBR 和中途修改码率的做法，不像 Chrome 那样引入 libaom 自己做码率控制。
- 验证需要一台带 RTX 40、RX 7000 或 Intel Arc 及以后显卡的 Windows 机器。
