package audio

import "errors"

// ErrUnsupported 表示本机不支持采集系统音频。
var ErrUnsupported = errors.New("audio: system audio capture is not supported on this platform")
