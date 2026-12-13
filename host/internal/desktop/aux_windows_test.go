//go:build windows

package desktop

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

// TestWinAux 在主显示器上打开色度辅助码流（三种转换路径各一次），画面静止后应在主码流补完时输出辅助帧：
// 第一帧是关键帧，采集时刻晚于主码流的最后一帧。输出辅助码流（.aux.h264，可用 ffmpeg 解码查看）、
// 换算出的辅助帧拼回 4:4:4 的画面（.444.png）与主码流的 4:2:0 画面（.420.png），放大对比彩色文字。
func TestWinAux(t *testing.T) {
	// CI 的 Windows 虚拟机只有软件编码器，5 秒内主码流补不完，到不了辅助阶段。
	if os.Getenv("CI") != "" {
		t.Skip("需要硬件编码器和静止的真实桌面，在真机上运行")
	}
	src, err := NewSource()
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}
	ds, _ := src.Displays()
	var d Display
	for _, x := range ds {
		if x.Primary || d.ID == "" {
			d = x
		}
	}
	dir := diagDir(t)
	for _, mode := range []string{"zerocopy", "gpu", "cpu"} {
		t.Run(mode, func(t *testing.T) { auxOne(t, src, d, mode, filepath.Join(dir, "aux-"+mode)) })
	}
}

func auxOne(t *testing.T, src Source, d Display, mode, base string) {
	forceCPUConvert = mode == "cpu"
	zeroCopyOff = mode != "zerocopy"
	defer func() { forceCPUConvert, zeroCopyOff = false, false }()
	var mu sync.Mutex
	var mainSamples, auxSamples []Sample
	var snap, auxSnap []byte
	var sw, sh int
	snapshotHook = func(f []byte, w, h int) {
		mu.Lock()
		defer mu.Unlock()
		snap, sw, sh = slices.Clone(f), w, h
	}
	auxSnapshotHook = func(a []byte, _, _ int) {
		mu.Lock()
		defer mu.Unlock()
		auxSnap = slices.Clone(a)
	}
	defer func() { snapshotHook, auxSnapshotHook = nil, nil }()
	st, err := src.Open(d.ID, StreamConfig{Quality: QualityClear, Codec: CodecH264}, func(s Sample) {
		mu.Lock()
		defer mu.Unlock()
		if s.Aux {
			auxSamples = append(auxSamples, s)
		} else {
			mainSamples = append(mainSamples, s)
		}
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	st.(AuxStream).SetAux(true)
	t.Logf("请在这 5 秒内保持画面静止（屏幕上最好有彩色文字）")
	time.Sleep(5 * time.Second)
	ws := st.(*winStream)
	ws.mu.Lock()
	diag := ws.diag
	ws.mu.Unlock()
	st.Close()

	mu.Lock()
	defer mu.Unlock()
	t.Logf("size=%s output=%s encoder=%s zeroCopy=%v lastErr=%q refined=%d auxFrames=%d", diag.Size, diag.Output, diag.Encoder, diag.ZeroCopy, diag.LastErr, diag.Refined, diag.AuxFrames)
	if len(auxSamples) == 0 {
		t.Fatalf("没有输出辅助帧（主码流 %d 帧）", len(mainSamples))
	}
	var buf bytes.Buffer
	total := 0
	for _, s := range auxSamples {
		buf.Write(s.Data)
		total += len(s.Data)
	}
	_ = os.WriteFile(base+".aux.h264", buf.Bytes(), 0o644)
	t.Logf("辅助帧 %d 个，共 %d 字节，第一帧 %d 字节", len(auxSamples), total, len(auxSamples[0].Data))
	if !auxSamples[0].Keyframe {
		t.Error("第一个辅助帧不是关键帧")
	}
	last := mainSamples[len(mainSamples)-1]
	for i, s := range auxSamples {
		if !s.Captured.After(last.Captured) {
			t.Errorf("第 %d 个辅助帧的采集时刻 %v 不晚于主码流最后一帧 %v", i, s.Captured, last.Captured)
		}
	}
	if snap == nil || auxSnap == nil {
		t.Log("没有拿到主码流或辅助帧的画面，不输出 PNG（零拷贝路径只在有钩子时回读第一帧）")
		return
	}
	for name, pix := range map[string][]byte{".444.png": auxToRGBA(snap[:sw*sh], auxSnap, sw, sh), ".420.png": nv12ToRGBA(snap, sw, sh)} {
		img := &image.RGBA{Pix: pix, Stride: sw * 4, Rect: image.Rect(0, 0, sw, sh)}
		if f, err := os.Create(base + name); err == nil {
			_ = png.Encode(f, img)
			_ = f.Close()
		}
	}
	t.Logf("files=%s", fmt.Sprintf("%s.{aux.h264,444.png,420.png}", base))
}
