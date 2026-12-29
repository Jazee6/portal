//go:build windows

package desktop

import (
	"cmp"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestWinLowRate 查硬件 H.264 编码器在低码率下压不压得住：按生产配置（newEncoder、CBR）以 60 Hz 送合成画面，
// 中途用 SetRate 逐级降码率，再分别直接以低码率打开，统计每段去掉填充数据后的输出码率。只记录，不判失败：
//
//	set PORTAL_DIAG_LOWRATE=1 && desktop.test.exe -test.v -test.run TestWinLowRate
func TestWinLowRate(t *testing.T) {
	skipLowRate(t)
	defer comThread()()
	if err := loadMF(); err != nil {
		t.Fatalf("Media Foundation: %v", err)
	}
	const w, h = 2560, 1440
	soft := softFrames(w, h, 12)
	contents := []struct {
		name   string
		frames [][]byte
	}{{"柔和画面", soft}, {"噪点", noiseFrames(w, h, 8)}, {"桌面（静止底图 + 移动的 320×240 方块）", boxFrames(soft[0], w, h, 30)}}
	steps := []int{16_000_000, 3_000_000, 1_500_000, 800_000, 300_000}
	for _, ct := range contents {
		for _, buf := range []EncodeBuffer{BufferDefault, BufferOneFrame} {
			out := &lowRateOut{}
			e, err := newEncoder(CodecH264, w, h, rateConfig{bitRate: steps[0], fps: 60, buffer: buf}, encoderPrefer, out.add, nil, 0)
			if err != nil {
				t.Fatalf("newEncoder: %v", err)
			}
			var lines []string
			for i, r := range steps {
				if i > 0 {
					e.SetRate(r, 60)
				}
				lines = append(lines, out.run(e, ct.frames, 3*time.Second, r))
			}
			e.Close()
			t.Logf("%s / buffer=%d / %s / 逐级 SetRate：\n    %s", ct.name, buf, e.info.Name, strings.Join(lines, "\n    "))
			for _, r := range steps[2:] {
				out := &lowRateOut{}
				e, err := newEncoder(CodecH264, w, h, rateConfig{bitRate: r, fps: 60, buffer: buf}, encoderPrefer, out.add, nil, 0)
				if err != nil {
					t.Fatalf("newEncoder: %v", err)
				}
				line := out.run(e, ct.frames, 3*time.Second, r)
				e.Close()
				t.Logf("%s / buffer=%d / 直接以 %.1f Mbps 打开：%s", ct.name, buf, float64(r)/1e6, line)
			}
		}
	}
}

// skipLowRate：这两个探针要跑几分钟，结果只对硬件编码器有意义，平时（包括 CI）跳过。
func skipLowRate(t *testing.T) {
	if os.Getenv("PORTAL_DIAG_LOWRATE") != "1" {
		t.Skip("设置 PORTAL_DIAG_LOWRATE=1 后运行（要几分钟）")
	}
}

// boxFrames 在静止底图上画一个逐帧右移的噪点方块，模拟桌面上的局部变化。
func boxFrames(base []byte, w, h, n int) [][]byte {
	frames := make([][]byte, n)
	x := uint32(12345)
	for i := range frames {
		f := append([]byte(nil), base...)
		bx, by := (i*40)%(w-320), h/3
		for py := by; py < by+240; py++ {
			for px := bx; px < bx+320; px++ {
				x ^= x << 13
				x ^= x >> 17
				x ^= x << 5
				f[py*w+px] = byte(x)
			}
		}
		frames[i] = f
	}
	return frames
}

// lowRateOut 记录编码输出：去掉填充数据后的字节与填充字节分开计。
type lowRateOut struct {
	codec              Codec // 去填充时按哪种码流解析；空为 H.264
	mu                 sync.Mutex
	bytes, filler, max int
	frames, keys       int
}

func (o *lowRateOut) add(s Sample) {
	d := dropFiller(cmp.Or(o.codec, CodecH264), s.Data)
	o.mu.Lock()
	o.bytes += len(d)
	o.filler += len(s.Data) - len(d)
	o.max = max(o.max, len(d))
	o.frames++
	if s.Keyframe {
		o.keys++
	}
	o.mu.Unlock()
}

// run 以 60 Hz 送 d 时长的帧，只统计后 2/3 的输出（前 1/3 留给码率控制收敛），返回一行结果。
func (o *lowRateOut) run(e *mfEncoder, frames [][]byte, d time.Duration, target int) string {
	tick := time.NewTicker(time.Second / 60)
	defer tick.Stop()
	n := int(d / (time.Second / 60))
	var b0, f0, fr0 int
	for i := range n {
		if i == n/3 {
			o.mu.Lock()
			b0, f0, fr0, o.max = o.bytes, o.filler, o.frames, 0
			o.mu.Unlock()
		}
		e.Encode(frames[i%len(frames)], false)
		<-tick.C
	}
	time.Sleep(200 * time.Millisecond)
	o.mu.Lock()
	defer o.mu.Unlock()
	sec := (d - d/3).Seconds()
	got := float64(o.bytes-b0) * 8 / sec
	return fmt.Sprintf("目标 %5.2f Mbps：实际 %5.2f Mbps（%.1f 倍），填充 %5.2f Mbps，%d 帧，最大帧 %d KB",
		float64(target)/1e6, got/1e6, got/float64(target), float64(o.filler-f0)*8/sec/1e6, o.frames-fr0, o.max/1024)
}

// TestWinRateBack 查降帧率（AMD 放大平均码率、默认缓冲时固定缓冲）之后回到 60 fps 时，实际码率是否回到刚打开时的水平。
// 2026-12-20 AMD RX 6650 XT：HEVC 刚打开（还没固定缓冲）60 fps 就超出 1.5 倍（每帧最小约 24 KB），回到 60 fps 后 1.6 倍；
// H.264 0.6 → 0.9 倍；默认缓冲读回为 0，没有可以恢复的默认值。所以回到名义帧率后不恢复缓冲。只记录，不判失败：
//
//	set PORTAL_DIAG_LOWRATE=1 && desktop.test.exe -test.v -test.run TestWinRateBack
func TestWinRateBack(t *testing.T) {
	skipLowRate(t)
	defer comThread()()
	if err := loadMF(); err != nil {
		t.Fatalf("Media Foundation: %v", err)
	}
	const w, h = 2560, 1440
	box := boxFrames(softFrames(w, h, 12)[0], w, h, 30)
	for _, codec := range []Codec{CodecHEVC, CodecH264} {
		out := &lowRateOut{codec: codec}
		e, err := newEncoder(codec, w, h, rateConfig{bitRate: 8_000_000, fps: 60, buffer: BufferDefault}, encoderPrefer, out.add, nil, 0)
		if err != nil {
			t.Fatalf("newEncoder %s: %v", codec, err)
		}
		lines := []string{"打开后 60 fps：" + out.runAt(e, box, 3*time.Second, 8_000_000, 60)}
		e.SetRate(6_000_000, 15)
		lines = append(lines, "降到 15 fps：  "+out.runAt(e, box, 3*time.Second, 6_000_000, 15))
		e.SetRate(8_000_000, 60)
		lines = append(lines, "回到 60 fps：  "+out.runAt(e, box, 3*time.Second, 8_000_000, 60))
		e.Close()
		t.Logf("%s / %s / 默认缓冲（打开时 %d）/ pinned=%v：\n    %s", codec, e.info.Name, e.defaultBuffer, e.bufferPinned, strings.Join(lines, "\n    "))
	}
}

// TestWinRateUp 查码流中途上调码率是否生效：按生产配置以清晰档上限打开（60 fps），像限速时那样降到 300 kbps、15 fps，
// 再逐级 SetRate 升回，与直接以该码率打开、按 15 fps 送帧比较。2026-12-20 限速 3 Mbps 时 AMD HEVC 码率从 0.3 升到 1.4 Mbps，
// 输出一直约 0.35 Mbps。只记录，不判失败：
//
//	set PORTAL_DIAG_LOWRATE=1 && desktop.test.exe -test.v -test.run TestWinRateUp
func TestWinRateUp(t *testing.T) {
	skipLowRate(t)
	defer comThread()()
	if err := loadMF(); err != nil {
		t.Fatalf("Media Foundation: %v", err)
	}
	const w, h, fps = 2560, 1440, 15
	soft := softFrames(w, h, 12)
	box := boxFrames(soft[0], w, h, 30)
	steps := []int{300_000, 800_000, 1_500_000, 3_000_000, 8_000_000}
	for _, codec := range []Codec{CodecHEVC, CodecH264} {
		for _, ct := range []struct {
			name   string
			frames [][]byte
		}{{"桌面", box}} {
			for _, buf := range []EncodeBuffer{BufferDefault, BufferOneFrame} {
				out := &lowRateOut{codec: codec}
				e, err := newEncoder(codec, w, h, rateConfig{bitRate: 8_000_000, fps: 60, buffer: buf}, encoderPrefer, out.add, nil, 0)
				if err != nil {
					t.Fatalf("newEncoder %s: %v", codec, err)
				}
				var lines []string
				for _, r := range steps {
					e.SetRate(r, fps)
					lines = append(lines, out.runAt(e, ct.frames, 3*time.Second, r, fps))
				}
				e.Close()
				t.Logf("%s / %s / buffer=%d / %s / 降到 0.3 Mbps 后逐级 SetRate 升回：\n    %s", codec, ct.name, buf, e.info.Name, strings.Join(lines, "\n    "))
				for _, r := range steps[1:4] {
					out := &lowRateOut{codec: codec}
					e, err := newEncoder(codec, w, h, rateConfig{bitRate: r, fps: 60, buffer: buf}, encoderPrefer, out.add, nil, 0)
					if err != nil {
						t.Fatalf("newEncoder %s: %v", codec, err)
					}
					e.SetRate(r, fps)
					line := out.runAt(e, ct.frames, 3*time.Second, r, fps)
					e.Close()
					t.Logf("%s / %s / buffer=%d / 直接以 %.1f Mbps 打开：%s", codec, ct.name, buf, float64(r)/1e6, line)
				}
			}
		}
	}
}

// TestWinLowRateQP 在低码率下比较送帧频率（Host 低码率时降到 30 / 15 fps）与 QP 上限的影响，并读回编码器默认的 QP 范围。
//
//	set PORTAL_DIAG_LOWRATE=1 && desktop.test.exe -test.v -test.run TestWinLowRateQP
func TestWinLowRateQP(t *testing.T) {
	skipLowRate(t)
	defer comThread()()
	if err := loadMF(); err != nil {
		t.Fatalf("Media Foundation: %v", err)
	}
	const w, h = 2560, 1440
	soft := softFrames(w, h, 12)
	contents := []struct {
		name   string
		frames [][]byte
	}{{"柔和画面", soft}, {"桌面", boxFrames(soft[0], w, h, 30)}}
	cases := []struct {
		rate, fps, maxQP int
	}{{1_500_000, 30, 0}, {800_000, 30, 0}, {300_000, 15, 0}, {300_000, 5, 0}}
	for _, ct := range contents {
		for _, c := range cases {
			out := &lowRateOut{}
			e, err := newEncoder(CodecH264, w, h, rateConfig{bitRate: c.rate, fps: 60}, encoderPrefer, out.add, nil, 0)
			if err != nil {
				t.Fatalf("newEncoder: %v", err)
			}
			e.mu.Lock()
			qp := fmt.Sprintf("默认 MaxQP=%s MinQP=%s", codecValue(e, &codecMaxQP), codecValue(e, &codecMinQP))
			e.mu.Unlock()
			if c.maxQP > 0 {
				qp += fmt.Sprintf("；设 MaxQP=%d %s", c.maxQP, setCodecValue(e, &codecMaxQP, uint32(c.maxQP)))
			}
			line := out.runAt(e, ct.frames, 4*time.Second, c.rate, c.fps)
			e.Close()
			t.Logf("%s / %d fps / %s：%s", ct.name, c.fps, qp, line)
		}
	}
}

// runAt 与 run 相同，但按 fps 送帧。
func (o *lowRateOut) runAt(e *mfEncoder, frames [][]byte, d time.Duration, target, fps int) string {
	tick := time.NewTicker(time.Second / time.Duration(fps))
	defer tick.Stop()
	n := int(d / (time.Second / time.Duration(fps)))
	var b0, fr0 int
	for i := range n {
		if i == n/3 {
			o.mu.Lock()
			b0, fr0, o.max = o.bytes, o.frames, 0
			o.mu.Unlock()
		}
		e.Encode(frames[i%len(frames)], false)
		<-tick.C
	}
	time.Sleep(200 * time.Millisecond)
	o.mu.Lock()
	defer o.mu.Unlock()
	sec := (d - d/3).Seconds()
	got := float64(o.bytes-b0) * 8 / sec
	nf := max(o.frames-fr0, 1)
	return fmt.Sprintf("目标 %.2f Mbps：实际 %.2f Mbps（%.1f 倍），%d 帧，平均每帧 %.1f KB，最大 %d KB",
		float64(target)/1e6, got/1e6, got/float64(target), o.frames-fr0, float64(o.bytes-b0)/float64(nf)/1024, o.max/1024)
}

// TestWinHighRate 查高画质模式（码率上限翻倍、约 0.5 秒缓冲）刚打开时超不超码率，以及打开之后再设一次缓冲、
// 再调一次码率有没有变化。2026-12-29 AMD RX 6650 XT 的 HEVC：缓冲的单位弄错时（见 setBufferBits）实际是目标的
// 1.6–3.2 倍，约一帧时 1.0 倍。只记录，不判失败：
//
//	set PORTAL_DIAG_LOWRATE=1 && desktop.test.exe -test.v -test.run TestWinHighRate
func TestWinHighRate(t *testing.T) {
	skipLowRate(t)
	defer comThread()()
	if err := loadMF(); err != nil {
		t.Fatalf("Media Foundation: %v", err)
	}
	const w, h, fps = 2560, 1440, 60
	soft := softFrames(w, h, 12)
	for _, codec := range []Codec{CodecHEVC, CodecH264} {
		for _, ct := range []struct {
			name   string
			frames [][]byte
		}{{"桌面", boxFrames(soft[0], w, h, 30)}, {"柔和画面", soft}} {
			for _, buf := range []EncodeBuffer{BufferDefault, BufferOneFrame, BufferHalfSecond} {
				for _, rate := range []int{8_000_000, 16_000_000} {
					out := &lowRateOut{codec: codec}
					e, err := newEncoder(codec, w, h, rateConfig{bitRate: rate, fps: fps, buffer: buf}, encoderPrefer, out.add, nil, 0)
					if err != nil {
						t.Fatalf("newEncoder %s: %v", codec, err)
					}
					lines := []string{"刚打开：      " + out.runAt(e, ct.frames, 6*time.Second, rate, fps)}
					e.mu.Lock()
					e.setBufferSize()
					e.mu.Unlock()
					lines = append(lines, "再设一次缓冲："+out.runAt(e, ct.frames, 6*time.Second, rate, fps))
					e.SetRate(rate*9/10, fps)
					e.SetRate(rate, fps)
					lines = append(lines, "再调一次码率："+out.runAt(e, ct.frames, 6*time.Second, rate, fps))
					e.Close()
					t.Logf("%s / %s / buffer=%d / %s：\n    %s", codec, ct.name, buf, e.info.Name, strings.Join(lines, "\n    "))
				}
			}
		}
	}
}
