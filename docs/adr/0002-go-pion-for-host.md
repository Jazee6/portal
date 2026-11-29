# Host 用 Go + Pion，而不是 Rust

需求里写了“技术栈尽可能先进”，Rust 看起来是更自然的选择；但 Host 的核心难点在 WebRTC，Pion 是最成熟的非浏览器 WebRTC 实现（ICE/DTLS/SCTP/RTP、拥塞控制 interceptor 一应俱全），Rust 侧（webrtc-rs、str0m）还需要大量自研。因此选 Go + Pion。

## Consequences

- 截屏、硬件编码和输入注入要调用各平台原生 API。Windows 用 `x/sys/windows` 调 COM/Win32，macOS/Linux 优先用 purego 运行时 dlopen，只在必要处用 cgo。
- 失去“一台机器交叉编译全部平台”的优势：发布时用 GitHub Actions 各平台原生 runner 分别构建。改用 Rust 也一样，因为 macOS 的 SDK 和签名同样要求 Mac 机器。
