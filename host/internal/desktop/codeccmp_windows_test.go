//go:build windows

package desktop

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"
)

// TestWinCodecCompare 在同一段内容上比较 H.264、SDR HEVC Main、设了 MinQP 的 HEVC（限制关键帧大小）
// 与设了 ScenarioInfo = DisplayRemoting 的 HEVC：生产配置（newEncoder、CBR），按 Host 低码率时的帧率送帧，
// 统计去掉填充后的码率、每帧大小，以及关键帧之后连续多少帧小于 200 字节（编码器跳帧还码率，画面冻住）。
// 内容有两种：主显示器上采到的真实桌面（缩到 1920×1080 以内），与 screenFrame 合成画面（码流写进 portal-diag/cmp-*，
// 在装了 ffmpeg 的机器上按 screenFrame(i % 40) 算 PSNR，两路都按帧序号重排时间戳，见 refine_windows_test.go）。
// 只记录，不判失败：
//
//	set PORTAL_DIAG_LOWRATE=1 && desktop.test.exe -test.v -test.run TestWinCodecCompare
func TestWinCodecCompare(t *testing.T) {
	skipLowRate(t)
	desk, dw, dh := deskFrames(t)
	defer comThread()()
	if err := loadMF(); err != nil {
		t.Fatalf("Media Foundation: %v", err)
	}
	const w, h = 1920, 1080
	synth := make([][]byte, 40)
	for i := range synth {
		synth[i] = screenFrame(w, h, i)
	}
	dir := diagDir(t)
	type content struct {
		name   string
		frames [][]byte
		w, h   int
	}
	contents := []content{{"synth", synth, w, h}}
	if len(desk) > 0 {
		contents = append([]content{{"desk", desk, dw, dh}}, contents...)
	}
	cases := []struct{ rate, fps int }{{3_000_000, 60}, {1_500_000, 30}, {800_000, 30}, {300_000, 15}}
	arms := []struct {
		name     string
		codec    Codec
		minQP    int
		scenario bool
	}{{"h264", CodecH264, 0, false}, {"hevc", CodecHEVC, 0, false}, {"hevc-minqp32", CodecHEVC, 32, false},
		{"hevc-minqp38", CodecHEVC, 38, false}, {"hevc-scenario", CodecHEVC, 0, true}}
	for _, ct := range contents {
		for _, c := range cases {
			for _, a := range arms {
				if a.scenario && (ct.name != "synth" || c.rate != 3_000_000) {
					continue
				}
				compareOnce(t, dir, ct.name, ct.frames, ct.w, ct.h, a.name, a.codec, a.minQP, a.scenario, c.rate, c.fps)
			}
		}
	}
}

func compareOnce(t *testing.T, dir, content string, frames [][]byte, w, h int, arm string, codec Codec, minQP int, scenario bool, rate, fps int) {
	hevcScenario = scenario
	var mu sync.Mutex
	var buf bytes.Buffer
	var sizes []int
	keys := 0
	e, err := newEncoder(codec, w, h, rateConfig{bitRate: rate, fps: fps}, encoderPrefer, func(s Sample) {
		d := dropFiller(codec, s.Data)
		mu.Lock()
		defer mu.Unlock()
		buf.Write(d)
		sizes = append(sizes, len(d))
		if s.Keyframe {
			keys++
		}
	}, nil, 0)
	hevcScenario = false
	if err != nil {
		t.Logf("%s / %s / %.1f Mbps：打不开：%v", content, arm, float64(rate)/1e6, err)
		return
	}
	note := ""
	if minQP > 0 {
		note = "MinQP " + setCodecValue(e, &codecMinQP, uint32(minQP))
	}
	e.mu.Lock()
	note += " ScenarioInfo=" + codecValue(e, &codecScenarioInfo)
	e.mu.Unlock()
	const d = 4 * time.Second
	n := int(d / (time.Second / time.Duration(fps)))
	tick := time.NewTicker(time.Second / time.Duration(fps))
	for i := range n {
		e.Encode(frames[i%len(frames)], i == 0)
		<-tick.C
	}
	tick.Stop()
	time.Sleep(300 * time.Millisecond)
	name := e.info.Name
	e.Close()
	mu.Lock()
	defer mu.Unlock()
	if len(sizes) == 0 {
		t.Logf("%s / %s / %.1f Mbps：没有输出", content, arm, float64(rate)/1e6)
		return
	}
	// 跳过前 1/3 的输出（码率控制收敛）再算码率。
	skip := min(len(sizes), n/3)
	tail, maxSize := 0, 0
	for _, s := range sizes[skip:] {
		tail += s
		maxSize = max(maxSize, s)
	}
	frozen := 0
	for _, s := range sizes[1:] {
		if s >= 200 {
			break
		}
		frozen++
	}
	sec := (d - d/3).Seconds()
	file := ""
	if content == "synth" {
		ext := map[Codec]string{CodecH264: "h264", CodecHEVC: "h265"}[codec]
		file = filepath.Join(dir, fmt.Sprintf("cmp-%s-%d.%s", arm, rate/1000, ext))
		if err := os.WriteFile(file, buf.Bytes(), 0o644); err != nil {
			t.Errorf("WriteFile: %v", err)
		}
		file = " → " + filepath.Base(file)
	}
	t.Logf("%-5s / %-13s / 目标 %.1f Mbps @ %d fps / %s /%s：送 %d 帧、出 %d 帧、%d 个关键帧，首帧 %d KB，之后冻 %d 帧（%.1f 秒），后段实际 %.2f Mbps（%.1f 倍），平均每帧 %.1f KB，最大 %d KB%s",
		content, arm, float64(rate)/1e6, fps, name, note, n, len(sizes), keys, sizes[0]/1024, frozen, float64(frozen)/float64(fps),
		float64(tail)*8/sec/1e6, float64(tail)*8/sec/float64(rate), float64(tail)/float64(max(len(sizes)-skip, 1))/1024, maxSize/1024, file)
}

// deskFrames 在主显示器上按流畅档（1920×1080 以内）采集约 3 秒，收集送进编码器的 NV12（最多 40 帧）。
// 不用零拷贝，每一帧都经 snapshotHook 交出来。采不到时返回空。
func deskFrames(t *testing.T) (frames [][]byte, w, h int) {
	src, err := NewSource()
	if err != nil {
		t.Logf("真实桌面：NewSource: %v", err)
		return nil, 0, 0
	}
	ds, _ := src.Displays()
	var id string
	for _, d := range ds {
		if d.Primary {
			id = d.ID
		}
	}
	zeroCopyOff = true
	var mu sync.Mutex
	snapshotHook = func(f []byte, fw, fh int) {
		mu.Lock()
		defer mu.Unlock()
		if len(frames) < 40 {
			frames, w, h = append(frames, slices.Clone(f)), fw, fh
		}
	}
	defer func() { snapshotHook, zeroCopyOff = nil, false }()
	st, err := src.Open(id, StreamConfig{Quality: QualitySmooth, Codec: CodecH264}, func(Sample) {})
	if err != nil {
		t.Logf("真实桌面：Open: %v", err)
		return nil, 0, 0
	}
	time.Sleep(3 * time.Second)
	st.Close()
	mu.Lock()
	defer mu.Unlock()
	t.Logf("真实桌面：%d 帧，%d×%d", len(frames), w, h)
	return frames, w, h
}
