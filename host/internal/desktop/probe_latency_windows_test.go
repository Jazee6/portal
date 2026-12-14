//go:build windows

package desktop

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"
)

// TestWinLatencyProbe 量 Windows 硬件编码器每一帧的延迟，按真实的帧间隔送帧（不是连续猛送），
// 把“交给编码器 → 输出”拆成两段：在 pending 里等编码器要输入（Submitted→Fed），与编码器处理（Fed→Encoded）。
// 编码器压着一帧、等下一帧送入才输出时，Fed→Encoded 约等于帧间隔；NeedInput 来得晚时 Submitted→Fed 约等于帧间隔。
// 每个编码器分系统内存与零拷贝（纹理样本）两条路径，各打开两次（零拷贝曾出现第一次打开压住十几帧的情况）；
// 最后在画面静止 1 秒后强制关键帧，量关键帧的延迟。
//
//	desktop.test.exe -test.v -test.run TestWinLatencyProbe
func TestWinLatencyProbe(t *testing.T) {
	defer comThread()()
	if err := loadMF(); err != nil {
		t.Fatalf("Media Foundation: %v", err)
	}
	const w, h = 2560, 1440
	frames := make([][]byte, 30)
	for i := range frames {
		frames[i] = syntheticFrame(w, h, i)
	}
	dev, ctx, mgr, err := newProbeDevice()
	if err != nil {
		t.Logf("建 D3D11 设备失败，只测系统内存：%v", err)
	} else {
		defer dev.release()
		defer ctx.release()
		defer mgr.release()
	}
	var staging com
	ring := make([]com, 8)
	if mgr != 0 {
		if staging, err = newTexture(dev, w, h, dxgiFormatNV12, d3d11UsageStaging, 0, d3d11CPUAccessWrite); err != nil {
			t.Fatalf("staging 纹理：%v", err)
		}
		defer staging.release()
		for i := range ring {
			if ring[i], err = newTexture(dev, w, h, dxgiFormatNV12, d3d11UsageDefault, d3d11BindRenderTarget|d3d11BindShaderRes, 0); err != nil {
				t.Fatalf("NV12 纹理：%v", err)
			}
			defer ring[i].release()
		}
	}
	// upload 把第 i 帧放进 ring 里的一张纹理（模拟采集与颜色转换后的纹理），不计入延迟。
	upload := func(i int) com {
		var m mappedSubresource
		if check("Map", vcall(ctx, ctxMap, uintptr(staging), 0, d3d11MapWrite, 0, uintptr(unsafe.Pointer(&m)))) != nil {
			return 0
		}
		pitch := int(m.RowPitch)
		dst := unsafe.Slice((*byte)(cPtr(m.Data)), pitch*h*3/2)
		f := frames[i%len(frames)]
		for y := range h * 3 / 2 {
			copy(dst[y*pitch:y*pitch+w], f[y*w:(y+1)*w])
		}
		vcall(ctx, ctxUnmap, uintptr(staging), 0)
		tex := ring[i%len(ring)]
		vcall(ctx, ctxCopyResource, uintptr(tex), uintptr(staging))
		return tex
	}
	for _, codec := range []Codec{CodecH264, CodecAV1} {
		for _, info := range enumEncoders(codec) {
			if !info.Hardware {
				info.act.release()
				continue
			}
			name := info.Name
			info.act.release()
			for _, zc := range []bool{false, true} {
				if zc && mgr == 0 {
					continue
				}
				for run := 1; run <= 2; run++ {
					// 每次重新枚举拿一个新的 IMFActivate（打开后由编码器持有）。
					var fresh encoderInfo
					for _, i := range enumEncoders(codec) {
						if i.Name == name && fresh.act == 0 {
							fresh = i
						} else {
							i.act.release()
						}
					}
					if fresh.act == 0 {
						continue
					}
					probeLatencyRun(t, fmt.Sprintf("%s %q 零拷贝=%v 第 %d 次", codec, name, zc, run), fresh, codec, w, h, zc, mgr, frames, upload)
				}
			}
		}
	}
}

