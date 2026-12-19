//go:build windows

package desktop

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// probeRefine 按静止补清的实际调度（refiner）在各个硬件 MFT 上重新编码静止画面：先变化 30 帧，静止后补清，再变化 20 帧。
// 记录每帧大小、补清用时与补清之后变化帧的延迟；码流与原图写进 portal-diag，拿到装了 ffmpeg 的机器上算 PSNR：
//
//	ffmpeg -i out.h264 -f rawvideo -pix_fmt nv12 -s 1920x1080 -i ref.yuv -lavfi "[0:v]settb=1/25,setpts=N[a];[1:v]settb=1/25,setpts=N[b];[a][b]psnr=stats_file=psnr.txt" -f null -
//
// ref.yuv 是 NV12。两路都要按帧序号重排时间戳：MFT 的码流带 VUI 帧率，直接比会把第 N 帧和别的帧配对（AMD 上算出约 12 dB）。
// AV1 的码流是 .obu（用 -f obu -i out.obu）。
func probeRefine(t *testing.T) {
	const w, h = 1920, 1080
	raws := make([][]byte, 40)
	for i := range raws {
		raws[i] = screenFrame(w, h, i)
	}
	dir := diagDir(t)
	for _, codec := range []Codec{CodecH264, CodecAV1} {
		for ei, info := range enumEncoders(codec) {
			if !info.Hardware {
				info.act.release()
				continue
			}
			for _, rate := range []int{8_000_000, 2_000_000} {
				if rate != 8_000_000 {
					// 每个码率重新打开：enumEncoders 的 activate 只能用一次。
					list := enumEncoders(codec)
					for i, it := range list {
						if i == ei {
							info = it
						} else {
							it.act.release()
						}
					}
				}
				refineOnce(t, dir, codec, info, ei, rate, raws, w, h)
			}
		}
	}
}

// screenFrame 生成接近屏幕内容的 NV12：按位置哈希的类似文字的固定细节，加一块随 i 移动的窗口（与 refine_darwin_test.go 相同）。
func screenFrame(w, h, i int) []byte {
	f := make([]byte, w*h*3/2)
	for py := range h {
		for px := range w {
			x := uint32(px*7919+py*104729) * 2654435761
			v := 235
			if (x>>27)%4 == 0 && py%16 < 11 {
				v = 30
			}
			if wx := px - i*40; wx >= 200 && wx < 900 && py >= 200 && py < 700 {
				v = 60 + (wx+py)%120
			}
			f[py*w+px] = byte(v)
		}
	}
	for j := w * h; j < len(f); j++ {
		f[j] = byte(128 + (j%w/40+j/w)%8)
	}
	return f
}

func refineOnce(t *testing.T, dir string, codec Codec, info encoderInfo, idx, rate int, raws [][]byte, w, h int) {
	type rec struct {
		at   time.Time
		img  int
		data []byte
	}
	var mu sync.Mutex
	var outs []rec
	imgOf := map[int64]int{}
	cur := 0
	r := newRefiner("probe", rate, maxFPS, false, nil)
	var e *mfEncoder
	out := func(s Sample) {
		r.output(time.Now(), len(s.Data))
		mu.Lock()
		defer mu.Unlock()
		img, ok := imgOf[int64(s.Captured.Sub(e.start)/100)]
		if !ok {
			img = cur
		}
		outs = append(outs, rec{time.Now(), img, s.Data})
	}
	name := info.Name
	var err error
	e, err = openEncoder(info, codec, w, h, rateConfig{bitRate: rate}, out, nil, 0)
	if err != nil {
		t.Logf("%s %s：打开失败：%v", codec, name, err)
		return
	}
	defer e.Close()
	encode := func(img int, at time.Time) {
		mu.Lock()
		cur = img
		mu.Unlock()
		e.EncodeAt(raws[img], img == 0 && len(outs) == 0, at)
		e.mu.Lock()
		in := e.lastIn
		e.mu.Unlock()
		mu.Lock()
		imgOf[in] = img
		mu.Unlock()
	}
	count := func() int { mu.Lock(); defer mu.Unlock(); return len(outs) }
	for i := range 30 {
		encode(i, time.Now())
		r.changed(time.Now())
		time.Sleep(time.Second / 60)
	}
	before := count()
	start := time.Now()
	for time.Since(start) < 6*time.Second {
		now := time.Now()
		at, ok := r.due(now)
		if !ok {
			break
		}
		if at.After(now) {
			time.Sleep(min(at.Sub(now), refinePoll))
			continue
		}
		if e.Busy() {
			r.delay(now, now.Add(time.Second/maxFPS))
			continue
		}
		r.refined(now)
		encode(29, now)
	}
	time.Sleep(50 * time.Millisecond)
	took, after := time.Since(start), count()
	changeAt := time.Now()
	for i := range 20 {
		encode(30+i%10, time.Now())
		time.Sleep(time.Second / 60)
	}
	time.Sleep(300 * time.Millisecond)
	stats := e.stats()

	mu.Lock()
	defer mu.Unlock()
	sizes := func(from, to int) string {
		var b []string
		for _, o := range outs[from:to] {
			b = append(b, fmt.Sprint(len(o.data)))
		}
		return strings.Join(b, " ")
	}
	first := "-"
	if after < len(outs) {
		first = fmt.Sprintf("%dms", outs[after].at.Sub(changeAt).Milliseconds())
	}
	ext := "h264"
	if codec == CodecAV1 {
		ext = "obu"
	}
	sub := filepath.Join(dir, fmt.Sprintf("refine-%s-%d-%dM", strings.TrimPrefix(string(codec), "video/"), idx, rate/1_000_000))
	_ = os.MkdirAll(sub, 0o755)
	var stream, ref []byte
	for _, o := range outs {
		stream = append(stream, o.data...)
		ref = append(ref, raws[o.img]...)
	}
	werr := os.WriteFile(filepath.Join(sub, "out."+ext), stream, 0o644)
	if werr == nil {
		werr = os.WriteFile(filepath.Join(sub, "ref.yuv"), ref, 0o644)
	}
	t.Logf("== %s %q %d Mbps：%s\n    变化 30 帧 → %d 帧，末 3 帧：%s\n    补清 %d 次 → %d 帧，%v：%s\n    之后变化 20 帧 → %d 帧，首帧 %s：%s\n    写入 %s %v",
		codec, name, rate/1_000_000, stats, before, sizes(max(before-3, 0), before), r.n, after-before, took.Round(time.Millisecond), sizes(before, after),
		len(outs)-after, first, sizes(after, min(after+8, len(outs))), sub, werr)
}
