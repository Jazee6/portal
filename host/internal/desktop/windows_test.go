//go:build windows

package desktop

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows 真机诊断。在本机控制台的交互桌面上运行（不要经 SSH / 远程桌面）：
//
//	desktop.test.exe -test.v -test.run Win
//
// 输出写到当前目录下的 portal-diag。PORTAL_DIAG_INPUT=1 时测试会移动鼠标、按 Shift；PORTAL_DIAG_CLIPBOARD=1 时会临时改写剪贴板（结束后恢复文本和图片）。

func diagDir(t *testing.T) string {
	dir, _ := filepath.Abs("portal-diag")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func pct(d durations, p float64) time.Duration {
	if len(d) == 0 {
		return 0
	}
	s := slices.Clone(d)
	slices.Sort(s)
	return s[min(int(float64(len(s))*p), len(s)-1)]
}

func TestWinDisplays(t *testing.T) {
	v := windows.RtlGetVersion()
	t.Logf("Windows %d.%d build %d", v.MajorVersion, v.MinorVersion, v.BuildNumber)
	t.Logf("loadD3D: %v; loadMF: %v", loadD3D(), loadMF())
	_ = eachOutput(func(adapter, _ com, d *dxgiOutputDesc) bool {
		var desc [512]byte // DXGI_ADAPTER_DESC1，开头是 Description[128]
		vcall(adapter, 10, uintptr(unsafe.Pointer(&desc[0])))
		name := windows.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(&desc[0])), 128))
		t.Logf("输出 %q 属于显卡 %q，桌面坐标 %+v，旋转 %d", windows.UTF16ToString(d.DeviceName[:]), name, d.Desktop, d.Rotation)
		return false
	})
	if _, err := NewSource(); err != nil {
		t.Fatalf("NewSource: %v", err)
	}
	ds, err := (winSource{}).Displays()
	if err != nil || len(ds) == 0 {
		t.Fatalf("Displays: %v, %v", ds, err)
	}
	rects := monitorRects()
	for _, d := range ds {
		r, ok := rects[d.ID]
		t.Logf("%s %q %dx%d primary=%v monitorRect=%+v found=%v", d.Name, d.ID, d.Width, d.Height, d.Primary, r, ok)
		if !ok {
			t.Errorf("显示器 %q 不在 EnumDisplayMonitors 的结果里", d.ID)
		}
	}
	t.Logf("虚拟桌面 %d,%d %dx%d", systemMetric(smXVirtualScreen), systemMetric(smYVirtualScreen), systemMetric(smCXVirtualScreen), systemMetric(smCYVirtualScreen))
}

// syntheticFrame 生成一帧随 i 移动的渐变。
func syntheticFrame(w, h, i int) []byte {
	f := make([]byte, w*h*3/2)
	for y := range h {
		for x := range w {
			f[y*w+x] = byte(16 + (x+y+i*8)%220)
		}
	}
	for j := w * h; j < len(f); j++ {
		f[j] = 128
	}
	return f
}

func TestWinEncoders(t *testing.T) {
	defer comThread()()
	if err := loadMF(); err != nil {
		t.Fatalf("Media Foundation: %v", err)
	}
	list := enumEncoders(CodecH264)
	if len(list) == 0 {
		t.Fatal("没有找到 H.264 编码器")
	}
	working := 0
	for _, info := range list {
		const w, h = 1920, 1080
		var mu sync.Mutex
		var samples []Sample
		var outAt []time.Time
		e, err := openEncoder(info, CodecH264, w, h, rateConfig{bitRate: clearBitRate}, func(s Sample) {
			mu.Lock()
			samples = append(samples, s)
			outAt = append(outAt, time.Now())
			mu.Unlock()
		}, nil, 0)
		if err != nil {
			t.Logf("✗ %s hardware=%v: 打开失败: %v", info.Name, info.Hardware, err)
			continue
		}
		var inAt []time.Time
		for i := range 60 {
			f := syntheticFrame(w, h, i)
			inAt = append(inAt, time.Now())
			e.Encode(f, i == 0 || i == 30)
			time.Sleep(time.Second / 60)
		}
		time.Sleep(500 * time.Millisecond)
		stats := e.stats()
		e.Close()
		mu.Lock()
		keys, size := 0, 0
		var lat durations
		for i, s := range samples {
			if s.Keyframe {
				keys++
			}
			size += len(s.Data)
			if i < len(inAt) {
				lat.add(outAt[i].Sub(inAt[i]))
			}
		}
		var sps string
		if len(samples) > 0 {
			for _, n := range nalUnits(samples[0].Data) {
				if len(n) > 0 && n[0]&0x1f == nalSPS {
					info, err := parseSPS(n)
					sps = fmt.Sprintf("%+v %v", info, err)
				}
			}
		}
		first := "none"
		if len(samples) > 0 {
			first = fmt.Sprintf("key=%v nal=%v", samples[0].Keyframe, nalTypes(samples[0].Data))
		}
		mu.Unlock()
		ok := len(samples) > 0 && samples[0].Keyframe && sps != ""
		mark := "✗"
		if ok {
			mark = "✓"
			working++
		}
		t.Logf("%s %s\n    samples=%d keyframes=%d bytes=%d first=%s\n    sps=%s\n    latency p50=%v p95=%v", mark, stats, len(samples), keys, size, first, sps, pct(lat, 0.5), pct(lat, 0.95))
	}
	if working == 0 {
		t.Error("没有可用的编码器")
	}
}

