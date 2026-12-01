# WebRTC P2P 直连，Beacon 只做信令

Host 与 Controller 之间的画面、输入、终端和文件全部走 WebRTC（视频轨 + DataChannel），能直连就 P2P，不能直连才经 Cloudflare TURN 转发密文；Beacon（Workers + Durable Objects）只负责撮合、转发加密的信令和签发 TURN 凭证，不承载业务数据。这样延迟最低，官方托管的成本只剩信令和少量 TURN 流量，也让 Beacon 天然看不到业务内容。

## Considered Options

- **全部经 Durable Object WebSocket 中继**：实现最简单、没有 NAT 问题，但所有带宽都走 CF，延迟高，视频没有 WebRTC 的拥塞控制与抖动缓冲。
- **WebTransport（QUIC）**：2026-12 为低延迟实验评估过（Safari 26.4 起三家浏览器都支持，`serverCertificateHashes` 可以像 DTLS 指纹一样经加密信令下发）。但它没有 ICE，Host 必须有可直接访问的 UDP 端口，在 NAT 后面不可用，也用不了 TURN；经中继转发又会让 Beacon 一侧承载业务流量。局域网里 WebRTC 本来就是直连 UDP，延迟差距主要在接收端的缓冲和渲染，在 WebRTC 里就能改，所以不做。
- **Cloudflare Tunnel 暴露 Host 本地 HTTP 服务**：没有 P2P，远程桌面只能用 WebSocket 推流；而且 Tunnel 终止 TLS，CF 能看到明文。
