//go:build windows

package desktop

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"testing"

	"golang.org/x/sys/windows"
)

// 第二轮探测：AV1 码率控制、编码中途改 QP、真实的 10 bit 编码、直接送 GPU 纹理编码。只记录，不判失败。

var (
	procMFCreateDXGISurfaceBuffer = modMFPlat.NewProc("MFCreateDXGISurfaceBuffer")

	codecMaxBitRate = windows.GUID{Data1: 0x9651eae4, Data2: 0x39b9, Data3: 0x4ebf, Data4: [8]byte{0x85, 0xef, 0xd7, 0xf4, 0x44, 0xec, 0x74, 0x65}}
)

const (
	rateControlPeakVBR     = 1 // eAVEncCommonRateControlMode_PeakConstrainedVBR
	rateControlLowDelayVBR = 4 // eAVEncCommonRateControlMode_LowDelayVBR
	d3d11BindShaderRes     = 0x8
	d3d11CPUAccessWrite    = 0x10000
	d3d11MapWrite          = 2
	bufSetCurrentLength    = 6 // IMFMediaBuffer::SetCurrentLength
	bufGetMaxLength        = 7
)

// probeOpts 描述 openProbe 怎样配置编码器；与 openEncoder 的区别是每一步都能换，并记下 ICodecAPI 设置的 HRESULT。
type probeOpts struct {
	codec    Codec        // 决定输出路径（AV1 / 其他按 Annex B 原样输出）
	out      windows.GUID // 输出子类型
	profile  uint32       // 非 0 时写进输出类型
	in       windows.GUID // 输入子类型
	bitRate  int
	mode     int  // RateControlMode，-1 表示不设
	scenario bool // 设 ScenarioInfo = DisplayRemoting
	bufSize  int  // 非 0 时设 AVEncCommonBufferSize（bit）
	maxRate  int  // 非 0 时设 AVEncCommonMaxBitRate
	late     bool // 码率相关属性在设好输入类型之后才设（默认在设类型之前，与 openEncoder 相同）
	mgr      com  // 非 0 时先绑定 DXGI 设备管理器
}

func mediaType(e *mfEncoder, sub *windows.GUID) (com, error) {
	t, err := newMediaType()
	if err != nil {
		return 0, err
	}
	e.commonType(t)
	_ = setGUID(t, &mfMTSubtype, sub)
	return t, nil
}

