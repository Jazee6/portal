package openh264

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 关键帧之后紧跟的帧常被码率控制跳过：在这样的帧上请求关键帧，看请求会不会随跳过一起丢掉。
func TestForceKeyframeOnSkippedFrame(t *testing.T) {
	l := loadForTest(t)
	const w, h = 1280, 720
	e, err := l.NewEncoder(Config{Width: w, Height: h, BitRate: 4_000_000, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	var log []string
	for i := range 8 {
		if i == 1 {
			e.ForceKeyframe()
		}
		y, u, v := frame(w, h, i)
		f, err := e.Encode(y, u, v, w, w/2, int64(i)*33)
		if err != nil {
			t.Fatal(err)
		}
		log = append(log, map[bool]string{true: "skip", false: map[bool]string{true: "IDR", false: "P"}[f.Keyframe]}[f.Skipped])
	}
	t.Logf("frames: %v", log)
	if log[1] != "IDR" {
		t.Errorf("frame 1 = %s, want IDR: a forced keyframe must not be skipped", log[1])
	}
}

// 编码尺寸不是 16 的倍数（softSize 会给出 1820×1138）时，解码出的尺寸不变。
func TestOddSize(t *testing.T) {
	l := loadForTest(t)
	const w, h = 1820, 1138
	e, err := l.NewEncoder(Config{Width: w, Height: h, BitRate: 6_000_000, FPS: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	var data []byte
	for i := range 3 {
		y, u, v := frame(w, h, i)
		f, err := e.Encode(y, u, v, w, w/2, int64(i)*33)
		if err != nil {
			t.Fatal(err)
		}
		data = append(data, f.Data...)
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("no ffprobe")
	}
	path := filepath.Join(t.TempDir(), "odd.h264")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=width,height", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != "1820,1138" {
		t.Errorf("decoded size %s, want 1820,1138", got)
	}
}
