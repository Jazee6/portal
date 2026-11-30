package desktop

import "errors"

// ErrScreenPermission 表示没有屏幕录制权限（macOS）。
var ErrScreenPermission = errors.New("desktop: screen recording permission required")
