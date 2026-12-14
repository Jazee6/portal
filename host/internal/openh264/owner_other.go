//go:build !unix

package openh264

import "os"

// checkOwner 在非 Unix 平台上不检查：缓存在 %LOCALAPPDATA% 下，默认只有当前用户能访问。
func checkOwner(os.FileInfo) error { return nil }
