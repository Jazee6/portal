//go:build !darwin && !windows

package audio

// NewSource 返回本机的系统音频采集；这个平台不支持。
func NewSource() (Source, error) { return nil, ErrUnsupported }
