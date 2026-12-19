//go:build darwin

package desktop

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

// TestVTRefineProbe 用合成画面直接驱动 VideoToolbox（不需要屏幕录制权限），比较静止补清的几种做法：
// 每个输出帧的大小、与原图的 PSNR（经 ffmpeg 解码），以及补清之后画面变化时有没有丢帧。
// PORTAL_VT_PROBE=<输出目录> go test -run VTRefineProbe -v ./internal/desktop
func TestVTRefineProbe(t *testing.T) {
	dir := os.Getenv("PORTAL_VT_PROBE")
	if dir == "" {
		t.Skip("未设置 PORTAL_VT_PROBE")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("没有 ffmpeg")
	}
	if err := loadMac(); err != nil {
		t.Fatal(err)
	}
	cv, _ := framework("CoreVideo")
	vt, _ := framework("VideoToolbox")
	var cvPixelBufferCreate func(alloc uintptr, w, h uintptr, format uint32, attrs uintptr, out *uintptr) int32
	var lock func(pb uintptr, flags uint64) int32
	var unlock func(pb uintptr, flags uint64) int32
	var base func(pb uintptr, plane uintptr) uintptr
	var stride func(pb uintptr, plane uintptr) uintptr
	purego.RegisterLibFunc(&cvPixelBufferCreate, cv, "CVPixelBufferCreate")
	purego.RegisterLibFunc(&lock, cv, "CVPixelBufferLockBaseAddress")
	purego.RegisterLibFunc(&unlock, cv, "CVPixelBufferUnlockBaseAddress")
	purego.RegisterLibFunc(&base, cv, "CVPixelBufferGetBaseAddressOfPlane")
	purego.RegisterLibFunc(&stride, cv, "CVPixelBufferGetBytesPerRowOfPlane")
	maxQPKey, err := symbolValue(vt, "kVTCompressionPropertyKey_MaxAllowedFrameQP")
	if err != nil {
		t.Fatal(err)
	}
	const w, h = 1920, 1080
	// 类似文字的固定细节（按位置的哈希），加一块随 i 移动的窗口。
	raw := func(i int) []byte {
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
	pixel := func(f []byte) uintptr {
		var pb uintptr
		if st := cvPixelBufferCreate(0, w, h, pixelFormat420v, 0, &pb); st != 0 {
			t.Fatalf("CVPixelBufferCreate %d", st)
		}
		lock(pb, 0)
		for plane, ph := range []int{h, h / 2} {
			p, s := base(pb, uintptr(plane)), int(stride(pb, uintptr(plane)))
			b := unsafe.Slice((*byte)(cPtr(p)), s*ph)
			for py := range ph {
				copy(b[py*s:py*s+w], f[(plane*h+py)*w:])
			}
		}
		unlock(pb, 0)
		return pb
	}
	const nImg = 40
	raws := make([][]byte, nImg)
	pbs := make([]uintptr, nImg)
	for i := range raws {
		raws[i] = raw(i)
		pbs[i] = pixel(raws[i])
	}
	type scenario struct {
		name     string
		rate     int
		lowDelay bool
		qps      []int // 补清每一步的 QP 上限；0 表示不改上限，只重新编码
		noDrain  bool  // 只按帧间隔，不等排空
		auto     bool  // 由 refiner 自己安排（实际的实现）
		div      int   // 补清期间把 AverageBitRate 降到 rate/div（0 表示不改）
	}
	var cases []scenario
	for _, rate := range []int{8_000_000, 2_000_000} {
		for _, ld := range []bool{false, true} {
			if os.Getenv("PORTAL_VT_PROBE_QP") != "" {
				cases = append(cases,
					scenario{name: "QP 36→20", rate: rate, lowDelay: ld, qps: []int{36, 30, 24, 20, 20}},
					scenario{name: "QP 44→32", rate: rate, lowDelay: ld, qps: []int{44, 40, 36, 32, 32}})
			}
			if os.Getenv("PORTAL_VT_PROBE_MANUAL") != "" {
				cases = append(cases,
					scenario{name: "只重编", rate: rate, lowDelay: ld, qps: make([]int, 16)},
					scenario{name: "只重编 不等排空", rate: rate, lowDelay: ld, qps: make([]int, 16), noDrain: true})
			}
			cases = append(cases, scenario{name: "refiner", rate: rate, lowDelay: ld, qps: []int{0}, auto: true})
			if ld && os.Getenv("PORTAL_VT_PROBE_DIV") != "" {
				for _, div := range []int{2, 4, 8} {
					cases = append(cases, scenario{name: fmt.Sprintf("refiner 码率÷%d", div), rate: rate, lowDelay: ld, qps: []int{0}, auto: true, div: div})
				}
			}
		}
	}
	for _, sc := range cases {
		t.Run(fmt.Sprintf("%s %dM lowDelay=%v", sc.name, sc.rate/1e6, sc.lowDelay), func(t *testing.T) {
			type outRec struct {
				at   time.Time
				img  int
				data []byte
			}
			var mu sync.Mutex
			var outs []outRec
			imgOf := map[time.Time]int{}
			cur := 0 // 补清帧的采集时刻是重新编码的时刻，不在 imgOf 里：就是当前这张图
			start := time.Now()
			s := &macStream{start: start, fpsCap: 60, lowDelay: sc.lowDelay, out: func(smp Sample) {
				mu.Lock()
				img, ok := imgOf[smp.Captured]
				if !ok {
					img = cur
				}
				outs = append(outs, outRec{time.Now(), img, smp.Data})
				mu.Unlock()
			}}
			s.wantFPS.Store(60)
			// 低延迟时 refiner 默认关闭，这里照样打开，看补清帧有多大。
			s.refine = newRefiner("probe", sc.rate, 60, false, nil)
			if sc.auto {
				s.refine = newRefiner("probe", sc.rate, 60, false, s.refineTick)
			}
			defer s.refine.close()
			streamsMu.Lock()
			refconSeq++
			s.refcon = refconSeq
			byRefcon[s.refcon] = s
			streamsMu.Unlock()
			defer s.unregister()
			if err := s.createEncoder(w, h, sc.rate); err != nil {
				t.Fatal(err)
			}
			if sc.lowDelay {
				var st int32
				withPool(func() {
					st = vtSessionSetProperty(s.session, vtKeys["kVTCompressionPropertyKey_DataRateLimits"], dataRateLimits(sc.rate, 60))
				})
				t.Logf("DataRateLimits(%d B / %.4f s) 返回 %d", sc.rate/8/60, 1/60.0, st)
			}
			defer func() {
				vtCompressionSessionInvalidate(s.session)
				cfRelease(s.session)
			}()
			encode := func(img int) {
				withPool(func() {
					s.mu.Lock()
					if s.last != pbs[img] {
						cvPixelBufferRetain(pbs[img])
						if s.last != 0 {
							cvPixelBufferRelease(s.last)
						}
						s.last = pbs[img]
					}
					captured := time.Now()
					mu.Lock()
					imgOf[s.start.Add(max(captured.Sub(s.start), s.lastPTS+1))] = img
					cur = img
					mu.Unlock()
					s.encodeLocked(pbs[img], captured, false)
					s.mu.Unlock()
				})
			}
			count := func() int { mu.Lock(); defer mu.Unlock(); return len(outs) }
			// 1. 画面变化 30 帧
			for i := range 30 {
				encode(i)
				time.Sleep(time.Second / 60)
			}
			time.Sleep(200 * time.Millisecond)
			beforeRefine := count()
			refineStart := time.Now()
			// 2. 补清：每步等输出，再按输出大小 / 码率留出排空的时间
			setRate := func(r int) {
				withPool(func() {
					s.mu.Lock()
					vtSessionSetProperty(s.session, vtKeys["kVTCompressionPropertyKey_AverageBitRate"], uintptr(nsNumberInt(r)))
					if sc.lowDelay {
						vtSessionSetProperty(s.session, vtKeys["kVTCompressionPropertyKey_DataRateLimits"], dataRateLimits(r, 60))
					}
					s.mu.Unlock()
				})
			}
			if sc.div > 0 {
				setRate(sc.rate / sc.div)
			}
			if sc.auto {
				t0 := time.Now()
				for time.Since(t0) < 5*time.Second {
					if _, ok := s.refine.due(time.Now()); !ok {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				time.Sleep(50 * time.Millisecond)
				sc.qps = nil
			}
			for _, qp := range sc.qps {
				if qp > 0 {
					withPool(func() { vtSessionSetProperty(s.session, maxQPKey, uintptr(nsNumberInt(qp))) })
				}
				n0 := count()
				t0 := time.Now()
				encode(29)
				for count() == n0 && time.Since(t0) < 50*time.Millisecond {
					time.Sleep(time.Millisecond)
				}
				gap := time.Second / 60
				mu.Lock()
				if len(outs) > n0 && !sc.noDrain {
					gap = max(gap, time.Duration(len(outs[len(outs)-1].data))*8*time.Second/time.Duration(sc.rate))
				}
				mu.Unlock()
				time.Sleep(gap - time.Since(t0))
			}
			refineEnd := time.Now()
			afterRefine := count()
			// 3. 恢复上限，画面再变化 20 帧
			if sc.div > 0 {
				setRate(sc.rate)
			}
			if len(sc.qps) > 0 && sc.qps[0] > 0 {
				withPool(func() { vtSessionSetProperty(s.session, maxQPKey, uintptr(nsNumberInt(51))) })
			}
			for i := range 20 {
				encode(30 + i%10)
				time.Sleep(time.Second / 60)
			}
			time.Sleep(300 * time.Millisecond)

			mu.Lock()
			defer mu.Unlock()
			// 解码，与原图逐帧算 PSNR。
			sub := filepath.Join(dir, strings.NewReplacer(" ", "_", "→", "-", "=", "").Replace(t.Name()))
			_ = os.MkdirAll(sub, 0o755)
			var stream, ref []byte
			for _, o := range outs {
				stream = append(stream, o.data...)
				ref = append(ref, raws[o.img]...)
			}
			_ = os.WriteFile(filepath.Join(sub, "out.h264"), stream, 0o644)
			_ = os.WriteFile(filepath.Join(sub, "ref.yuv"), ref, 0o644)
			cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y", "-i", "out.h264", "-f", "rawvideo", "-pix_fmt", "nv12", "-s", fmt.Sprintf("%dx%d", w, h), "-i", "ref.yuv",
				"-lavfi", "[0:v]settb=1/25,setpts=N[a];[1:v]settb=1/25,setpts=N[b];[a][b]psnr=stats_file=psnr.txt", "-f", "null", "-")
			cmd.Dir = sub
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("ffmpeg: %v %s", err, b)
			}
			stats, _ := os.ReadFile(filepath.Join(sub, "psnr.txt"))
			lines := strings.Split(strings.TrimSpace(string(stats)), "\n")
			psnr := func(i int) string {
				if i >= len(lines) {
					return "?"
				}
				for _, f := range strings.Fields(lines[i]) {
					if v, ok := strings.CutPrefix(f, "psnr_y:"); ok {
						return v
					}
				}
				return "?"
			}
			line := func(from, to int) string {
				var b []string
				for i := from; i < to; i++ {
					b = append(b, fmt.Sprintf("%dB/%sdB", len(outs[i].data), psnr(i)))
				}
				return strings.Join(b, " ")
			}
			t.Logf("变化末 3 帧：%s", line(max(beforeRefine-3, 0), beforeRefine))
			t.Logf("补清 %d 步（refiner %d 帧）→ %d 帧，%dms：%s", len(sc.qps), s.refine.n, afterRefine-beforeRefine, refineEnd.Sub(refineStart).Milliseconds(), line(beforeRefine, afterRefine))
			first := "-"
			if afterRefine < len(outs) {
				first = fmt.Sprintf("%dms", outs[afterRefine].at.Sub(refineEnd).Milliseconds())
			}
			t.Logf("之后变化 20 帧 → 输出 %d 帧，首帧 %s：%s", len(outs)-afterRefine, first, line(afterRefine, min(afterRefine+6, len(outs))))
		})
	}
}
