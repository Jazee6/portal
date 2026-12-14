package openh264

import (
	"bytes"
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// 真实下载并加载 Cisco 的二进制：PORTAL_OPENH264=1 go test -run Encoder -v ./internal/openh264
// 缓存在临时目录（XDG_CACHE_HOME / LOCALAPPDATA），不碰用户的缓存。有 ffprobe / ffmpeg 时核对码流与画面。
func loadForTest(t *testing.T) *Lib {
	t.Helper()
	if os.Getenv("PORTAL_OPENH264") != "1" {
		t.Skip("set PORTAL_OPENH264=1 to download and run the Cisco binary")
	}
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("LOCALAPPDATA", dir)
	loadMu.Lock()
	loaded = nil
	loadMu.Unlock()
	l, err := Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// frame 生成一帧类似桌面的 I420：浅色背景、几行“文字”（高对比的细节），以及一个随 i 移动的窗口。
func frame(w, h, i int) (y, u, v []byte) {
	y, u, v = make([]byte, w*h), make([]byte, w*h/4), make([]byte, w*h/4)
	for r := range h {
		for c := range w {
			val := byte(200 + (c+r)%16)
			if (r/12)%3 == 0 && (c/6)%2 == 0 && (r%12) < 9 && ((c*7+r*3)%5) < 3 {
				val = 30
			}
			bx, by := (i*8)%(w/2), h/4
			if c >= bx && c < bx+w/3 && r >= by && r < by+h/3 {
				val = byte(90 + (c-bx)%64)
			}
			y[r*w+c] = val
		}
	}
	for r := range h / 2 {
		for c := range w / 2 {
			// U、V 取明显不同的值，拆反了就看得出来。
			u[r*w/2+c] = byte(60 + c%8)
			v[r*w/2+c] = byte(190 - r%8)
		}
	}
	return
}

func nalTypes(b []byte) []byte {
	var out []byte
	for i := 0; i+3 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			out = append(out, b[i+3]&0x1f)
			i += 3
		}
	}
	return out
}

