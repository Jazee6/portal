package desktop

import (
	"image"
	"testing"
)

func TestClipboardTextNewlines(t *testing.T) {
	for in, want := range map[string]string{"a\nb": "a\r\nb", "a\r\nb": "a\r\nb", "中\r\n\n": "中\r\n\r\n"} {
		b := clipboardText(in)
		if got := string(utf16Decode(b)); got != want+"\x00" {
			t.Errorf("clipboardText(%q) = %q", in, got)
		}
		if back := utf16Text(b); back != stringsNL(want) {
			t.Errorf("utf16Text 回读 %q", back)
		}
	}
	// 奇数长度、没有结尾 0 也不越界。
	if got := utf16Text([]byte{'h', 0, 'i', 0, 'x'}); got != "hi" {
		t.Errorf("utf16Text = %q", got)
	}
}

func utf16Decode(b []byte) []rune {
	var r []rune
	for i := 0; i+1 < len(b); i += 2 {
		r = append(r, rune(uint16(b[i])|uint16(b[i+1])<<8))
	}
	return r
}

func stringsNL(s string) string {
	out := []rune{}
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		if rs[i] == '\r' && i+1 < len(rs) && rs[i+1] == '\n' {
			continue
		}
		out = append(out, rs[i])
	}
	return string(out)
}

// 像素数超过 maxClipPixels 的 DIB 不解码。
func TestDIBPixelLimit(t *testing.T) {
	b := imageToDIB(image.NewNRGBA(image.Rect(0, 0, 2, 2)))
	if _, err := dibToImage(b); err != nil {
		t.Fatal(err)
	}
	// 声明 16384×16384（超过上限），数据很短。
	b[4], b[5], b[6], b[7] = 0, 0x40, 0, 0
	b[8], b[9], b[10], b[11] = 0, 0x40, 0, 0
	if _, err := dibToImage(b); err == nil {
		t.Fatal("应拒绝超大 DIB")
	}
}
