//go:build windows

package desktop

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TestWinCodecCompare 在同一段屏幕内容上比较 H.264、SDR HEVC Main 与设了 ScenarioInfo = DisplayRemoting 的 HEVC：
// 生产配置（newEncoder、CBR），1920×1080，按 Host 低码率时的帧率送 screenFrame（固定的类似文字的细节加一块移动的窗口），
// 统计去掉填充后的码率、每帧大小，码流写进 portal-diag/cmp-*。只记录，不判失败：
//
//	set PORTAL_DIAG_LOWRATE=1 && desktop.test.exe -test.v -test.run TestWinCodecCompare
//
// PSNR 在装了 ffmpeg 的机器上算：原图是 screenFrame(i % 40)（i 为送帧序号），两路都按帧序号重排时间戳（见 refine_windows_test.go）。
func TestWinCodecCompare(t *testing.T) {
	skipLowRate(t)
	defer comThread()()
	if err := loadMF(); err != nil {
		t.Fatalf("Media Foundation: %v", err)
	}
	const w, h = 1920, 1080
	raws := make([][]byte, 40)
	for i := range raws {
		raws[i] = screenFrame(w, h, i)
	}
	dir := diagDir(t)
	cases := []struct{ rate, fps int }{{3_000_000, 60}, {1_500_000, 30}, {800_000, 30}, {300_000, 15}}
	arms := []struct {
		name     string
		codec    Codec
		scenario bool
		ext      string
	}{{"h264", CodecH264, false, "h264"}, {"hevc", CodecHEVC, false, "h265"}, {"hevc-scenario", CodecHEVC, true, "h265"}}
	for _, c := range cases {
		for _, a := range arms {
			hevcScenario = a.scenario
			var mu sync.Mutex
			var buf bytes.Buffer
			var sizes []int
			keys, filler := 0, 0
			e, err := newEncoder(a.codec, w, h, rateConfig{bitRate: c.rate, fps: c.fps}, encoderPrefer, func(s Sample) {
				d := dropFiller(a.codec, s.Data)
				mu.Lock()
				defer mu.Unlock()
				buf.Write(d)
				sizes = append(sizes, len(d))
				filler += len(s.Data) - len(d)
				if s.Keyframe {
					keys++
				}
			}, nil, 0)
			hevcScenario = false
			if err != nil {
				t.Logf("%s / %.1f Mbps：打不开：%v", a.name, float64(c.rate)/1e6, err)
				continue
			}
			e.mu.Lock()
			scenario := codecValue(e, &codecScenarioInfo)
			e.mu.Unlock()
			const d = 4 * time.Second
			n := int(d / (time.Second / time.Duration(c.fps)))
			tick := time.NewTicker(time.Second / time.Duration(c.fps))
			for i := range n {
				e.Encode(raws[i%len(raws)], i == 0)
				<-tick.C
			}
			tick.Stop()
			time.Sleep(300 * time.Millisecond)
			name := e.info.Name
			e.Close()
			mu.Lock()
			// 跳过前 1/3 秒数的输出（码率控制收敛）再算码率。
			skip := min(len(sizes), n/3)
			tail, maxSize := 0, 0
			for _, s := range sizes[skip:] {
				tail += s
				maxSize = max(maxSize, s)
			}
			sec := (d - d/3).Seconds()
			file := filepath.Join(dir, fmt.Sprintf("cmp-%s-%d.%s", a.name, c.rate/1000, a.ext))
			werr := os.WriteFile(file, buf.Bytes(), 0o644)
			t.Logf("%-13s / 目标 %.1f Mbps @ %d fps / %s / ScenarioInfo=%s：送 %d 帧、出 %d 帧、%d 个关键帧，后段实际 %.2f Mbps（%.1f 倍），平均每帧 %.1f KB，最大 %d KB，首帧 %d KB，填充 %d B → %s %v",
				a.name, float64(c.rate)/1e6, c.fps, name, scenario, n, len(sizes), keys, float64(tail)*8/sec/1e6, float64(tail)*8/sec/float64(c.rate),
				float64(tail)/float64(max(len(sizes)-skip, 1))/1024, maxSize/1024, sizes[0]/1024, filler, filepath.Base(file), werr)
			mu.Unlock()
		}
	}
}