func TestEncodeRejectsShortStride(t *testing.T) {
	l := loadForTest(t)
	const w, h = 64, 64
	e, err := l.NewEncoder(Config{Width: w, Height: h, BitRate: 500_000, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	y, u, v := frame(w, h, 0)
	for _, s := range [][2]int{{-w, w / 2}, {w - 2, w / 2}, {w, -w / 2}, {w, w/2 - 1}} {
		if _, err := e.Encode(y, u, v, s[0], s[1], 0); err == nil {
			t.Errorf("stride %v accepted", s)
		}
	}
	if _, err := e.Encode(y, u, v, w, w/2, 0); err != nil {
		t.Fatalf("valid stride: %v", err)
	}
}

func TestEncoder(t *testing.T) {
	l := loadForTest(t)
	const w, h, n = 1280, 720, 60
	e, err := l.NewEncoder(Config{Width: w, Height: h, BitRate: 4_000_000, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	var stream bytes.Buffer
	var frames [][3][]byte
	keys := 0
	for i := range n {
		if i == 30 {
			e.ForceKeyframe()
		}
		if i == 40 {
			if err := e.SetRate(1_000_000, 15); err != nil {
				t.Fatal(err)
			}
		}
		y, u, v := frame(w, h, i)
		f, err := e.Encode(y, u, v, w, w/2, int64(i)*33)
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if f.Skipped {
			t.Logf("frame %d skipped", i)
			continue
		}
		if testing.Verbose() && (i < 12 || f.Keyframe) {
			t.Logf("frame %d: %d bytes key=%v", i, len(f.Data), f.Keyframe)
		}
		types := nalTypes(f.Data)
		if f.Keyframe {
			keys++
			if !bytes.Contains(types, []byte{7}) || !bytes.Contains(types, []byte{8}) || !bytes.Contains(types, []byte{5}) {
				t.Errorf("frame %d: keyframe NAL types %v, want SPS, PPS and IDR", i, types)
			}
		} else if bytes.Contains(types, []byte{5}) {
			t.Errorf("frame %d: IDR slice in a non-keyframe", i)
		}
		if i == 0 && !f.Keyframe {
			t.Error("first frame is not a keyframe")
		}
		if i == 30 && !f.Keyframe {
			t.Error("ForceKeyframe did not produce a keyframe")
		}
		stream.Write(f.Data)
		frames = append(frames, [3][]byte{y, u, v})
	}
	if keys != 2 {
		t.Errorf("keyframes = %d, want 2", keys)
	}
	out := filepath.Join(t.TempDir(), "out.h264")
	if d := os.Getenv("PORTAL_OPENH264_OUT"); d != "" {
		out = filepath.Join(d, "openh264.h264")
	}
	if err := os.WriteFile(out, stream.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d frames, %d bytes -> %s", len(frames), stream.Len(), out)
	probe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Log("no ffprobe, skipping stream checks")
		return
	}
	info, err := exec.Command(probe, "-v", "error", "-show_entries", "stream=profile,width,height,pix_fmt,color_space,color_primaries,color_transfer,color_range", "-of", "default=nw=1", out).Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("ffprobe:\n%s", info)
	for _, want := range []string{"profile=Constrained Baseline", "width=1280", "height=720", "color_space=bt709", "color_range=tv"} {
		if !strings.Contains(string(info), want) {
			t.Errorf("ffprobe: missing %q", want)
		}
	}
	// 解码后与源画面比 PSNR（只看亮度）。
	raw, err := exec.Command("ffmpeg", "-v", "error", "-i", out, "-f", "rawvideo", "-pix_fmt", "yuv420p", "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	size := w * h * 3 / 2
	if len(raw) != size*len(frames) {
		t.Fatalf("decoded %d bytes, want %d frames", len(raw), len(frames))
	}
	for i := 0; i < len(frames); i += 10 {
		f := raw[i*size : (i+1)*size]
		p := psnr(frames[i][0], f[:w*h])
		mu, mv := mean(f[w*h:w*h*5/4]), mean(f[w*h*5/4:])
		t.Logf("frame %d: Y PSNR %.1f dB, U mean %.1f (src %.1f), V mean %.1f (src %.1f)", i, p, mu, mean(frames[i][1]), mv, mean(frames[i][2]))
		if p < 25 {
			t.Errorf("frame %d: Y PSNR %.1f dB, picture looks wrong", i, p)
		}
		if math.Abs(mu-mean(frames[i][1])) > 3 || math.Abs(mv-mean(frames[i][2])) > 3 {
			t.Errorf("frame %d: chroma means U %.1f V %.1f differ from the source", i, mu, mv)
		}
	}
}

func mean(b []byte) float64 {
	s := 0
	for _, v := range b {
		s += int(v)
	}
	return float64(s) / float64(len(b))
}

func psnr(a, b []byte) float64 {
	var se float64
	for i := range a {
		d := float64(a[i]) - float64(b[i])
		se += d * d
	}
	mse := se / float64(len(a))
	if mse == 0 {
		return 99
	}
	return 10 * math.Log10(255*255/mse)
}

// 软件编码每帧的耗时，用来定尺寸与帧率上限：PORTAL_OPENH264=1 go test -run Speed -v ./internal/openh264
func TestEncoderSpeed(t *testing.T) {
	l := loadForTest(t)
	for _, sz := range [][2]int{{1280, 720}, {1920, 1080}, {2560, 1440}} {
		w, h := sz[0], sz[1]
		e, err := l.NewEncoder(Config{Width: w, Height: h, BitRate: 6_000_000, FPS: 30})
		if err != nil {
			t.Fatal(err)
		}
		var ds []time.Duration
		bytes := 0
		for i := range 60 {
			y, u, v := frame(w, h, i)
			t0 := time.Now()
			f, err := e.Encode(y, u, v, w, w/2, int64(i)*33)
			ds = append(ds, time.Since(t0))
			if err != nil {
				t.Fatal(err)
			}
			bytes += len(f.Data)
		}
		e.Close()
		sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
		t.Logf("%dx%d: p50 %v p95 %v, %d KB", w, h, ds[30].Round(100*time.Microsecond), ds[57].Round(100*time.Microsecond), bytes/1024)
	}
}
