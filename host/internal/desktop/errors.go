package desktop

import (
	"errors"
	"fmt"
)

// ErrScreenPermission 表示没有屏幕录制权限（macOS）。
var ErrScreenPermission = errors.New("desktop: screen recording permission required")

// errCapture 表示采集本身打不开或中断了（锁屏、UAC 的安全桌面、拔掉显示器、停止共享……），与编码无关：
// Hub 退避后按原来的编码重新打开，不因此停用 AV1 / HEVC / HDR。
var errCapture = errors.New("desktop: capture unavailable")

// captureError 给 err 标上 errCapture，nil 原样返回。
func captureError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", errCapture, err)
}