func openProbe(info encoderInfo, w, h int, o probeOpts, out func(Sample)) (e *mfEncoder, notes []string, err error) {
	e = &mfEncoder{info: info, kind: o.codec, w: w, h: h, bitRate: o.bitRate, out: out, start: time.Now(), done: make(chan struct{})}
	defer func() {
		if err != nil {
			e.release()
		}
	}()
	if err = check("ActivateObject", vcall(info.act, 33, uintptr(unsafe.Pointer(&iidIMFTransform)), uintptr(unsafe.Pointer(&e.mft)))); err != nil {
		return e, notes, err
	}
	var attrs com
	if check("GetAttributes", vcall(e.mft, mftGetAttributes, uintptr(unsafe.Pointer(&attrs)))) == nil && attrs != 0 {
		var async uint32
		if check("GetUINT32", vcall(attrs, attrGetUINT32, uintptr(unsafe.Pointer(&mfTransformAsync)), uintptr(unsafe.Pointer(&async)))) == nil && async != 0 {
			e.async = true
			_ = setUINT32(attrs, &mfTransformAsyncUnlock, 1)
		}
		_ = setUINT32(attrs, &mfLowLatency, 1)
		attrs.release()
	}
	if o.mgr != 0 {
		notes = append(notes, "SET_D3D_MANAGER="+hr(vcall(e.mft, mftProcessMessage, mftMessageSetD3DManager, uintptr(o.mgr))))
	}
	e.codec, _ = e.mft.query(&iidICodecAPI)
	set := func(name string, g *windows.GUID, vt uint16, v uint64) {
		if e.codec == 0 {
			return
		}
		val := variant{VT: vt, Val: v}
		notes = append(notes, name+"="+hr(vcall(e.codec, codecSetValue, uintptr(unsafe.Pointer(g)), uintptr(unsafe.Pointer(&val)))))
	}
	if e.codec == 0 {
		notes = append(notes, "没有 ICodecAPI")
	}
	rate := func() {
		if o.mode >= 0 {
			set("RateControlMode", &codecRateControlMode, vtUI4, uint64(o.mode))
		}
		set("MeanBitRate", &codecMeanBitRate, vtUI4, uint64(o.bitRate))
		if o.bufSize > 0 {
			set("BufferSize", &codecBufferSize, vtUI4, uint64(o.bufSize))
		}
		if o.maxRate > 0 {
			set("MaxBitRate", &codecMaxBitRate, vtUI4, uint64(o.maxRate))
		}
	}
	if !o.late {
		rate()
	}
	set("GOPSize", &codecGOPSize, vtUI4, gopFrames)
	set("BPictureCount", &codecBPictureCount, vtUI4, 0)
	set("LowLatency", &codecLowLatency, vtBool, 0xffff)
	if o.scenario {
		set("ScenarioInfo", &codecScenarioInfo, vtUI4, scenarioDisplayRemoting)
	}

	if o.out == mfVideoFormatAV1 || (o.out == mfVideoFormatH264 && o.profile == 0) {
		err = e.setOutputType()
	} else {
		var t com
		if t, err = mediaType(e, &o.out); err != nil {
			return e, notes, err
		}
		_ = setUINT32(t, &mfMTAvgBitrate, uint32(o.bitRate))
		if o.profile != 0 {
			_ = setUINT32(t, &mfMTMPEG2Profile, o.profile)
		}
		err = check("SetOutputType", vcall(e.mft, mftSetOutputType, 0, uintptr(t), 0))
		t.release()
	}
	if err != nil {
		return e, notes, err
	}
	if o.in == mfVideoFormatNV12 {
		err = e.setInputType()
	} else {
		var t com
		if t, err = mediaType(e, &o.in); err != nil {
			return e, notes, err
		}
		err = check("SetInputType", vcall(e.mft, mftSetInputType, 0, uintptr(t), 0))
		t.release()
	}
	if err != nil {
		return e, notes, err
	}
	if o.late {
		notes = append(notes, "（以下在设好类型之后）")
		rate()
	}
	var si mftOutputStreamInfo
	if err = check("GetOutputStreamInfo", vcall(e.mft, mftGetOutputStreamInfo, 0, uintptr(unsafe.Pointer(&si)))); err != nil {
		return e, notes, err
	}
	e.provides = si.Flags&(mftOutputStreamProvidesSamples|mftOutputStreamCanProvide) != 0
	e.outSize = max(si.Size, uint32(w*h*3))
	if e.async {
		if e.events, err = e.mft.query(&iidIMFMediaEventGenerator); err != nil {
			return e, notes, err
		}
	}
	_ = check("BeginStreaming", vcall(e.mft, mftProcessMessage, mftMessageNotifyBeginStreaming, 0))
	_ = check("StartOfStream", vcall(e.mft, mftProcessMessage, mftMessageNotifyStartOfStream, 0))
	if e.async {
		go e.eventLoop()
	} else {
		close(e.done)
	}
	return e, notes, nil
}

// encodeSample 与 Encode 相同，只是直接提交一个现成的 IMFSample（接管它的引用）。
func encodeSample(e *mfEncoder, s com, key bool) {
	vcall(s, 36, uintptr(time.Since(e.start)/100))
	vcall(s, 38, frameDuration100ns)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		s.release()
		return
	}
	if e.pending != 0 {
		e.pending.release()
	}
	e.pending = s
	e.pendingKey = e.pendingKey || key
	if !e.async {
		e.feedLocked()
		for e.outputLocked() {
		}
		return
	}
	if e.need > 0 {
		e.feedLocked()
	}
}