type latencyRec struct {
	sub, fed, enc time.Time
}

func probeLatencyRun(t *testing.T, label string, info encoderInfo, codec Codec, w, h int, zc bool, mgr com, frames [][]byte, upload func(int) com) {
	var mu sync.Mutex
	recs := map[time.Time]latencyRec{} // 按 Captured
	var keyOut []time.Time
	out := func(s Sample) {
		mu.Lock()
		defer mu.Unlock()
		if !s.Captured.IsZero() {
			recs[s.Captured] = latencyRec{s.Submitted, s.Fed, s.Encoded}
		}
		if s.Keyframe {
			keyOut = append(keyOut, s.Captured)
		}
	}
	var m com
	if zc {
		m = mgr
	}
	e, err := openEncoder(info, codec, w, h, rateConfig{bitRate: 8_000_000, fps: 60}, out, nil, m)
	if err != nil {
		t.Logf("%s：打开失败：%v", label, err)
		return
	}
	defer e.Close()
	if zc && !e.gpu {
		t.Logf("%s：没有绑定设备管理器（%s），跳过", label, e.gpuNote)
		return
	}
	t.Logf("== %s（async=%v）", label, e.async)
	k := 0
	submit := func(key bool) time.Time {
		captured := time.Now()
		if zc {
			tex := upload(k)
			s, err := textureSample(tex)
			if err != nil {
				t.Logf("    textureSample：%v", err)
				return time.Time{}
			}
			captured = time.Now()
			e.EncodeSample(s, key, captured)
		} else {
			e.EncodeAt(frames[k%len(frames)], key, captured)
		}
		k++
		// 输出的 Captured 按 100 ns 截断（样本时间）。
		return e.start.Add(captured.Sub(e.start) / 100 * 100)
	}
	report := func(what string, sent []time.Time) {
		time.Sleep(300 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		var wait, proc, total []time.Duration
		got := 0
		for _, c := range sent {
			r, ok := recs[c]
			if !ok {
				continue
			}
			got++
			total = append(total, r.enc.Sub(r.sub))
			if !r.fed.IsZero() {
				wait = append(wait, r.fed.Sub(r.sub))
				proc = append(proc, r.enc.Sub(r.fed))
			}
		}
		t.Logf("    %s：输出 %d/%d；总计 %s；等输入 %s；编码器处理 %s", what, got, len(sent), latencyPct(total), latencyPct(wait), latencyPct(proc))
	}
	for _, gap := range []time.Duration{time.Second / 60, time.Second / 30, 100 * time.Millisecond} {
		n := min(int(2*time.Second/gap), 90)
		sent := make([]time.Time, 0, n)
		for i := range n {
			sent = append(sent, submit(i == 0 && gap == time.Second/60))
			time.Sleep(gap)
		}
		report(fmt.Sprintf("间隔 %v", gap.Round(100*time.Microsecond)), sent[min(5, len(sent)):])
	}
	// 静止 1 秒后强制关键帧（AMD 零拷贝上量到过 95 ms）。
	var keys []time.Time
	for range 3 {
		time.Sleep(time.Second)
		keys = append(keys, submit(true))
	}
	report("静止 1 秒后的关键帧", keys)
	mu.Lock()
	nk := 0
	for _, c := range keys {
		if slices.Contains(keyOut, c) {
			nk++
		}
	}
	mu.Unlock()
	t.Logf("    其中标为关键帧的 %d/%d；%s", nk, len(keys), strings.TrimSpace(e.stats()))
}

func latencyPct(d []time.Duration) string {
	if len(d) == 0 {
		return "无"
	}
	s := slices.Clone(d)
	slices.Sort(s)
	at := func(q float64) time.Duration {
		return s[min(int(q*float64(len(s))), len(s)-1)].Round(100 * time.Microsecond)
	}
	return fmt.Sprintf("p50 %v p95 %v max %v", at(0.5), at(0.95), s[len(s)-1].Round(100*time.Microsecond))
}
