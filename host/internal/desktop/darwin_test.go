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
// PORTAL_DESKTOP_TEST=/tmp/out.h264 go test -run CaptureDarwin -v ./internal/desktop
// PORTAL_DESKTOP_HDR=1 时按 HDR（HEVC Main10，BT.2020 PQ）采集编码，输出 .h265。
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
	var queue, encode durRing
	frames, keys := 0, 0
	codec := CodecH264
	if os.Getenv("PORTAL_DESKTOP_HDR") != "" {
		hs := src.(HDRSource)
		t.Logf("HDR()=%v HDRDisplay(%s)=%v", hs.HDR(), ds[0].ID, hs.HDRDisplay(ds[0].ID))
		codec = CodecHEVC10
	}
	s, err := src.Open(ds[0].ID, StreamConfig{Quality: QualityClear, Codec: codec}, func(smp Sample) {
		mu.Lock()
		defer mu.Unlock()
		data = append(data, smp.Data...)
		frames++
		if !smp.Submitted.IsZero() {
			queue.add(smp.Submitted.Sub(smp.Captured))
			encode.add(smp.Encoded.Sub(smp.Submitted))
		}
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
	// 延迟：画面要有变化才有帧，跑的时候拖动一个窗口或播放视频。
	t.Logf("queue %+v; encode %+v", queue.percentiles(), encode.percentiles())
	if frames == 0 || keys < 2 {
		t.Fatalf("frames=%d keyframes=%d", frames, keys)
	}
	if err := os.WriteFile(filepath.Clean(outPath), data, 0o644); err != nil {
		t.Fatal(err)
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