// 硬件 AV1 编码器：第一帧与强制的关键帧都是关键帧，且带 sequence header。没有 AV1 编码器的机器跳过。
func TestWinAV1Encoder(t *testing.T) {
	defer comThread()()
	if err := loadMF(); err != nil {
		t.Fatalf("Media Foundation: %v", err)
	}
	list := enumEncoders(CodecAV1)
	if len(list) == 0 {
		t.Skip("没有硬件 AV1 编码器")
	}
	for _, info := range list {
		const w, h = 1920, 1080
		var mu sync.Mutex
		var samples []Sample
		var failed error
		e, err := openEncoder(info, CodecAV1, w, h, rateConfig{bitRate: clearBitRate}, func(s Sample) {
			mu.Lock()
			samples = append(samples, s)
			mu.Unlock()
		}, func(err error) {
			mu.Lock()
			failed = err
			mu.Unlock()
		}, 0)
		if err != nil {
			t.Errorf("%s：打开失败：%v", info.Name, err)
			continue
		}
		for i := range 60 {
			e.Encode(syntheticFrame(w, h, i), i == 0 || i == 30)
			time.Sleep(time.Second / 60)
		}
		time.Sleep(500 * time.Millisecond)
		stats := e.stats()
		e.Close()
		mu.Lock()
		keys, withSeq, size := 0, 0, 0
		for _, s := range samples {
			size += len(s.Data)
			if s.Keyframe {
				keys++
				if av1HasOBU(s.Data, obuSequenceHeader) {
					withSeq++
				}
			}
		}
		t.Logf("%s\n    samples=%d keyframes=%d (带 sequence header %d) bytes=%d fail=%v", stats, len(samples), keys, withSeq, size, failed)
		switch {
		case len(samples) == 0 || !samples[0].Keyframe:
			t.Errorf("%s：第一帧应为关键帧", info.Name)
		case keys < 2:
			t.Errorf("%s：强制关键帧没有生效（%d 个关键帧）", info.Name, keys)
		case withSeq != keys:
			t.Errorf("%s：有关键帧没带 sequence header", info.Name)
		case failed != nil:
			t.Errorf("%s：编码出错：%v", info.Name, failed)
		}
		mu.Unlock()
	}
}

func TestWinCapture(t *testing.T) {
	src, err := NewSource()
	if err != nil {
		t.Fatalf("NewSource: %v", err)
	}
	ds, _ := src.Displays()
	dir := diagDir(t)
	hdr := map[int]bool{}
	// zerocopy：纹理直接送编码器；gpu：视频处理器转换后回读系统内存；cpu：CPU 转换。
	for _, mode := range []string{"zerocopy", "gpu", "cpu"} {
		for i, d := range ds {
			name := fmt.Sprintf("display%d-%s", i+1, mode)
			t.Run(name, func(t *testing.T) {
				if captureOne(t, src, d, mode, filepath.Join(dir, name)).Format == dxgiFormatRGBA16F {
					hdr[i] = true
				}
			})
		}
	}
	// HDR 显示器再用旧接口采一次，对比色调映射前后的 PNG。
	for i, d := range ds {
		if !hdr[i] {
			continue
		}
		name := fmt.Sprintf("display%d-legacy", i+1)
		t.Run(name, func(t *testing.T) {
			forceLegacyDuplication = true
			defer func() { forceLegacyDuplication = false }()
			captureOne(t, src, d, "gpu", filepath.Join(dir, name))
		})
	}
}

