//go:build darwin

package desktop

import (
	"bytes"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

// TestSoftDarwin 把合成的 420v 像素缓冲经 macStream 的 OpenH264 路径编码（不需要屏幕录制权限），解码后与原图比较。
// 要下载 Cisco 的二进制：PORTAL_OPENH264=1 go test -run SoftDarwin -v ./internal/desktop
func TestSoftDarwin(t *testing.T) {
	if os.Getenv("PORTAL_OPENH264") != "1" {
		t.Skip("set PORTAL_OPENH264=1 to download and run the Cisco binary")
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	if err := loadMac(); err != nil {
		t.Fatal(err)
	}
	cv, _ := framework("CoreVideo")
	var cvPixelBufferCreate func(alloc uintptr, w, h uintptr, format uint32, attrs uintptr, out *uintptr) int32
	purego.RegisterLibFunc(&cvPixelBufferCreate, cv, "CVPixelBufferCreate")
	const w, h, n = 1280, 720, 20
	img := func(i int) []byte {
		f := make([]byte, w*h*3/2)
		for y := range h {
			for x := range w {
				v := 220
				if (y/10)%3 == 0 && (x*13+y*7)%5 < 2 {
					v = 40
				}
				if x >= 100+i*20 && x < 500+i*20 && y >= 200 && y < 500 {
					v = 80 + (x+y)%100
				}
				f[y*w+x] = byte(v)
			}
		}
		for j := w * h; j < len(f); j++ {
			f[j] = byte(120 + j%16)
		}
		return f
	}
	pixel := func(f []byte, pw, ph int) uintptr {
		var pb uintptr
		if st := cvPixelBufferCreate(0, uintptr(pw), uintptr(ph), pixelFormat420v, 0, &pb); st != 0 {
			t.Fatalf("CVPixelBufferCreate %d", st)
		}
		cvPixelBufferLockBaseAddress(pb, 0)
		for plane, rows := range []int{ph, ph / 2} {
			p, s := cvPixelBufferGetBaseAddressOfPlane(pb, uintptr(plane)), int(cvPixelBufferGetBytesPerRowOfPlane(pb, uintptr(plane)))
			b := unsafe.Slice((*byte)(cPtr(p)), s*rows)
			for y := range rows {
				copy(b[y*s:y*s+pw], f[(plane*ph+y)*pw:])
			}
		}
		cvPixelBufferUnlockBaseAddress(pb, 0)
		return pb
	}

	var out []Sample
	s := &macStream{start: time.Now(), fpsCap: 60, forceKey: true, out: func(smp Sample) { out = append(out, smp) }}
	s.refine = newRefiner("test", 4_000_000, 30, false, nil)
	s.wantFPS.Store(60)
	ew, eh, err := s.createSoft(w, h, 4_000_000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.soft.close()
	if ew != w || eh != h || s.fpsCap != softMaxFPS {
		t.Fatalf("createSoft: %dx%d fpsCap=%d", ew, eh, s.fpsCap)
	}
	srcs := make([][]byte, n)
	s.mu.Lock()
	for i := range n {
		srcs[i] = img(i)
		pb := pixel(srcs[i], w, h)
		if i == 10 {
			s.forceKey = true
		}
		s.encodeLocked(pb, time.Now(), false)
		cvPixelBufferRelease(pb)
		time.Sleep(time.Second / 30)
	}
	// 尺寸不符的缓冲跳过，不崩溃也不输出。
	before := len(out)
	small := pixel(make([]byte, 640*360*3/2), 640, 360)
	s.encodeLocked(small, time.Now(), false)
	cvPixelBufferRelease(small)
	s.mu.Unlock()
	if len(out) != before {
		t.Error("mismatched buffer produced output")
	}

	if len(out) == 0 || !out[0].Keyframe {
		t.Fatalf("outputs=%d, first must be a keyframe", len(out))
	}
	keys := 0
	var stream bytes.Buffer
	for i, smp := range out {
		if smp.Keyframe {
			keys++
		}
		if smp.Captured.IsZero() || smp.Submitted.IsZero() || smp.Encoded.IsZero() {
			t.Errorf("sample %d: missing timing %+v", i, smp)
		}
		stream.Write(smp.Data)
	}
	if keys != 2 {
		t.Errorf("keyframes=%d, want 2", keys)
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg")
	}
	path := filepath.Join(t.TempDir(), "soft.h264")
	if err := os.WriteFile(path, stream.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	raw, err := exec.Command("ffmpeg", "-v", "error", "-i", path, "-f", "rawvideo", "-pix_fmt", "nv12", "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	size := w * h * 3 / 2
	if len(raw) != size*len(out) {
		t.Fatalf("decoded %d frames, encoded %d", len(raw)/size, len(out))
	}
	if len(out) != n {
		t.Logf("encoder skipped %d frames", n-len(out))
		return // 跳过的帧使画面与源图错开，只比较全部输出时的画面
	}
	for i := 0; i < n; i += 5 {
		var se float64
		for j := range w * h {
			d := float64(raw[i*size+j]) - float64(srcs[i][j])
			se += d * d
		}
		p := 10 * math.Log10(255*255/(se/float64(w*h)))
		t.Logf("frame %d: Y PSNR %.1f dB, %d bytes", i, p, len(out[i].Data))
		if p < 25 {
			t.Errorf("frame %d: Y PSNR %.1f dB", i, p)
		}
	}
}
