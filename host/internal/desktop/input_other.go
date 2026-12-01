//go:build !darwin && !windows

package desktop

// NewInput 返回本机的输入注入实现。
func NewInput() (Input, error) { return nil, ErrUnsupported }
