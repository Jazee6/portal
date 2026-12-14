package desktop

import (
	"encoding/binary"
	"slices"
	"strings"
	"unicode/utf16"
)

// Windows 剪贴板 CF_UNICODETEXT 与文本互转（不依赖平台，便于测试）。

// utf16Text 把 CF_UNICODETEXT 的字节（小端 UTF-16，以 0 结尾）转成 UTF-8，换行统一为 \n。
// 逐个读出，不把 []byte 强转成 []uint16（字节切片不保证 2 字节对齐）。
func utf16Text(b []byte) string {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	if i := slices.Index(u, 0); i >= 0 {
		u = u[:i]
	}
	return strings.ReplaceAll(string(utf16.Decode(u)), "\r\n", "\n")
}

// clipboardText 把文本换成 CF_UNICODETEXT 的字节：换行统一为 \r\n（已有的 \r\n 不会变成 \r\r\n），以 0 结尾。
func clipboardText(s string) []byte {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
	u := append(utf16.Encode([]rune(s)), 0)
	b := make([]byte, 2*len(u))
	for i, v := range u {
		binary.LittleEndian.PutUint16(b[2*i:], v)
	}
	return b
}
