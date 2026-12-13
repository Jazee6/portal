//go:build !darwin && !windows

package desktop

// NewSource 返回本机的 Desktop 实现。Linux 尚未实现。
func NewSource() (Source, error) { return nil, ErrUnsupported }

// SetOpenH264 设置是否允许使用 OpenH264（见 soft.go）。本平台没有 Desktop，不起作用。
func SetOpenH264(bool) {}

// OnOpenH264 设置 OpenH264 加载结果的回调（见 soft.go）。本平台没有 Desktop，不会调用。
func OnOpenH264(func(err error)) {}