func captureOne(t *testing.T, src Source, d Display, mode string, base string) captureDiag {
	cpu := mode == "cpu"
	forceCPUConvert = cpu
	zeroCopyOff = mode != "zerocopy"
	defer func() { forceCPUConvert, zeroCopyOff = false, false }()
	var mu sync.Mutex
	var samples []Sample
	var times []time.Time
	var snap []byte
	var sw, sh int
	snapshotHook = func(f []byte, w, h int) {
		mu.Lock()
		defer mu.Unlock()
		if snap == nil {
			snap, sw, sh = slices.Clone(f), w, h
			// 只取第一帧：零拷贝路径上有钩子就要回读，后面的帧不再回读，计时才准。
			snapshotHook = nil
		}
	}
	defer func() { snapshotHook = nil }()
	t0 := time.Now()
	st, err := src.Open(d.ID, StreamConfig{Quality: QualityClear, Codec: CodecH264}, func(s Sample) {
		mu.Lock()
		samples = append(samples, s)
		times = append(times, time.Now())
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("Open(%q): %v", d.ID, err)
		return captureDiag{}
	}
	openTime := time.Since(t0)
	t.Logf("请在这 4 秒内移动鼠标、拖动窗口，制造画面变化")
	time.Sleep(2 * time.Second)
	// 画面静止时也要能按需出关键帧。
	mu.Lock()
	before := len(samples)
	mu.Unlock()
	askAt := time.Now()
	st.Keyframe()
	time.Sleep(2 * time.Second)
	ws := st.(*winStream)
	ws.mu.Lock()
	diag := ws.diag
	ws.mu.Unlock()
	st.Close()

	mu.Lock()
	defer mu.Unlock()
	var h264 bytes.Buffer
	keys := 0
	keyAfterAsk := time.Duration(-1)
	for i, s := range samples {
		h264.Write(s.Data)
		if s.Keyframe {
			keys++
			if i >= before && keyAfterAsk < 0 {
				keyAfterAsk = times[i].Sub(askAt)
			}
		}
	}
	_ = os.WriteFile(base+".h264", h264.Bytes(), 0o644)
	var sps string
	if len(samples) > 0 {
		for _, n := range nalUnits(samples[0].Data) {
			if len(n) > 0 && n[0]&0x1f == nalSPS {
				info, err := parseSPS(n)
				sps = fmt.Sprintf("%+v %v", info, err)
			}
		}
	}
	snapInfo := "none"
	if snap != nil {
		img := &image.RGBA{Pix: nv12ToRGBA(snap, sw, sh), Stride: sw * 4, Rect: image.Rect(0, 0, sw, sh)}
		var y uint64
		var y2 uint64
		for _, v := range snap[:sw*sh] {
			y += uint64(v)
			y2 += uint64(v) * uint64(v)
		}
		n := uint64(sw * sh)
		mean := float64(y) / float64(n)
		variance := float64(y2)/float64(n) - mean*mean
		snapInfo = fmt.Sprintf("%dx%d lumaMean=%.1f lumaVar=%.1f", sw, sh, mean, variance)
		if f, err := os.Create(base + ".png"); err == nil {
			_ = png.Encode(f, img)
			_ = f.Close()
		}
		if variance < 1 {
			t.Errorf("画面是纯色（可能是黑屏）：%s", snapInfo)
		}
	}
	t.Logf("open=%v size=%s output=%s gpu=%v encoder=%s rebuilds=%d lastErr=%q",
		openTime, diag.Size, diag.Output, diag.GPU, diag.Encoder, diag.Rebuilds, diag.LastErr)
	t.Logf("zeroCopy=%v note=%q slotsBusy=%d", diag.ZeroCopy, diag.ZeroCopyNote, diag.SlotsBusy)
	if mode == "zerocopy" && !diag.ZeroCopy {
		t.Logf("注意：没有用上零拷贝（%s），走的是系统内存路径", diag.ZeroCopyNote)
	}
	if mode != "zerocopy" && diag.ZeroCopy {
		t.Error("关掉零拷贝后仍然是零拷贝")
	}
	t.Logf("format=%d hdr=%v sdrWhite=%.2f（%.0f 尼特） hdrNote=%q", diag.Format, diag.HDR, diag.White, diag.White*80, diag.HDRNote)
	t.Logf("acquired=%d emitted=%d samples=%d keyframes=%d bytes=%d keyframeAfterAsk=%v",
		diag.Acquired, diag.Emitted, len(samples), keys, h264.Len(), keyAfterAsk)
	t.Logf("convert p50=%v p95=%v; emit p50=%v p95=%v", pct(diag.Convert, 0.5), pct(diag.Convert, 0.95), pct(diag.Total, 0.5), pct(diag.Total, 0.95))
	t.Logf("sps=%s snapshot=%s files=%s.{h264,png}", sps, snapInfo, base)
	if len(samples) == 0 || !samples[0].Keyframe {
		t.Error("没有输出，或第一帧不是关键帧")
	}
	if keyAfterAsk < 0 {
		t.Error("请求关键帧后没有收到关键帧")
	}
	if diag.GPU == cpu {
		t.Logf("注意：期望 gpu=%v，实际 %v（视频处理器不可用时会回落到 CPU）", !cpu, diag.GPU)
	}
	return diag
}

func TestWinInput(t *testing.T) {
	if os.Getenv("PORTAL_DIAG_INPUT") != "1" {
		t.Skip("设置 PORTAL_DIAG_INPUT=1 后运行（会移动鼠标、按 Shift）")
	}
	in, err := NewInput()
	if err != nil {
		t.Fatal(err)
	}
	getCursorPos := modUser32.NewProc("GetCursorPos")
	getAsyncKeyState := modUser32.NewProc("GetAsyncKeyState")
	ds, _ := (winSource{}).Displays()
	for _, d := range ds {
		r := monitorRects()[d.ID]
		for _, p := range [][2]float64{{0.5, 0.5}, {0.1, 0.9}, {1, 1}} {
			in.Move(d.ID, p[0], p[1])
			time.Sleep(50 * time.Millisecond)
			var pt struct{ X, Y int32 }
			_, _, _ = getCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
			wx := float64(r.Left) + min(p[0]*float64(r.Right-r.Left), float64(r.Right-r.Left-1))
			wy := float64(r.Top) + min(p[1]*float64(r.Bottom-r.Top), float64(r.Bottom-r.Top-1))
			dx, dy := float64(pt.X)-wx, float64(pt.Y)-wy
			mark := "✓"
			if dx*dx+dy*dy > 4 {
				mark = "✗"
				t.Errorf("%s (%.1f,%.1f) → 光标 (%d,%d)，期望 (%.0f,%.0f)", d.ID, p[0], p[1], pt.X, pt.Y, wx, wy)
			}
			t.Logf("%s %s (%.1f,%.1f) → (%d,%d) 期望 (%.0f,%.0f)", mark, d.ID, p[0], p[1], pt.X, pt.Y, wx, wy)
		}
	}
	const vkLShift = 0xA0
	in.Key("ShiftLeft", true, false)
	time.Sleep(50 * time.Millisecond)
	down, _, _ := getAsyncKeyState.Call(vkLShift)
	in.Key("ShiftLeft", false, false)
	time.Sleep(50 * time.Millisecond)
	up, _, _ := getAsyncKeyState.Call(vkLShift)
	if down&0x8000 == 0 || up&0x8000 != 0 {
		t.Errorf("ShiftLeft 扫描码注入：按下 0x%x 松开 0x%x", down, up)
	} else {
		t.Log("✓ ShiftLeft 扫描码按下 / 松开")
	}
	in.ReleaseAll()
}

// TestWinCursor 移动鼠标，核对采集推送的光标：热点位置（DXGI 给的是图像左上角，要加上热点）、形状与是否可见；
// 再关掉采集重新打开（鼠标不动），看新的采集会不会推送形状（重建采集之后观看者要能看到光标）。
func TestWinCursor(t *testing.T) {
	if os.Getenv("PORTAL_DIAG_INPUT") != "1" {
		t.Skip("设置 PORTAL_DIAG_INPUT=1 后运行（会移动鼠标）")
	}
	src, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	in, err := NewInput()
	if err != nil {
		t.Fatal(err)
	}
	getCursorPos := modUser32.NewProc("GetCursorPos")
	ds, _ := src.Displays()
	for _, d := range ds {
		var mu sync.Mutex
		var got []Cursor
		cfg := StreamConfig{Quality: QualityClear, Cursor: func(c Cursor) {
			mu.Lock()
			got = append(got, c)
			mu.Unlock()
		}}
		// wait 等到有满足 ok 的推送，返回它（超时返回 nil）；since 之前的推送不算。
		wait := func(since int, ok func(Cursor) bool) *Cursor {
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				mu.Lock()
				for i := since; i < len(got); i++ {
					if ok(got[i]) {
						c := got[i]
						mu.Unlock()
						return &c
					}
				}
				mu.Unlock()
				time.Sleep(20 * time.Millisecond)
			}
			return nil
		}
		count := func() int {
			mu.Lock()
			defer mu.Unlock()
			return len(got)
		}
		in.Move(d.ID, 0.5, 0.5)
		time.Sleep(100 * time.Millisecond)
		s, err := src.Open(d.ID, cfg, func(Sample) {})
		if err != nil {
			t.Errorf("%s: Open: %v", d.ID, err)
			continue
		}
		r := monitorRects()[d.ID]
		w, h := float64(r.Right-r.Left), float64(r.Bottom-r.Top)
		for _, p := range [][2]float64{{0.5, 0.5}, {0.2, 0.8}, {0.9, 0.1}} {
			n := count()
			in.Move(d.ID, p[0], p[1])
			var pt struct{ X, Y int32 }
			time.Sleep(50 * time.Millisecond)
			_, _, _ = getCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
			wx, wy := (float64(pt.X)-float64(r.Left))/w, (float64(pt.Y)-float64(r.Top))/h
			c := wait(n, func(c Cursor) bool {
				return c.Visible && c.Shape != nil && abs(c.X-wx)*w <= 2 && abs(c.Y-wy)*h <= 2
			})
			if c == nil {
				mu.Lock()
				last := Cursor{}
				if len(got) > 0 {
					last = got[len(got)-1]
				}
				mu.Unlock()
				t.Errorf("✗ %s (%.1f,%.1f)：光标在 (%d,%d)，期望推送 (%.4f,%.4f)，最后一次推送 %+v", d.ID, p[0], p[1], pt.X, pt.Y, wx, wy, cursorLine(last))
				continue
			}
			t.Logf("✓ %s (%.1f,%.1f)：推送 %s", d.ID, p[0], p[1], cursorLine(*c))
		}
		s.Close()

		// 鼠标不动，重新打开采集。
		mu.Lock()
		got = nil
		mu.Unlock()
		s, err = src.Open(d.ID, cfg, func(Sample) {})
		if err != nil {
			t.Errorf("%s: 重新 Open: %v", d.ID, err)
			continue
		}
		if c := wait(0, func(c Cursor) bool { return c.Shape != nil }); c == nil {
			t.Errorf("✗ %s：重新打开采集后 1 秒内没有推送形状（鼠标不动时观看者会看不到光标）", d.ID)
		} else {
			t.Logf("✓ %s：重新打开后推送 %s", d.ID, cursorLine(*c))
		}
		s.Close()
	}
}

