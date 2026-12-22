//go:build darwin || windows

package audio

import (
	"encoding/binary"
	"math"
	"os"
	"sync"
	"testing"
	"time"
)

// 真实采集：PORTAL_AUDIO_TEST=<wav 文件> 时采集 5 秒系统混音（期间播放一段音乐），写成 48 kHz 立体声 float32 的 wav，
// 并报告每次回调的样本数、间隔与峰值。macOS 需要终端有屏幕录制权限。
func TestCaptureReal(t *testing.T) {
	path := os.Getenv("PORTAL_AUDIO_TEST")
	if path == "" {
		t.Skip("设置 PORTAL_AUDIO_TEST=<wav 文件> 后运行")
	}
	src, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var all []float32
	var calls int
	var first, last time.Time
	c, err := src.Open(func(pcm []float32, at time.Time) {
		mu.Lock()
		defer mu.Unlock()
		if calls == 0 {
			first = at
		}
		calls++
		last = at
		all = append(all, pcm...)
	}, func(err error) { t.Errorf("采集中断：%v", err) })
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Second)
	c.Close()
	mu.Lock()
	defer mu.Unlock()
	var peak float64
	for _, v := range all {
		peak = max(peak, math.Abs(float64(v)))
	}
	t.Logf("%d 次回调，%d 个样本（%.2f 秒），时间跨度 %v，峰值 %.3f", calls, len(all)/Channels,
		float64(len(all)/Channels)/SampleRate, last.Sub(first), peak)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	data := len(all) * 4
	hdr := []any{[4]byte{'R', 'I', 'F', 'F'}, uint32(36 + data), [4]byte{'W', 'A', 'V', 'E'}, [4]byte{'f', 'm', 't', ' '},
		uint32(16), uint16(3), uint16(Channels), uint32(SampleRate), uint32(SampleRate * Channels * 4), uint16(Channels * 4), uint16(32),
		[4]byte{'d', 'a', 't', 'a'}, uint32(data), all}
	for _, v := range hdr {
		if err := binary.Write(f, binary.LittleEndian, v); err != nil {
			t.Fatal(err)
		}
	}
}
