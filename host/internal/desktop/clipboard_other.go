//go:build !darwin && !windows

package desktop

// NewClipboard 返回本机的系统剪贴板。
func NewClipboard() (Clipboard, error) { return nil, ErrUnsupported }
