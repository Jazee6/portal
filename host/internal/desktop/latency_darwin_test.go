package desktop

import (
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// TestVTLatencyProbe 用合成画面直接驱动 VideoToolbox，量“提交到编码回调”的耗时，
// 看编码器是不是压着一帧、等下一帧送入才输出上一帧。
// PORTAL_VT_LATENCY=1 go test -run VTLatencyProbe -v ./internal/desktop
func TestVTLatencyProbe(t *testing.T) {
	if os.Getenv("PORTAL_VT_LATENCY") == "" {
		t.Skip("未设置 PORTAL_VT_LATENCY")
	}
	if err := loadMac(); err != nil {
		t.Fatal(err)
	}
	cv, _ := framework("CoreVideo")
	vt, _ := framework("VideoToolbox")
	var cvPixelBufferCreate func(alloc uintptr, w, h uintptr, format uint32, attrs uintptr, out *uintptr) int32
	var complete func(session uintptr, until cmTime) int32
	purego.RegisterLibFunc(&cvPixelBufferCreate, cv, "CVPixelBufferCreate")
	purego.RegisterLibFunc(&complete, vt, "VTCompressionSessionCompleteFrames")
	maxDelayKey, err := symbolValue(vt, "kVTCompressionPropertyKey_MaxFrameDelayCount")
	if err != nil {
		t.Fatal(err)
	}
	w, h := 2560, 1600
	if v := os.Getenv("PORTAL_VT_LATENCY_SIZE"); v != "" {
		_, _ = fmt.Sscanf(v, "%dx%d", &w, &h)
	}
	const nImg = 8
	// 采集给的是 IOSurface 支持的缓冲：PORTAL_VT_LATENCY_IOSURFACE=1 时照样建。
	var attrs uintptr
	if os.Getenv("PORTAL_VT_LATENCY_IOSURFACE") != "" {
		key, err := symbolValue(cv, "kCVPixelBufferIOSurfacePropertiesKey")
		if err != nil {
			t.Fatal(err)
		}
		withPool(func() {
			attrs = uintptr(class("NSDictionary").Send(sel("dictionaryWithObject:forKey:"), class("NSDictionary").Send(sel("dictionary")), objc.ID(key)))
			objc.ID(attrs).Send(sel("retain"))
		})
	}
	pbs := make([]uintptr, nImg)
	for i := range pbs {
		if st := cvPixelBufferCreate(0, uintptr(w), uintptr(h), pixelFormat420v, attrs, &pbs[i]); st != 0 {
			t.Fatalf("CVPixelBufferCreate %d", st)
		}
		cvPixelBufferLockBaseAddress(pbs[i], 0)
		for plane, ph := range []int{h, h / 2} {
			p, s := cvPixelBufferGetBaseAddressOfPlane(pbs[i], uintptr(plane)), int(cvPixelBufferGetBytesPerRowOfPlane(pbs[i], uintptr(plane)))
			b := unsafe.Slice((*byte)(cPtr(p)), s*ph)
			// 类似桌面：大片纯色加文字状的细条纹，一块随 i 移动的窗口。
			for j := range b {
				x, y := j%s, j/s
				v := byte(128)
				if plane == 0 {
					v = 235
					if y%16 < 10 && (x/6+y/16)%5 == 0 {
						v = 30
					}
					if wx := x - i*60; wx >= 300 && wx < 1100 && y >= 300 && y < 900 {
						v = byte(60 + (wx+y)%120)
					}
				}
				b[j] = v
			}
		}
		cvPixelBufferUnlockBaseAddress(pbs[i], 0)
	}
	type scenario struct {
		name     string
		gap      time.Duration
		lowDelay bool
		maxDelay bool     // MaxFrameDelayCount = 0
		complete bool     // 每帧后 CompleteFrames
		props    []string // 设为 true 的属性（kCFBooleanFalse 用前缀 "!"）
	}
	var cases []scenario
	if os.Getenv("PORTAL_VT_LATENCY_PROPS") != "" {
		for _, p := range [][]string{nil, {"kVTCompressionPropertyKey_PrioritizeEncodingSpeedOverQuality"}, {"!kVTCompressionPropertyKey_MaximizePowerEfficiency"}, {"kVTCompressionPropertyKey_PrioritizeEncodingSpeedOverQuality", "!kVTCompressionPropertyKey_MaximizePowerEfficiency"}} {
			for _, gap := range []time.Duration{time.Second / 60, 100 * time.Millisecond} {
				cases = append(cases, scenario{name: fmt.Sprint(p), gap: gap, props: p})
			}
		}
	}
	for _, gap := range []time.Duration{time.Second / 60, 100 * time.Millisecond} {
		if len(cases) > 0 {
			break
		}
		for _, ld := range []bool{false, true} {
			cases = append(cases,
				scenario{name: "默认", gap: gap, lowDelay: ld},
				scenario{name: "MaxFrameDelayCount=0", gap: gap, lowDelay: ld, maxDelay: true},
				scenario{name: "CompleteFrames", gap: gap, lowDelay: ld, complete: true})
		}
	}
	for _, sc := range cases {
		t.Run(fmt.Sprintf("%s gap=%v lowDelay=%v", sc.name, sc.gap, sc.lowDelay), func(t *testing.T) {
			var mu sync.Mutex
			var lat []time.Duration
			var callIn []time.Duration // EncodeFrame（及 CompleteFrames）调用本身的耗时
			start := time.Now()
			s := &macStream{start: start, fpsCap: 60, lowDelay: sc.lowDelay, out: func(smp Sample) {
				if smp.Submitted.IsZero() {
					return
				}
				mu.Lock()
				lat = append(lat, smp.Encoded.Sub(smp.Submitted))
				mu.Unlock()
			}}
			s.wantFPS.Store(60)
			s.refine = newRefiner("probe", 8_000_000, 60, false, nil)
			defer s.refine.close()
			streamsMu.Lock()
			refconSeq++
			s.refcon = refconSeq
			byRefcon[s.refcon] = s
			streamsMu.Unlock()
			defer s.unregister()
			if err := s.createEncoder(w, h, 8_000_000); err != nil {
				t.Fatal(err)
			}
			defer func() {
				vtCompressionSessionInvalidate(s.session)
				cfRelease(s.session)
			}()
			for _, p := range sc.props {
				v := kCFBooleanTrue
				if p[0] == '!' {
					p, v = p[1:], kCFBooleanFalse
				}
				key, err := symbolValue(vt, p)
				if err != nil {
					t.Fatal(err)
				}
				var st int32
				withPool(func() { st = vtSessionSetProperty(s.session, key, v) })
				t.Logf("%s 返回 %d", p, st)
			}
			if sc.maxDelay {
				var st int32
				withPool(func() { st = vtSessionSetProperty(s.session, maxDelayKey, uintptr(nsNumberInt(0))) })
				t.Logf("MaxFrameDelayCount=0 返回 %d", st)
			}
			for i := range 60 {
				withPool(func() {
					s.mu.Lock()
					t0 := time.Now()
					s.encodeLocked(pbs[i%nImg], t0, false)
					if sc.complete {
						complete(s.session, cmTime{})
					}
					callIn = append(callIn, time.Since(t0))
					s.mu.Unlock()
				})
				time.Sleep(sc.gap)
			}
			time.Sleep(300 * time.Millisecond)
			mu.Lock()
			defer mu.Unlock()
			pct := func(d []time.Duration) string {
				if len(d) == 0 {
					return "无"
				}
				d = slices.Clone(d[min(5, len(d)-1):]) // 跳过开头几帧
				slices.Sort(d)
				at := func(q float64) time.Duration { return d[min(int(q*float64(len(d))), len(d)-1)] }
				return fmt.Sprintf("p50 %v p95 %v max %v", at(0.5).Round(100*time.Microsecond), at(0.95).Round(100*time.Microsecond), d[len(d)-1].Round(100*time.Microsecond))
			}
			t.Logf("输出 %d/60 帧；提交→回调 %s；调用本身 %s", len(lat), pct(lat), pct(callIn))
		})
	}
}
