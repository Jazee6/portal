//go:build windows

package desktop

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TestWinHEVC 在主显示器上编 3 秒 SDR 的 HEVC Main（三种转换路径各一次），码流写进 portal-diag。
// 用 ffprobe 检查应为 hevc Main、yuv420p、bt709：
//
//	ffprobe -show_streams portal-diag/hevc-zerocopy.h265
func TestWinHEVC(t *testing.T) {
	src, err := NewSource()
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}
	if !src.(HEVCSource).HEVC() {
		t.Skip("没有接受 NV12 的硬件 HEVC 编码器")
	}
	ds, _ := src.Displays()
	var d Display
	for _, x := range ds {
		if x.Primary {
			d = x
		}
	}
	dir := diagDir(t)
	for _, mode := range []string{"zerocopy", "gpu", "cpu"} {
		t.Run(mode, func(t *testing.T) {
			zeroCopyOff = mode != "zerocopy"
			forceCPUConvert = mode == "cpu"
			defer func() { zeroCopyOff, forceCPUConvert = false, false }()
			var mu sync.Mutex
			var buf bytes.Buffer
			frames, keys := 0, 0
			st, err := src.Open(d.ID, StreamConfig{Quality: QualityClear, Codec: CodecHEVC}, func(s Sample) {
				mu.Lock()
				defer mu.Unlock()
				buf.Write(s.Data)
				frames++
				if s.Keyframe {
					keys++
				}
			})
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			time.Sleep(time.Second)
			st.Keyframe()
			time.Sleep(2 * time.Second)
			ws := st.(*winStream)
			ws.mu.Lock()
			diag := ws.diag
			ws.mu.Unlock()
			st.Close()
			mu.Lock()
			defer mu.Unlock()
			file := filepath.Join(dir, "hevc-"+mode+".h265")
			werr := os.WriteFile(file, buf.Bytes(), 0o644)
			t.Logf("size=%s output=%s encoder=%s zeroCopy=%v lastErr=%q frames=%d keyframes=%d bytes=%d → %s %v",
				diag.Size, diag.Output, diag.Encoder, diag.ZeroCopy, diag.LastErr, frames, keys, buf.Len(), file, werr)
			if frames == 0 || keys == 0 {
				t.Errorf("没有输出（或没有关键帧）")
			}
			if !hevcHasVPS(buf.Bytes()) {
				t.Errorf("码流里没有 VPS")
			}
		})
	}
}

// TestWinHDR 在开着 HDR 的显示器（没有时用主显示器）上编 3 秒 HEVC Main10，码流写进 portal-diag（三种转换路径各一次）。
// 用 ffprobe 检查应为 hevc Main 10、yuv420p10le、tv、bt2020nc / smpte2084 / bt2020：
//
//	ffprobe -show_streams portal-diag/hdr-zerocopy.h265
func TestWinHDR(t *testing.T) {
	src, err := NewSource()
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}
	hs := src.(HDRSource)
	if !hs.HDR() {
		t.Skip("没有接受 P010 的硬件 HEVC 编码器")
	}
	ds, _ := src.Displays()
	var d Display
	for _, x := range ds {
		if hs.HDRDisplay(x.ID) || (d.ID == "" && x.Primary) {
			d = x
		}
	}
	t.Logf("display=%s hdr=%v", d.ID, hs.HDRDisplay(d.ID))
	dir := diagDir(t)
	for _, mode := range []string{"zerocopy", "gpu"} {
		t.Run(mode, func(t *testing.T) {
			zeroCopyOff = mode != "zerocopy"
			defer func() { zeroCopyOff = false }()
			var mu sync.Mutex
			var buf bytes.Buffer
			frames, keys := 0, 0
			st, err := src.Open(d.ID, StreamConfig{Quality: QualityClear, Codec: CodecHEVC10}, func(s Sample) {
				mu.Lock()
				defer mu.Unlock()
				buf.Write(s.Data)
				frames++
				if s.Keyframe {
					keys++
				}
			})
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			time.Sleep(3 * time.Second)
			ws := st.(*winStream)
			ws.mu.Lock()
			diag := ws.diag
			ws.mu.Unlock()
			st.Close()
			mu.Lock()
			defer mu.Unlock()
			file := filepath.Join(dir, "hdr-"+mode+".h265")
			werr := os.WriteFile(file, buf.Bytes(), 0o644)
			t.Logf("size=%s output=%s encoder=%s zeroCopy=%v hdr=%v white=%v note=%q lastErr=%q frames=%d keyframes=%d bytes=%d → %s %v",
				diag.Size, diag.Output, diag.Encoder, diag.ZeroCopy, diag.HDR, diag.White, diag.HDRNote, diag.LastErr, frames, keys, buf.Len(), file, werr)
			if frames == 0 || keys == 0 {
				t.Errorf("没有输出（或没有关键帧）")
			}
			if !hevcHasVPS(buf.Bytes()) {
				t.Errorf("码流里没有 VPS")
			}
		})
	}
}