// codecValue 读一个 ICodecAPI 属性，读不到时返回 HRESULT。调用方持有 e.mu。
func codecValue(e *mfEncoder, g *windows.GUID) string {
	if e.codec == 0 {
		return "-"
	}
	var v variant
	if r := vcall(e.codec, codecGetValue, uintptr(unsafe.Pointer(g)), uintptr(unsafe.Pointer(&v))); int32(r) < 0 {
		return hr(r)
	}
	return fmt.Sprint(uint32(v.Val))
}

// setCodecValue 在编码中途写一个 ICodecAPI 属性，返回 SetValue 的 HRESULT 与写后读回的值。
func setCodecValue(e *mfEncoder, g *windows.GUID, v uint32) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.codec == 0 {
		return "没有 ICodecAPI"
	}
	val := variant{VT: vtUI4, Val: uint64(v)}
	r := vcall(e.codec, codecSetValue, uintptr(unsafe.Pointer(g)), uintptr(unsafe.Pointer(&val)))
	return fmt.Sprintf("set=%s 读回=%s", hr(r), codecValue(e, g))
}

// softFrames 生成接近屏幕内容的画面：缓慢移动的渐变、色块，加一点噪声，压缩难度介于静止画面与纯噪声之间。
func softFrames(w, h, n int) [][]byte {
	frames := make([][]byte, n)
	x := uint32(88172645)
	for i := range frames {
		f := make([]byte, w*h*3/2)
		for py := range h {
			for px := range w {
				x ^= x << 13
				x ^= x >> 17
				x ^= x << 5
				v := 40 + (px/3+py/5+i*6)%150 + int(x%13)
				if (px/64+py/64+i)%7 == 0 {
					v = 220 - int(x%9)
				}
				f[py*w+px] = byte(v)
			}
		}
		for j := w * h; j < len(f); j++ {
			f[j] = byte(110 + (j/w+i)%40)
		}
		frames[i] = f
	}
	return frames
}

// rateLine 把输出按 0.5 秒分桶，返回每桶 Mbps 与 [from, to) 区间的平均 Mbps。
func rateLine(out *probeOut, start time.Time, total time.Duration) (buckets []string, mean func(from, to time.Duration) float64) {
	out.mu.Lock()
	defer out.mu.Unlock()
	const step = 500 * time.Millisecond
	n := int(total / step)
	b := make([]int, n)
	for i, at := range out.at {
		if k := int(at.Sub(start) / step); k >= 0 && k < n {
			b[k] += out.sizes[i]
		}
	}
	for _, v := range b {
		buckets = append(buckets, fmt.Sprintf("%.1f", float64(v)*8/step.Seconds()/1e6))
	}
	mean = func(from, to time.Duration) float64 {
		sum := 0
		for k := int(from / step); k < int(to/step) && k < n; k++ {
			sum += b[k]
		}
		return float64(sum) * 8 / (to - from).Seconds() / 1e6
	}
	return buckets, mean
}

// runFrames 以 60 Hz 送 n 帧，在第 at 帧之前调用 mid（可为 nil），结束后等输出排空。
func runFrames(e *mfEncoder, frames [][]byte, n, at int, mid func()) time.Time {
	start := time.Now()
	tick := time.NewTicker(time.Second / 60)
	defer tick.Stop()
	for i := range n {
		if i == at && mid != nil {
			mid()
		}
		e.Encode(frames[i%len(frames)], i == 0)
		<-tick.C
	}
	time.Sleep(300 * time.Millisecond)
	return start
}

