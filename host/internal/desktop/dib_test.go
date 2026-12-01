package desktop

import (
	"encoding/binary"
	"image"
	"image/color"
	"testing"
)

func TestDIBRoundTrip(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	src.SetNRGBA(0, 0, color.NRGBA{255, 0, 0, 255})
	src.SetNRGBA(2, 1, color.NRGBA{0, 0, 255, 128})
	got, err := dibToImage(imageToDIB(src))
	if err != nil {
		t.Fatal(err)
	}
	if got.NRGBAAt(0, 0) != (color.NRGBA{255, 0, 0, 255}) || got.NRGBAAt(2, 1) != (color.NRGBA{0, 0, 255, 128}) {
		t.Errorf("往返后像素不一致：%v %v", got.NRGBAAt(0, 0), got.NRGBAAt(2, 1))
	}
}

func TestDIB24AndOpaqueAlpha(t *testing.T) {
	// 2×1、24 位、自上而下：蓝、白；行距补齐到 8 字节。
	b := make([]byte, 40+8)
	le := binary.LittleEndian
	le.PutUint32(b, 40)
	le.PutUint32(b[4:], 2)
	le.PutUint32(b[8:], uint32(0xffffffff)) // -1
	le.PutUint16(b[12:], 1)
	le.PutUint16(b[14:], 24)
	copy(b[40:], []byte{255, 0, 0, 255, 255, 255})
	img, err := dibToImage(b)
	if err != nil {
		t.Fatal(err)
	}
	if img.NRGBAAt(0, 0) != (color.NRGBA{0, 0, 255, 255}) || img.NRGBAAt(1, 0) != (color.NRGBA{255, 255, 255, 255}) {
		t.Errorf("像素：%v %v", img.NRGBAAt(0, 0), img.NRGBAAt(1, 0))
	}
	// 32 位 BI_RGB 且 alpha 全 0：当作不透明。
	le.PutUint16(b[14:], 32)
	b = append(b[:40], 0, 0, 255, 0, 0, 255, 0, 0)
	img, err = dibToImage(b)
	if err != nil || img.NRGBAAt(0, 0) != (color.NRGBA{255, 0, 0, 255}) {
		t.Errorf("32 位 alpha 0：%v %v", img, err)
	}
	if _, err := dibToImage(b[:44]); err == nil {
		t.Error("截断的 DIB 应当报错")
	}
}
