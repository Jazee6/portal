//go:build darwin

package desktop

import (
	"os"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

// SDR 的 HEVC Main：硬件编码会话能建出来时，合成的 420v 画面编出以 VPS / SPS / PPS 开头的 IRAP 关键帧，之后是非关键帧。
// 没有硬件 HEVC 编码器（如虚拟机）时跳过。PORTAL_HEVC_OUT=<文件> 时把码流写出，可以用 ffprobe 确认是 Main profile。
func TestHEVCDarwin(t *testing.T) {
	if !(macSource{}).HEVC() {
		t.Skip("没有硬件 HEVC 编码器")
	}
	cv, err := framework("CoreVideo")
	if err != nil {
		t.Fatal(err)
	}
	var cvPixelBufferCreate func(alloc uintptr, w, h uintptr, format uint32, attrs uintptr, out *uintptr) int32
	purego.RegisterLibFunc(&cvPixelBufferCreate, cv, "CVPixelBufferCreate")
	const w, h, n = 640, 360, 20
	var pb uintptr
	if st := cvPixelBufferCreate(0, w, h, pixelFormat420v, 0, &pb); st != 0 {
		t.Fatalf("CVPixelBufferCreate %d", st)
	}
	defer cfRelease(pb)
	var mu sync.Mutex
	var got []Sample
	s := &macStream{start: time.Now(), fpsCap: 60, hevc: true, out: func(smp Sample) {
		mu.Lock()
		got = append(got, smp)
		mu.Unlock()
	}}
	s.wantFPS.Store(60)
	s.refine = newRefiner("hevc", 2_000_000, 60, false, nil)
	defer s.refine.close()
	streamsMu.Lock()
	refconSeq++
	s.refcon = refconSeq
	byRefcon[s.refcon] = s
	streamsMu.Unlock()
	defer s.unregister()
	if err := s.createEncoder(w, h, 2_000_000); err != nil {
		t.Fatal(err)
	}
	defer func() {
		vtCompressionSessionInvalidate(s.session)
		cfRelease(s.session)
	}()
	for i := range n {
		cvPixelBufferLockBaseAddress(pb, 0)
		for plane, ph := range []int{h, h / 2} {
			p, stride := cvPixelBufferGetBaseAddressOfPlane(pb, uintptr(plane)), int(cvPixelBufferGetBytesPerRowOfPlane(pb, uintptr(plane)))
			b := unsafe.Slice((*byte)(cPtr(p)), stride*ph)
			for j := range b {
				x, y := j%stride, j/stride
				b[j] = 128
				if plane == 0 {
					b[j] = byte(16 + (x+y+i*8)%200)
				}
			}
		}
		cvPixelBufferUnlockBaseAddress(pb, 0)
		withPool(func() {
			s.mu.Lock()
			s.forceKey = i == 0
			s.encodeLocked(pb, time.Now(), false)
			s.mu.Unlock()
		})
		time.Sleep(time.Second / 60)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		k := len(got)
		mu.Unlock()
		if k >= n-2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) < n/2 {
		t.Fatalf("只输出了 %d 帧", len(got))
	}
	first := got[0]
	if !first.Keyframe || !hevcKeyframe(first.Data) || !hevcHasVPS(first.Data) {
		t.Fatalf("第一帧应是带 VPS 的 IRAP 关键帧（Keyframe %v，IRAP %v，VPS %v）", first.Keyframe, hevcKeyframe(first.Data), hevcHasVPS(first.Data))
	}
	var deltas int
	var all []byte
	for _, smp := range got {
		all = append(all, smp.Data...)
		if !smp.Keyframe {
			deltas++
		}
	}
	if deltas == 0 {
		t.Error("没有非关键帧")
	}
	if f := os.Getenv("PORTAL_HEVC_OUT"); f != "" {
		if err := os.WriteFile(f, all, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%d 帧，关键帧 %d 字节，共 %d 字节", len(got), len(first.Data), len(all))
}
