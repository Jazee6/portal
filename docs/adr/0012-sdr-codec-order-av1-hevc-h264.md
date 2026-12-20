# SDR 编码按两端能力在 AV1、HEVC、H.264 中自动选

修订了 [ADR-0008](./0008-av1-when-both-ends-have-hardware.md)。SDR 画面多了 HEVC Main（8 bit 4:2:0），作为第三种编码，规则和 AV1 一样：只用硬件编码器，两端都是硬件编解码时才启用，H.264 仍然保底。
按显示器整路决定，候选是 Host 有硬件编码器、而且这个显示器的每个观看者都能接收的编码。默认顺序是 AV1、HEVC、H.264。Driver 可以选“AV1 优先”或“HEVC 优先”调整顺序，只要 Driver 也在观看这个显示器，就按 Driver 的顺序。HDR（[ADR-0010](./0010-hdr-via-hevc-main10-native-video.md)）仍然排在所有 SDR 编码之前。

加 HEVC 的原因有两个。第一，macOS 没有 AV1 编码器，按 ADR-0008 永远只能发 H.264，而 VideoToolbox 能硬件编码 HEVC。第二，不少 Windows 显卡没有 AV1 编码器，比如 RTX 30、RX 6000，但有 HEVC 编码器。Chrome 只要有硬件解码器，就会在 WebRTC 里协商 H265，Safari 也默认开启。所以 Mac Host 和较老的 Windows 显卡也能得到比 H.264 更好的编码效率。原来“编码效率的提升交给 AV1”的说法不再成立。

## Considered Options

- **HEVC 只用于 HDR（维持现状）**：Mac Host 一直停在 H.264 Constrained Baseline，没有 B 帧，也不用 High profile，在屏幕内容上码率吃亏最多。
- **把 8 bit 码流放进 Main10（`profile-id=2`）的 payload type**：Main10 解码器按规范能解 Main，这样可以少一个 payload type。但这不合规范，Pion 和浏览器的 fmtp 匹配都区分 profile，所以 SDR HEVC 单独注册 `profile-id=1`。
- **每个 Controller 分别打开或关闭 AV1、HEVC**：偏好改为调整顺序，只保留“仅 H.264”这一个硬排除，作为每个 Controller 都能用的退路，比如某个浏览器的硬件解码有问题时。顺序是编码侧的选择，和其他编码侧单项一样由 Driver 决定。
- **固定 AV1 > HEVC**：硬件 AV1 和硬件 HEVC 在屏幕内容上谁省码率，因厂商和驱动而异，目前没有实测数据，所以让 Driver 可以调。

## Consequences

- offer 的视频段多一个 H265 `profile-id=1`，和 HDR 的 `profile-id=2` 分开协商、分开判断。SDR HEVC 帧不写 PQ 的 color-space 扩展头。
- `SetVideoCodecs` 多一个编码值 SDR HEVC，再加一个“优先”字段，Host 只用 Driver 的这个字段。旧版网页不上报 SDR HEVC，旧版 Host 忽略这两样。
- 网页判断能否接收 SDR HEVC，靠 `webrtc` 的 `video/H265` 和 `media-source` 的 `hvc1.1.6.L153.B0` 两个查询都返回 `supported` 和 `powerEfficient`，不要求屏幕能显示 HDR。选了“仅 H.264”的 Controller 不上报 AV1、SDR HEVC 和 Main10，所以也挡住 HDR。
- SDR HEVC 和 HDR Main10 出错时各自停用，互不牵连。比如 AMD 的 HEVC MFT 接受 NV12、不接受 P010，这时只有 SDR HEVC 可用。
- 4:4:4 色度辅助码流照 [ADR-0011](./0011-444-via-chroma-auxiliary-stream.md) 和主码流用同一种编码，所以也会是 HEVC。接收路径 B 按 profile 选解码配置。
- 帧尺寸和“高”帧率上限仍按 H.264 Level 5.2 计算，三种编码一样，切换编码时分辨率和帧率不变。
- Firefox 不支持 WebRTC H265，有 Firefox 观看者时，这个显示器在 AV1 和 H.264 之间选。
- 换 Driver、或者 Driver 改了偏好时，可能会重新打开采集来切换编码，画面停一下，从新的关键帧开始。