// probeAV1Rate 查 AV1 码率控制：起始码率是否生效、中途改码率是否生效、ScenarioInfo 与码率控制模式的影响；H.264 作对照。
func probeAV1Rate(t *testing.T) {
	const w, h = 1920, 1080
	contents := []struct {
		name   string
		frames [][]byte
	}{{"柔和画面", softFrames(w, h, 12)}, {"噪点", noiseFrames(w, h, 8)}}
	cases := []struct {
		name      string
		codec     Codec
		start, to int
		mode      int
		scenario  bool
		smallBuf  bool // 缓冲设为码率的 1/4（约 250 ms），中途随码率一起改
		late      bool
		peak      bool // 同时设 MaxBitRate = 目标码率，中途一起改
	}{
		{"生产配置 8→2", CodecAV1, clearBitRate, clearBitRate / 4, rateControlCBR, true, false, false, false},
		{"生产配置 起始 2", CodecAV1, clearBitRate / 4, 0, rateControlCBR, true, false, false, false},
		{"无 ScenarioInfo 8→2", CodecAV1, clearBitRate, clearBitRate / 4, rateControlCBR, false, false, false, false},
		{"不设 RateControlMode 8→2", CodecAV1, clearBitRate, clearBitRate / 4, -1, true, false, false, false},
		{"PeakConstrainedVBR（MaxBitRate=目标）8→2", CodecAV1, clearBitRate, clearBitRate / 4, rateControlPeakVBR, true, false, false, true},
		{"LowDelayVBR 8→2", CodecAV1, clearBitRate, clearBitRate / 4, rateControlLowDelayVBR, true, false, false, false},
		{"小缓冲 8→2", CodecAV1, clearBitRate, clearBitRate / 4, rateControlCBR, true, true, false, false},
		{"类型之后再设码率 8→2", CodecAV1, clearBitRate, clearBitRate / 4, rateControlCBR, true, false, true, false},
		{"H.264 对照 8→2", CodecH264, clearBitRate, clearBitRate / 4, rateControlCBR, false, false, false, false},
		{"H.264 对照 起始 2", CodecH264, clearBitRate / 4, 0, rateControlCBR, false, false, false, false},
		{"H.264 小缓冲 8→2", CodecH264, clearBitRate, clearBitRate / 4, rateControlCBR, false, true, false, false},
	}
	sub := map[Codec]windows.GUID{CodecAV1: mfVideoFormatAV1, CodecH264: mfVideoFormatH264}
	for _, ct := range contents {
		for _, c := range cases {
			for _, info := range enumEncoders(c.codec) {
				if !info.Hardware {
					info.act.release()
					continue
				}
				name := info.Name
				out := &probeOut{}
				o := probeOpts{codec: c.codec, out: sub[c.codec], in: mfVideoFormatNV12, bitRate: c.start, mode: c.mode, scenario: c.scenario, late: c.late}
				if c.smallBuf {
					o.bufSize = c.start / 4
				}
				if c.peak {
					o.maxRate = c.start
				}
				e, notes, err := openProbe(info, w, h, o, out.add)
				if err != nil {
					t.Logf("%s / %s / %q：打开失败 %v（%s）", ct.name, c.name, name, err, strings.Join(notes, " "))
					continue
				}
				e.mu.Lock()
				readback := fmt.Sprintf("读回 MeanBitRate=%s RateControlMode=%s ScenarioInfo=%s BufferSize=%s MaxBitRate=%s", codecValue(e, &codecMeanBitRate), codecValue(e, &codecRateControlMode), codecValue(e, &codecScenarioInfo), codecValue(e, &codecBufferSize), codecValue(e, &codecMaxBitRate))
				e.mu.Unlock()
				var change string
				start := runFrames(e, ct.frames, 240, 120, func() {
					if c.to > 0 {
						change = "中途 MeanBitRate " + setCodecValue(e, &codecMeanBitRate, uint32(c.to))
						if c.smallBuf {
							change += "；BufferSize " + setCodecValue(e, &codecBufferSize, uint32(c.to/4))
						}
						if c.peak {
							change += "；MaxBitRate " + setCodecValue(e, &codecMaxBitRate, uint32(c.to))
						}
					}
				})
				stats := e.stats()
				e.Close()
				buckets, mean := rateLine(out, start, 4*time.Second)
				target := c.start
				if c.to > 0 {
					target = c.to
				}
				t.Logf("%s / %s / %q\n    设置：%s\n    %s\n    %s\n    %s\n    每 0.5 秒 Mbps：%s\n    0.5–2 秒 %.2f Mbps，2.5–4 秒 %.2f Mbps（目标 %.0f → %.0f）",
					ct.name, c.name, name, strings.Join(notes, " "), readback, change, stats, strings.Join(buckets, " "),
					mean(500*time.Millisecond, 2*time.Second), mean(2500*time.Millisecond, 4*time.Second), float64(c.start)/1e6, float64(target)/1e6)
			}
		}
	}
}

