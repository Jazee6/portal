//go:build darwin

package desktop

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"testing"
)

// TestClipboardRoundTrip 会改写系统剪贴板，只在设置 PORTAL_CLIPBOARD_TEST=1 时运行，结束后恢复原内容。
func TestClipboardRoundTrip(t *testing.T) {
	if os.Getenv("PORTAL_CLIPBOARD_TEST") == "" {
		t.Skip("设置 PORTAL_CLIPBOARD_TEST=1 运行（会改写系统剪贴板）")
	}
	cb, err := NewClipboard()
	if err != nil {
		t.Fatal(err)
	}
	orig, _, err := cb.Read()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = cb.Write(orig) })

	img := image.NewRGBA(image.Rect(0, 0, 4, 3))
	img.Set(1, 1, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	before := cb.ChangeCount()
	want := Clip{Text: "门户 portal ✓", PNG: buf.Bytes()}
	n, err := cb.Write(want)
	if err != nil {
		t.Fatal(err)
	}
	if n == before || cb.ChangeCount() != n {
		t.Fatalf("changeCount：写入前 %d，写入后 %d，现在 %d", before, n, cb.ChangeCount())
	}
	got, n2, err := cb.Read()
	if err != nil {
		t.Fatal(err)
	}
	if n2 != n || got.Text != want.Text {
		t.Fatalf("读回 %q（%d），期望 %q（%d）", got.Text, n2, want.Text, n)
	}
	dec, err := png.Decode(bytes.NewReader(got.PNG))
	if err != nil {
		t.Fatalf("读回的图片不是 PNG：%v", err)
	}
	if dec.Bounds().Dx() != 4 || dec.Bounds().Dy() != 3 {
		t.Fatalf("图片尺寸 %v", dec.Bounds())
	}

	// 只有文本时不应读出图片。
	if _, err := cb.Write(Clip{Text: "only"}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := cb.Read(); got.Text != "only" || got.PNG != nil {
		t.Fatalf("只写文本后读回 %+v", got)
	}
}

// 非法 UTF-8 不能先清空本机剪贴板再失败（不碰剪贴板就返回错误）。
func TestMacClipboardRejectsInvalidUTF8(t *testing.T) {
	cb, err := NewClipboard()
	if err != nil {
		t.Skip(err)
	}
	before := cb.ChangeCount()
	if _, err := cb.Write(Clip{Text: "a\xffb"}); err == nil {
		t.Fatal("应拒绝非法 UTF-8")
	}
	if cb.ChangeCount() != before {
		t.Fatal("剪贴板被改动了")
	}
}
