//go:build !darwin && !windows

package desktop

// NewSource 返回本机的 Desktop 实现。Windows 与 Linux 尚未实现。
func NewSource() (Source, error) { return nil, ErrUnsupported }