func abs(v float64) float64 { return max(v, -v) }

func cursorLine(c Cursor) string {
	shape := "无形状"
	if s := c.Shape; s != nil {
		shape = fmt.Sprintf("形状 %dx%d 热点 (%d,%d)", s.W, s.H, s.HotX, s.HotY)
	}
	return fmt.Sprintf("visible=%v (%.4f,%.4f) %s", c.Visible, c.X, c.Y, shape)
}

func TestWinClipboard(t *testing.T) {
	if os.Getenv("PORTAL_DIAG_CLIPBOARD") != "1" {
		t.Skip("设置 PORTAL_DIAG_CLIPBOARD=1 后运行（会临时改写剪贴板）")
	}
	cb, err := NewClipboard()
	if err != nil {
		t.Fatal(err)
	}
	orig, _, err := cb.Read()
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	defer func() {
		if _, err := cb.Write(orig); err != nil {
			t.Errorf("恢复剪贴板: %v", err)
		}
	}()
	img := image.NewNRGBA(image.Rect(0, 0, 40, 30))
	for i := range img.Pix {
		img.Pix[i] = byte(i)
	}
	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, img)
	before := cb.ChangeCount()
	text := "portal 剪贴板测试\nsecond line"
	n, err := cb.Write(Clip{Text: text, PNG: pngBuf.Bytes()})
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if n == before {
		t.Error("写入后变更计数没有变化")
	}
	got, _, err := cb.Read()
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got.Text != text {
		t.Errorf("文本：%q", got.Text)
	}
	if dec, err := png.Decode(bytes.NewReader(got.PNG)); err != nil || dec.Bounds() != img.Bounds() {
		t.Errorf("图片：%v %v", err, len(got.PNG))
	}
	dib := available(cfDIB)
	t.Logf("变更计数 %d → %d；文本 %q；PNG %d 字节；CF_DIB 可用=%v", before, n, strings.ReplaceAll(got.Text, "\n", "⏎"), len(got.PNG), dib)
	if !dib {
		t.Error("CF_DIB 不可用：画图、Office 粘贴不了图片")
	}
	t.Log("请在 10 秒内打开记事本按 Ctrl+V，确认能粘贴出两行文字（可选）")
	time.Sleep(10 * time.Second)
}
