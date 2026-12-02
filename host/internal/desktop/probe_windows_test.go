//go:build windows

package desktop

import (
	"fmt"
	"runtime"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// 试验性功能（见 docs/roadmap.md 的“实验：低延迟与高画质”）在 Windows 上的能力探测。只记录，不判失败：
//
//	desktop.test.exe -test.v -test.run TestWinProbe
//
// 这些 GUID、常量与 vtable 序号按 Windows SDK 头文件（codecapi.h、mfapi.h、mftransform.h、mfobjects.h、strmif.h、d3d10.h）核对过。

var (
	procMFCreateDXGIDeviceManager = modMFPlat.NewProc("MFCreateDXGIDeviceManager")

	mfSAD3D11Aware       = windows.GUID{Data1: 0x206b4fc8, Data2: 0xfcf9, Data3: 0x4c51, Data4: [8]byte{0xaf, 0xe3, 0x97, 0x64, 0x36, 0x9e, 0x33, 0xa0}}
	mfVideoFormatHEVC    = windows.GUID{Data1: 0x43564548, Data2: 0x0000, Data3: 0x0010, Data4: [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}} // FCC('HEVC')
	mfVideoFormatP010    = windows.GUID{Data1: 0x30313050, Data2: 0x0000, Data3: 0x0010, Data4: [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}} // FCC('P010')
	iidID3D10Multithread = windows.GUID{Data1: 0x9b7e4e00, Data2: 0x342c, Data3: 0x4106, Data4: [8]byte{0xa1, 0x9f, 0x4f, 0x27, 0x04, 0xf6, 0x89, 0xf0}}
	codecMaxQP           = windows.GUID{Data1: 0x3daf6f66, Data2: 0xa6a7, Data3: 0x45e0, Data4: [8]byte{0xa8, 0xe5, 0xf2, 0x74, 0x3f, 0x46, 0xa3, 0xa2}}
	codecMinQP           = windows.GUID{Data1: 0x0ee22c6a, Data2: 0xa37c, Data3: 0x4568, Data4: [8]byte{0xb5, 0xf1, 0x9d, 0x4c, 0x2b, 0x3a, 0xb8, 0x86}}
	codecFrameTypeQP     = windows.GUID{Data1: 0xaa70b610, Data2: 0xe03f, Data3: 0x450c, Data4: [8]byte{0xad, 0x07, 0x07, 0x31, 0x4e, 0x63, 0x9c, 0xe7}}
	codecEncodeQP        = windows.GUID{Data1: 0x2cb5696b, Data2: 0x23fb, Data3: 0x4ce1, Data4: [8]byte{0xa0, 0xf9, 0xef, 0x5b, 0x90, 0xfd, 0x55, 0xca}}
	codecCommonQuality   = windows.GUID{Data1: 0xfcbf57a3, Data2: 0x7ea5, Data3: 0x4b0c, Data4: [8]byte{0x96, 0x44, 0x69, 0xb4, 0x0c, 0x39, 0xc3, 0x91}}
	codecQualityVsSpeed  = windows.GUID{Data1: 0x98332df8, Data2: 0x03cd, Data3: 0x476b, Data4: [8]byte{0x89, 0xfa, 0x3f, 0x9e, 0x44, 0x2d, 0xec, 0x9f}}
	codecBufferSize      = windows.GUID{Data1: 0x0db96574, Data2: 0xb6a4, Data3: 0x4c8b, Data4: [8]byte{0x81, 0x06, 0x37, 0x73, 0xde, 0x03, 0x10, 0xcd}}
	codecMaxNumRefFrame  = windows.GUID{Data1: 0x964829ed, Data2: 0x94f9, Data3: 0x43b4, Data4: [8]byte{0xb7, 0x4d, 0xef, 0x40, 0x94, 0x4b, 0x69, 0xa0}}
)

const (
	mftMessageSetD3DManager = 2 // MFT_MESSAGE_SET_D3D_MANAGER
	hevcProfileMain         = 1 // eAVEncH265VProfile_Main_420_8
	hevcProfileMain10       = 2 // eAVEncH265VProfile_Main_420_10
	d3dDriverTypeHardware   = 1
	dxgiMgrResetDevice      = 7 // IMFDXGIDeviceManager::ResetDevice
	mtSetProtected          = 5 // ID3D10Multithread::SetMultithreadProtected
	codecIsSupported        = 3
	codecIsModifiable       = 4
	codecGetValue           = 8
	codecSetValue           = 9
	activateShutdown        = 34
)

func TestWinProbe(t *testing.T) {
	defer comThread()()
	if err := loadMF(); err != nil {
		t.Fatalf("Media Foundation: %v", err)
	}
	for _, step := range []struct {
		name string
		fn   func(*testing.T)
	}{
		{"MFTList", probeMFTList},
		{"CodecAPI", probeCodecAPI},
		{"BitRateChange", probeBitRateChange},
		{"Throughput120", probeThroughput120},
		{"D3DManager", probeD3DManager},
		{"HEVCMain10", probeHEVC},
		{"AV1Rate", probeAV1Rate},
		{"QPChange", probeQPChange},
		{"TenBit", probeTenBit},
		{"ZeroCopy", probeZeroCopy},
	} {
		t.Run(step.name, func(t *testing.T) {
			defer comThread()()
			step.fn(t)
		})
	}
}

// hwMFTs 列出 in → out 的硬件 MFT（不过滤 Intel hybrid AV1），调用方负责 release。
func hwMFTs(in, out windows.GUID) []encoderInfo {
	inT := regTypeInfo{mfMediaTypeVideo, in}
	outT := regTypeInfo{mfMediaTypeVideo, out}
	flags := uintptr(mftEnumFlagHardware | mftEnumFlagSortAndFilter)
	var arr uintptr
	var n uint32
	var r uintptr
	if runtime.GOARCH == "arm64" {
		g := (*[2]uint64)(unsafe.Pointer(&mftCategoryVideoEncoder))
		r, _, _ = procMFTEnumEx.Call(uintptr(g[0]), uintptr(g[1]), flags, uintptr(unsafe.Pointer(&inT)), uintptr(unsafe.Pointer(&outT)), uintptr(unsafe.Pointer(&arr)), uintptr(unsafe.Pointer(&n)))
	} else {
		r, _, _ = procMFTEnumEx.Call(uintptr(unsafe.Pointer(&mftCategoryVideoEncoder)), flags, uintptr(unsafe.Pointer(&inT)), uintptr(unsafe.Pointer(&outT)), uintptr(unsafe.Pointer(&arr)), uintptr(unsafe.Pointer(&n)))
	}
	if check("MFTEnumEx", r) != nil || arr == 0 {
		return nil
	}
	defer procCoTaskMemFree.Call(arr) //nolint:errcheck
	var list []encoderInfo
	for _, a := range unsafe.Slice((*com)(cPtr(arr)), n) {
		list = append(list, encoderInfo{Name: attrString(a, &mftFriendlyName), Hardware: true, act: a})
	}
	return list
}

func releaseInfos(list []encoderInfo) {
	for _, info := range list {
		info.act.release()
	}
}

var codecSubtypes = []struct {
	name  string
	codec Codec
	sub   windows.GUID
}{
	{"H.264", CodecH264, mfVideoFormatH264},
	{"AV1", CodecAV1, mfVideoFormatAV1},
	{"HEVC", "", mfVideoFormatHEVC},
}

// probeMFTList 列出各编码的硬件 MFT 及 CLSID；intelHybridAV1 标出被跳过的那个（这一判断还没在真机上见过）。
func probeMFTList(t *testing.T) {
	for _, c := range codecSubtypes {
		for _, in := range []struct {
			name string
			sub  windows.GUID
		}{{"NV12", mfVideoFormatNV12}, {"P010", mfVideoFormatP010}} {
			list := hwMFTs(in.sub, c.sub)
			for _, info := range list {
				var clsid windows.GUID
				vcall(info.act, attrGetGUID, uintptr(unsafe.Pointer(&mftTransformCLSID)), uintptr(unsafe.Pointer(&clsid)))
				t.Logf("%s → %s：%q clsid=%v intelHybridAV1=%v", in.name, c.name, info.Name, clsid, intelHybridAV1(info.act))
			}
			if len(list) == 0 {
				t.Logf("%s → %s：没有硬件 MFT", in.name, c.name)
			}
			releaseInfos(list)
		}
	}
}

// noiseFrames 生成几帧随机亮度噪声，让编码器跑满码率。
func noiseFrames(w, h, n int) [][]byte {
	frames := make([][]byte, n)
	x := uint32(2463534242)
	for i := range frames {
		f := make([]byte, w*h*3/2)
		for j := range w * h {
			x ^= x << 13
			x ^= x >> 17
			x ^= x << 5
			f[j] = byte(16 + x%220)
		}
		for j := w * h; j < len(f); j++ {
			f[j] = 128
		}
		frames[i] = f
	}
	return frames
}

type probeOut struct {
	mu    sync.Mutex
	sizes []int
	at    []time.Time
	keys  int
}

func (p *probeOut) add(s Sample) {
	p.mu.Lock()
	p.sizes = append(p.sizes, len(s.Data))
	p.at = append(p.at, time.Now())
	if s.Keyframe {
		p.keys++
	}
	p.mu.Unlock()
}

// eachHWEncoder 对每个 H.264 与 AV1 硬件编码器调用 fn（编码器由 fn 负责关闭）。
func eachHWEncoder(t *testing.T, w, h int, fn func(t *testing.T, e *mfEncoder, out *probeOut)) {
	for _, codec := range []Codec{CodecH264, CodecAV1} {
		for _, info := range enumEncoders(codec) {
			if !info.Hardware {
				info.act.release()
				continue
			}
			out := &probeOut{}
			e, err := openEncoder(info, codec, w, h, clearBitRate, out.add, nil)
			if err != nil {
				t.Logf("%s %s：打开失败：%v", codec, info.Name, err)
				continue
			}
			t.Logf("== %s %s", codec, info.Name)
			fn(t, e, out)
		}
	}
}

func hr(r uintptr) string { return fmt.Sprintf("0x%08X", uint32(r)) }

// probeCodecAPI 列出静止补清、编码缓冲要用的 ICodecAPI 属性：IsSupported / IsModifiable 的 HRESULT（S_OK=0x00000000，S_FALSE=0x00000001）
// 与当前值；编码一段后把 MaxQP 原值写回，看码流中途能否修改。
func probeCodecAPI(t *testing.T) {
	const w, h = 1920, 1080
	props := []struct {
		name string
		g    *windows.GUID
	}{
		{"AVEncVideoMaxQP", &codecMaxQP},
		{"AVEncVideoMinQP", &codecMinQP},
		{"AVEncVideoEncodeFrameTypeQP", &codecFrameTypeQP},
		{"AVEncVideoEncodeQP", &codecEncodeQP},
		{"AVEncCommonQuality", &codecCommonQuality},
		{"AVEncCommonQualityVsSpeed", &codecQualityVsSpeed},
		{"AVEncCommonBufferSize", &codecBufferSize},
		{"AVEncCommonMeanBitRate", &codecMeanBitRate},
		{"AVEncCommonRateControlMode", &codecRateControlMode},
		{"AVEncVideoMaxNumRefFrame", &codecMaxNumRefFrame},
		{"AVLowLatencyMode", &codecLowLatency},
		{"AVEncVideoForceKeyFrame", &codecForceKeyFrame},
	}
	frames := noiseFrames(w, h, 4)
	eachHWEncoder(t, w, h, func(t *testing.T, e *mfEncoder, out *probeOut) {
		defer e.Close()
		if e.codec == 0 {
			t.Log("    没有 ICodecAPI")
			return
		}
		for i := range 30 {
			e.Encode(frames[i%len(frames)], i == 0)
			time.Sleep(time.Second / 60)
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		for _, p := range props {
			sup := vcall(e.codec, codecIsSupported, uintptr(unsafe.Pointer(p.g)))
			mod := vcall(e.codec, codecIsModifiable, uintptr(unsafe.Pointer(p.g)))
			var v variant
			get := vcall(e.codec, codecGetValue, uintptr(unsafe.Pointer(p.g)), uintptr(unsafe.Pointer(&v)))
			val := "-"
			if int32(get) >= 0 {
				val = fmt.Sprintf("vt=%d %d", v.VT, v.Val)
			}
			t.Logf("    %-28s supported=%s modifiable=%s get=%s value=%s", p.name, hr(sup), hr(mod), hr(get), val)
			if p.g == &codecMaxQP && int32(get) >= 0 {
				set := vcall(e.codec, codecSetValue, uintptr(unsafe.Pointer(p.g)), uintptr(unsafe.Pointer(&v)))
				t.Logf("    %-28s 编码中写回原值 set=%s", p.name, hr(set))
			}
		}
	})
}

// probeBitRateChange 编码中途把码率从 8 Mbps 降到 2 Mbps，比较前后两秒的输出（理想比例约 4）。AMD 已经实测过，这里补 NVIDIA / Intel。
func probeBitRateChange(t *testing.T) {
	const w, h = 1920, 1080
	frames := noiseFrames(w, h, 8)
	eachHWEncoder(t, w, h, func(t *testing.T, e *mfEncoder, out *probeOut) {
		var switchAt time.Time
		for i := range 240 {
			if i == 120 {
				e.SetBitRate(clearBitRate / 4)
				switchAt = time.Now()
			}
			e.Encode(frames[i%len(frames)], i == 0)
			time.Sleep(time.Second / 60)
		}
		time.Sleep(300 * time.Millisecond)
		stats := e.stats()
		e.Close()
		out.mu.Lock()
		defer out.mu.Unlock()
		// 换码率后 0.5 秒内的输出不算，留给编码器收敛。
		var before, after int
		for i, at := range out.at {
			switch {
			case at.Before(switchAt):
				before += out.sizes[i]
			case at.After(switchAt.Add(500 * time.Millisecond)):
				after += out.sizes[i]
			}
		}
		beforeRate := float64(before) * 8 / 2
		afterRate := float64(after) * 8 / 1.5
		ratio := 0.0
		if afterRate > 0 {
			ratio = beforeRate / afterRate
		}
		t.Logf("    %s\n    前 %.2f Mbps，后 %.2f Mbps，比例 %.1f（理想约 4）keyframes=%d", stats, beforeRate/1e6, afterRate/1e6, ratio, out.keys)
	})
}

// probeThroughput120 在 2560×1600 下按 120 Hz 送帧，看硬件编码器跟不跟得上（媒体类型仍按 60 fps 声明，只测吞吐和每帧耗时）。
func probeThroughput120(t *testing.T) {
	const w, h = 2560, 1600
	frames := noiseFrames(w, h, 8)
	eachHWEncoder(t, w, h, func(t *testing.T, e *mfEncoder, out *probeOut) {
		const n = 360
		in := make([]time.Time, 0, n)
		tick := time.NewTicker(time.Second / 120)
		start := time.Now()
		for i := range n {
			<-tick.C
			in = append(in, time.Now())
			e.Encode(frames[i%len(frames)], i == 0)
		}
		tick.Stop()
		elapsed := time.Since(start)
		time.Sleep(300 * time.Millisecond)
		stats := e.stats()
		e.Close()
		out.mu.Lock()
		defer out.mu.Unlock()
		var lat durations
		for i := range min(len(out.at), len(in)) {
			lat.add(out.at[i].Sub(in[i]))
		}
		t.Logf("    %s\n    送入 %d 帧 / %v（%.0f fps），输出 %d 帧；按序号配对的延迟 p50=%v p95=%v（有丢帧时偏大）",
			stats, n, elapsed.Round(time.Millisecond), float64(n)/elapsed.Seconds(), len(out.sizes), pct(lat, 0.5), pct(lat, 0.95))
	})
}

// newProbeDevice 在默认显卡上建一个带视频支持、开启多线程保护的 D3D11 设备（连同即时上下文），并创建 DXGI 设备管理器。
func newProbeDevice() (dev, ctx, mgr com, err error) {
	if err = loadD3D(); err != nil {
		return 0, 0, 0, err
	}
	var level uint32
	r, _, _ := procD3D11CreateDevice.Call(0, d3dDriverTypeHardware, 0, d3d11CreateDeviceBGRA|d3d11CreateDeviceVideo, 0, 0, d3d11SDKVersion,
		uintptr(unsafe.Pointer(&dev)), uintptr(unsafe.Pointer(&level)), uintptr(unsafe.Pointer(&ctx)))
	if err = check("D3D11CreateDevice", r); err != nil {
		return 0, 0, 0, err
	}
	if mt, err := dev.query(&iidID3D10Multithread); err == nil {
		vcall(mt, mtSetProtected, 1)
		mt.release()
	}
	var token uint32
	r, _, _ = procMFCreateDXGIDeviceManager.Call(uintptr(unsafe.Pointer(&token)), uintptr(unsafe.Pointer(&mgr)))
	if err = check("MFCreateDXGIDeviceManager", r); err != nil {
		ctx.release()
		dev.release()
		return 0, 0, 0, err
	}
	if err = check("ResetDevice", vcall(mgr, dxgiMgrResetDevice, uintptr(dev), uintptr(token))); err != nil {
		mgr.release()
		ctx.release()
		dev.release()
		return 0, 0, 0, err
	}
	return dev, ctx, mgr, nil
}

// probeD3DManager 看硬件 MFT 是否接受 DXGI 设备管理器（GPU 零拷贝的前提），接受后能否照常设置 NV12 输入。
// 设备建在默认显卡上；多显卡机器上编码器属于另一块显卡时可能失败。
func probeD3DManager(t *testing.T) {
	dev, ctx, mgr, err := newProbeDevice()
	if err != nil {
		t.Logf("建 D3D11 设备 / 设备管理器失败：%v", err)
		return
	}
	defer dev.release()
	defer ctx.release()
	defer mgr.release()
	for _, c := range codecSubtypes[:2] {
		for _, info := range hwMFTs(mfVideoFormatNV12, c.sub) {
			if intelHybridAV1(info.act) {
				t.Logf("%s %q：Intel hybrid AV1，跳过", c.name, info.Name)
				info.act.release()
				continue
			}
			e := &mfEncoder{info: info, kind: c.codec, w: 1920, h: 1080, bitRate: clearBitRate}
			line := probeD3DOne(e, mgr)
			vcall(info.act, activateShutdown)
			e.release()
			t.Logf("%s %q：%s", c.name, info.Name, line)
		}
	}
}

func probeD3DOne(e *mfEncoder, mgr com) string {
	if err := check("ActivateObject", vcall(e.info.act, 33, uintptr(unsafe.Pointer(&iidIMFTransform)), uintptr(unsafe.Pointer(&e.mft)))); err != nil {
		return err.Error()
	}
	aware := "未声明"
	var attrs com
	if check("GetAttributes", vcall(e.mft, mftGetAttributes, uintptr(unsafe.Pointer(&attrs)))) == nil && attrs != 0 {
		var v, async uint32
		if check("GetUINT32", vcall(attrs, attrGetUINT32, uintptr(unsafe.Pointer(&mfSAD3D11Aware)), uintptr(unsafe.Pointer(&v)))) == nil {
			aware = fmt.Sprint(v)
		}
		if check("GetUINT32", vcall(attrs, attrGetUINT32, uintptr(unsafe.Pointer(&mfTransformAsync)), uintptr(unsafe.Pointer(&async)))) == nil && async != 0 {
			_ = setUINT32(attrs, &mfTransformAsyncUnlock, 1)
		}
		attrs.release()
	}
	set := vcall(e.mft, mftProcessMessage, mftMessageSetD3DManager, uintptr(mgr))
	outErr := e.setOutputType()
	inErr := e.setInputType()
	// 解除绑定，再关闭。
	vcall(e.mft, mftProcessMessage, mftMessageSetD3DManager, 0)
	return fmt.Sprintf("D3D11_AWARE=%s SET_D3D_MANAGER=%s 之后 SetOutputType=%v SetInputType(NV12)=%v", aware, hr(set), outErr, inErr)
}

// probeHEVC 看 HEVC 硬件 MFT 能否设成 Main10 + P010 输入（HDR 实验的前提），并以 Main + NV12 作对照。
func probeHEVC(t *testing.T) {
	cases := []struct {
		name    string
		profile uint32
		in      windows.GUID
	}{{"Main + NV12", hevcProfileMain, mfVideoFormatNV12}, {"Main10 + P010", hevcProfileMain10, mfVideoFormatP010}}
	for _, c := range cases {
		list := hwMFTs(c.in, mfVideoFormatHEVC)
		if len(list) == 0 {
			t.Logf("%s：没有枚举到硬件 MFT", c.name)
		}
		for _, info := range list {
			t.Logf("%s %q：%s", c.name, info.Name, probeHEVCOne(info, c.profile, c.in))
			vcall(info.act, activateShutdown)
			info.act.release()
		}
	}
}

func probeHEVCOne(info encoderInfo, profile uint32, in windows.GUID) string {
	var mft com
	if err := check("ActivateObject", vcall(info.act, 33, uintptr(unsafe.Pointer(&iidIMFTransform)), uintptr(unsafe.Pointer(&mft)))); err != nil {
		return err.Error()
	}
	defer mft.release()
	var attrs com
	if check("GetAttributes", vcall(mft, mftGetAttributes, uintptr(unsafe.Pointer(&attrs)))) == nil && attrs != 0 {
		var async uint32
		if check("GetUINT32", vcall(attrs, attrGetUINT32, uintptr(unsafe.Pointer(&mfTransformAsync)), uintptr(unsafe.Pointer(&async)))) == nil && async != 0 {
			_ = setUINT32(attrs, &mfTransformAsyncUnlock, 1)
		}
		attrs.release()
	}
	e := &mfEncoder{w: 1920, h: 1080}
	typ := func(sub *windows.GUID) (com, error) {
		t, err := newMediaType()
		if err != nil {
			return 0, err
		}
		e.commonType(t)
		_ = setGUID(t, &mfMTSubtype, sub)
		return t, nil
	}
	out, err := typ(&mfVideoFormatHEVC)
	if err != nil {
		return err.Error()
	}
	_ = setUINT32(out, &mfMTAvgBitrate, clearBitRate)
	_ = setUINT32(out, &mfMTMPEG2Profile, profile)
	outErr := check("SetOutputType", vcall(mft, mftSetOutputType, 0, uintptr(out), 0))
	out.release()
	inT, err := typ(&in)
	if err != nil {
		return err.Error()
	}
	inErr := check("SetInputType", vcall(mft, mftSetInputType, 0, uintptr(inT), 0))
	inT.release()
	return fmt.Sprintf("SetOutputType=%v SetInputType=%v", outErr, inErr)
}
