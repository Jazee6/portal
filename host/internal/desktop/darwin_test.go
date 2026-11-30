//go:build darwin

package desktop

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TestCaptureDarwin 采集主显示器约 2 秒并写出 Annex B 文件，需要屏幕录制权限：
// PORTAL_DESKTOP_TEST=/tmp/out.h264 go test -run CaptureDarwin ./internal/desktop
func TestCaptureDarwin(t *testing.T) {
	outPath := os.Getenv("PORTAL_DESKTOP_TEST")
	if outPath == "" {
		t.Skip("未设置 PORTAL_DESKTOP_TEST")
	}
	src, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	ds, err := src.Displays()
	if err != nil || len(ds) == 0 {
		t.Fatalf("Displays: %v %v", ds, err)
	}
	t.Logf("displays: %+v", ds)
	var mu sync.Mutex
	var data []byte
	frames, keys := 0, 0
	s, err := src.Open(ds[0].ID, func(smp Sample) {
		mu.Lock()
		defer mu.Unlock()
		data = append(data, smp.Data...)
		frames++
		if smp.Keyframe {
			keys++
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	s.Keyframe() // 画面静止时也要补出关键帧
	time.Sleep(time.Second)
	s.Close()
	mu.Lock()
	defer mu.Unlock()
	t.Logf("frames=%d keyframes=%d bytes=%d", frames, keys, len(data))
	if frames == 0 || keys < 2 {
		t.Fatalf("frames=%d keyframes=%d", frames, keys)
	}
	if err := os.WriteFile(filepath.Clean(outPath), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestOutputSize(t *testing.T) {
	for _, c := range []struct{ w, h, ow, oh int }{
		{1920, 1080, 1920, 1080}, {3024, 1964, 2462, 1600}, {5120, 2880, 2560, 1440}, {1366, 768, 1366, 768},
	} {
		if w, h := outputSize(c.w, c.h); w != c.ow || h != c.oh {
			t.Errorf("outputSize(%d,%d) = %d,%d, want %d,%d", c.w, c.h, w, h, c.ow, c.oh)
		}
	}
}

func TestSplitAVCC(t *testing.T) {
	nals, ok := splitAVCC([]byte{0, 0, 0, 2, 0x65, 1, 0, 0, 0, 1, 0x41})
	if !ok || len(nals) != 2 || len(nals[0]) != 2 || nals[1][0] != 0x41 {
		t.Fatalf("splitAVCC: %v %v", nals, ok)
	}
	if _, ok := splitAVCC([]byte{0, 0, 0, 9, 1}); ok {
		t.Fatal("截断的数据应失败")
	}
}
