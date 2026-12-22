package files

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"syscall"
	"unicode/utf8"

	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// Error 是带错误码的失败，界面按 Code 本地化展示。
type Error struct {
	Code portalv1.ErrorCode
	Msg  string
}

func (e *Error) Error() string { return fmt.Sprintf("files: %s: %s", e.Code, e.Msg) }

func errorf(code portalv1.ErrorCode, format string, args ...any) error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// escapesRoot 报告 err 是否为 os.Root 拒绝越出根目录（经 .. 或符号链接）的错误。
// os 没有导出这个错误（errPathEscapes），只能按文字判断；files 的测试覆盖了这一点。
func escapesRoot(err error) bool {
	return err != nil && strings.Contains(err.Error(), "path escapes from parent")
}

// Code 把错误映射为协议错误码。
func Code(err error) portalv1.ErrorCode {
	var e *Error
	switch {
	case err == nil:
		return portalv1.ErrorCode_ERROR_CODE_UNSPECIFIED
	case errors.As(err, &e):
		return e.Code
	case escapesRoot(err):
		return portalv1.ErrorCode_ERROR_CODE_OUTSIDE_ROOT
	case errors.Is(err, fs.ErrNotExist):
		return portalv1.ErrorCode_ERROR_CODE_NOT_FOUND
	case errors.Is(err, fs.ErrExist):
		return portalv1.ErrorCode_ERROR_CODE_ALREADY_EXISTS
	case errors.Is(err, fs.ErrPermission):
		return portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED
	case errors.Is(err, syscall.ENOTDIR):
		return portalv1.ErrorCode_ERROR_CODE_NOT_A_DIRECTORY
	case errors.Is(err, syscall.EISDIR):
		return portalv1.ErrorCode_ERROR_CODE_IS_A_DIRECTORY
	}
	return portalv1.ErrorCode_ERROR_CODE_IO
}

// protoError 把错误转换为协议中的 Error；err 为 nil 时返回 nil。
func protoError(err error) *portalv1.Error {
	if err == nil {
		return nil
	}
	return &portalv1.Error{Code: Code(err), Message: displayName(err.Error())}
}

// displayName 把非法的 UTF-8 字节写成 \xNN：protobuf 的 string 必须是合法 UTF-8，否则整条消息都编码不了。
func displayName(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	var b strings.Builder
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		if r == utf8.RuneError && n == 1 {
			fmt.Fprintf(&b, "\\x%02x", s[0])
		} else {
			b.WriteString(s[:n])
		}
		s = s[n:]
	}
	return b.String()
}