// probeQPChange 编码中途把 MaxQP 调低（静止补清的做法之一），看码流是否变大；分别用柔和画面与静止画面。
func probeQPChange(t *testing.T) {
	const w, h = 1920, 1080
	soft := softFrames(w, h, 12)
	contents := []struct {
		name   string
		frames [][]byte
	}{{"柔和画面", soft}, {"静止画面", soft[:1]}}
	for _, ct := range contents {
		eachHWEncoder(t, w, h, func(t *testing.T, e *mfEncoder, out *probeOut) {
			e.mu.Lock()
			before := fmt.Sprintf("MaxQP=%s MinQP=%s", codecValue(e, &codecMaxQP), codecValue(e, &codecMinQP))
			e.mu.Unlock()
			var change string
			start := runFrames(e, ct.frames, 240, 120, func() {
				change = "MaxQP→20 " + setCodecValue(e, &codecMaxQP, 20)
			})
			stats := e.stats()
			e.Close()
			buckets, mean := rateLine(out, start, 4*time.Second)
			t.Logf("    %s：%s，%s\n    %s\n    每 0.5 秒 Mbps：%s\n    0.5–2 秒 %.2f Mbps，2.5–4 秒 %.2f Mbps",
				ct.name, before, change, stats, strings.Join(buckets, " "), mean(500*time.Millisecond, 2*time.Second), mean(2500*time.Millisecond, 4*time.Second))
		})
	}
}

// p010Frames 生成 10 bit 的移动渐变（P010：每个样本 16 bit，有效位在高 10 位）。
func p010Frames(w, h, n int) [][]byte {
	frames := make([][]byte, n)
	for i := range frames {
		f := make([]byte, w*h*3)
		y := unsafe.Slice((*uint16)(unsafe.Pointer(&f[0])), w*h*3/2)
		for py := range h {
			for px := range w {
				y[py*w+px] = uint16(64+(px/2+py/3+i*8)%876) << 6
			}
		}
		for j := w * h; j < len(y); j++ {
			y[j] = uint16(448+(j/w+i)%128) << 6
		}
		frames[i] = f
	}
	return frames
}

// probeTenBit 真正编码一段 HEVC Main / Main10 与 AV1 10 bit，码流写进 portal-diag 供检查位深。
func probeTenBit(t *testing.T) {
	const w, h = 1920, 1080
	nv12 := softFrames(w, h, 8)
	p010 := p010Frames(w, h, 8)
	cases := []struct {
		name   string
		file   string
		codec  Codec
		out    windows.GUID
		prof   uint32
		in     windows.GUID
		frames [][]byte
	}{
		{"HEVC Main + NV12", "hevc-main.h265", "", mfVideoFormatHEVC, hevcProfileMain, mfVideoFormatNV12, nv12},
		{"HEVC Main10 + P010", "hevc-main10.h265", "", mfVideoFormatHEVC, hevcProfileMain10, mfVideoFormatP010, p010},
		{"AV1 + P010", "av1-p010.obu", CodecAV1, mfVideoFormatAV1, 0, mfVideoFormatP010, p010},
	}
	dir := diagDir(t)
	for _, c := range cases {
		list := hwMFTs(c.in, c.out)
		if len(list) == 0 {
			t.Logf("%s：没有硬件 MFT", c.name)
		}
		for i, info := range list {
			if intelHybridAV1(info.act) {
				t.Logf("%s %q：Intel hybrid AV1，跳过", c.name, info.Name)
				info.act.release()
				continue
			}
			name := info.Name
			var data []byte
			var keys, n int
			out := func(s Sample) {
				if n < 120 {
					data = append(data, s.Data...)
				}
				n++
				if s.Keyframe {
					keys++
				}
			}
			e, notes, err := openProbe(info, w, h, probeOpts{codec: c.codec, out: c.out, profile: c.prof, in: c.in, bitRate: clearBitRate, mode: rateControlCBR, scenario: c.codec == CodecAV1}, out)
			if err != nil {
				t.Logf("%s %q：打开失败 %v（%s）", c.name, name, err, strings.Join(notes, " "))
				continue
			}
			runFrames(e, c.frames, 120, -1, nil)
			stats := e.stats()
			// HEVC 走 Annex B 原样输出，不认 HEVC 的关键帧（keyframes 恒为 0）也不补参数集；这里把输出类型里的序列头放在文件开头，确保能解码。
			e.mu.Lock()
			hdr := e.sequenceHeader()
			e.mu.Unlock()
			e.Close()
			if c.codec == "" {
				data = append(hdr, data...)
			}
			file := filepath.Join(dir, fmt.Sprintf("%d-%s", i, c.file))
			werr := os.WriteFile(file, data, 0o644)
			t.Logf("%s %q：%s\n    设置：%s\n    outputs=%d keyframes=%d bytes=%d 输出类型序列头 %d 字节；文件头 %d 字节=% x\n    写入 %s %v", c.name, name, stats, strings.Join(notes, " "), n, keys, len(data), len(hdr), min(16, len(data)), data[:min(16, len(data))], file, werr)
		}
	}
}

// newTexture 在 dev 上建一张 2D 纹理。
func newTexture(dev com, w, h int, format, usage, bind, cpu uint32) (com, error) {
	d := texture2DDesc{Width: uint32(w), Height: uint32(h), MipLevels: 1, ArraySize: 1, Format: format, SampleCount: 1, Usage: usage, BindFlags: bind, CPUAccessFlags: cpu}
	var t com
	return t, check("CreateTexture2D", vcall(dev, devCreateTexture2D, uintptr(unsafe.Pointer(&d)), 0, uintptr(unsafe.Pointer(&t))))
}

// textureSample 把一张 GPU 纹理包成 IMFSample（不复制像素）。
func textureSample(tex com) (com, error) {
	var buf, s com
	r, _, _ := procMFCreateDXGISurfaceBuffer.Call(uintptr(unsafe.Pointer(&iidID3D11Texture2D)), uintptr(tex), 0, 0, uintptr(unsafe.Pointer(&buf)))
	if err := check("MFCreateDXGISurfaceBuffer", r); err != nil {
		return 0, err
	}
	defer buf.release()
	var n uint32
	if check("GetMaxLength", vcall(buf, bufGetMaxLength, uintptr(unsafe.Pointer(&n)))) == nil {
		vcall(buf, bufSetCurrentLength, uintptr(n))
	}
	r, _, _ = procMFCreateSample.Call(uintptr(unsafe.Pointer(&s)))
	if err := check("MFCreateSample", r); err != nil {
		return 0, err
	}
	vcall(s, 42, uintptr(buf))
	return s, nil
}

// probeZeroCopy 把 NV12 画面放进 GPU 纹理，直接以纹理样本送给绑定了 DXGI 设备管理器的编码器，码流写进 portal-diag 供检查画面。
// 画面先从 CPU 上传（模拟采集后的纹理），计时只算包装与提交；对照组走现在的系统内存路径。
func probeZeroCopy(t *testing.T) {
	const w, h, n = 1920, 1080, 180
	dev, ctx, mgr, err := newProbeDevice()
	if err != nil {
		t.Logf("建 D3D11 设备 / 设备管理器失败：%v", err)
		return
	}
	defer dev.release()
	defer ctx.release()
	defer mgr.release()
	frames := make([][]byte, 30)
	for i := range frames {
		frames[i] = syntheticFrame(w, h, i)
	}
	staging, err := newTexture(dev, w, h, dxgiFormatNV12, d3d11UsageStaging, 0, d3d11CPUAccessWrite)
	if err != nil {
		t.Logf("staging 纹理：%v", err)
		return
	}
	defer staging.release()
	ring := make([]com, 6)
	for i := range ring {
		if ring[i], err = newTexture(dev, w, h, dxgiFormatNV12, d3d11UsageDefault, d3d11BindRenderTarget|d3d11BindShaderRes, 0); err != nil {
			t.Logf("NV12 纹理：%v", err)
			return
		}
		defer ring[i].release()
	}
	upload := func(i int) error {
		var m mappedSubresource
		if err := check("Map", vcall(ctx, ctxMap, uintptr(staging), 0, d3d11MapWrite, 0, uintptr(unsafe.Pointer(&m)))); err != nil {
			return err
		}
		pitch := int(m.RowPitch)
		dst := unsafe.Slice((*byte)(cPtr(m.Data)), pitch*h*3/2)
		f := frames[i%len(frames)]
		for y := range h * 3 / 2 {
			copy(dst[y*pitch:y*pitch+w], f[y*w:(y+1)*w])
		}
		vcall(ctx, ctxUnmap, uintptr(staging), 0)
		vcall(ctx, ctxCopyResource, uintptr(ring[i%len(ring)]), uintptr(staging))
		return nil
	}
	dir := diagDir(t)
	for _, c := range []struct {
		name  string
		codec Codec
		sub   windows.GUID
		file  string
	}{{"H.264", CodecH264, mfVideoFormatH264, "zerocopy.h264"}, {"AV1", CodecAV1, mfVideoFormatAV1, "zerocopy-av1.obu"}} {
		for i, info := range hwMFTs(mfVideoFormatNV12, c.sub) {
			if intelHybridAV1(info.act) {
				info.act.release()
				continue
			}
			name := info.Name
			var data []byte
			pout := &probeOut{}
			out := func(s Sample) {
				pout.add(s)
				if len(pout.sizes) <= 120 {
					data = append(data, s.Data...)
				}
			}
			e, notes, err := openProbe(info, w, h, probeOpts{codec: c.codec, out: c.sub, in: mfVideoFormatNV12, bitRate: clearBitRate, mode: rateControlCBR, scenario: c.codec == CodecAV1, mgr: mgr}, out)
			if err != nil {
				t.Logf("%s %q：打开失败 %v（%s）", c.name, name, err, strings.Join(notes, " "))
				continue
			}
			var submit, up durations
			in := make([]time.Time, 0, n)
			var serr error
			tick := time.NewTicker(time.Second / 60)
			for k := range n {
				t0 := time.Now()
				if serr = upload(k); serr != nil {
					break
				}
				t1 := time.Now()
				s, err := textureSample(ring[k%len(ring)])
				if err != nil {
					serr = err
					break
				}
				in = append(in, time.Now())
				encodeSample(e, s, k == 0)
				up.add(t1.Sub(t0))
				submit.add(time.Since(t1))
				<-tick.C
			}
			tick.Stop()
			time.Sleep(300 * time.Millisecond)
			stats := e.stats()
			e.Close()
			pout.mu.Lock()
			var lat durations
			for k := range min(len(pout.at), len(in)) {
				lat.add(pout.at[k].Sub(in[k]))
			}
			outs, keys := len(pout.sizes), pout.keys
			pout.mu.Unlock()
			file := filepath.Join(dir, fmt.Sprintf("%d-%s", i, c.file))
			werr := os.WriteFile(file, data, 0o644)
			t.Logf("%s %q：%s\n    设置：%s 提交出错=%v\n    outputs=%d keyframes=%d；上传 p50=%v；包装+提交 p50=%v p95=%v；延迟 p50=%v p95=%v\n    写入 %s %v",
				c.name, name, stats, strings.Join(notes, " "), serr, outs, keys, pct(up, 0.5), pct(submit, 0.5), pct(submit, 0.95), pct(lat, 0.5), pct(lat, 0.95), file, werr)
		}
	}
}
