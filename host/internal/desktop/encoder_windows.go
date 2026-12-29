//go:build windows

package desktop

import (
	"cmp"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Media Foundation 编码。H.264 优先硬件 MFT（通常是异步的），不可用时回落到微软的软件编码器；AV1 只用硬件 MFT（见 ADR-0008）。
// 输入是系统内存中的 NV12，或者（硬件 MFT 接受 DXGI 设备管理器时）GPU 上的 NV12 纹理，见 zerocopy_windows.go。

const (
	mftEnumFlagSyncMFT       = 0x01
	mftEnumFlagHardware      = 0x04
	mftEnumFlagSortAndFilter = 0x40

	mftMessageCommandFlush         = 0x00000000
	mftMessageNotifyBeginStreaming = 0x10000000
	mftMessageNotifyEndStreaming   = 0x10000001
	mftMessageNotifyStartOfStream  = 0x10000003
	mftOutputStreamProvidesSamples = 0x100
	mftOutputStreamCanProvide      = 0x200

	meError                 = 1
	meTransformNeedInput    = 601
	meTransformHaveOutput   = 602
	mfVideoInterlaceProgr   = 2
	mfVideoTransferBT709    = 1
	mfNominalRange16235     = 2
	mfVideoPrimariesBT709   = 2
	mfVideoTransFunc709     = 5
	h264ProfileConstrained  = 256
	h264ProfileBaseline     = 66
	hevcProfileMain         = 1  // eAVEncH265VProfile_Main_420_8
	hevcProfileMain10       = 2  // eAVEncH265VProfile_Main_420_10
	mfVideoTransferBT2020   = 4  // MFVideoTransferMatrix_BT2020_10
	mfVideoPrimariesBT2020  = 9  // MFVideoPrimaries_BT2020
	mfVideoTransFunc2084    = 15 // MFVideoTransFunc_2084（PQ）
	vtBool                  = 11
	vtUI4                   = 19
	rateControlCBR          = 0
	scenarioDisplayRemoting = 1 // eAVScenarioInfo_DisplayRemoting：启用屏幕内容工具
	// av1FailAfter 是 AV1（或 HEVC）编码器连续出错多少次后放弃，交给 Hub 改用 H.264。
	av1FailAfter = 5
	// gopSeconds 是关键帧间隔（秒）。
	gopSeconds          = 10
	encoderShutdownWait = 2 * time.Second
)

// IMFAttributes / IMFMediaType 的方法序号。
const (
	attrGetUINT32          = 7
	attrGetGUID            = 10
	attrGetAllocatedString = 13
	attrGetBlobSize        = 14
	attrGetBlob            = 15
	attrSetUINT32          = 21
	attrSetUINT64          = 22
	attrSetGUID            = 24
)

// IMFTransform 的方法序号。
const (
	mftGetOutputStreamInfo    = 7
	mftGetAttributes          = 8
	mftGetInputAvailableType  = 13
	mftGetOutputAvailableType = 14
	mftSetInputType           = 15
	mftSetOutputType          = 16
	mftGetOutputCurrentType   = 18
	mftProcessMessage         = 23
	mftProcessInput           = 24
	mftProcessOutput          = 25
)

type regTypeInfo struct{ Major, Sub windows.GUID }

type variant struct {
	VT  uint16
	_   [3]uint16
	Val uint64
	_   uint64
}

type mftOutputStreamInfo struct{ Flags, Size, Alignment uint32 }

type mftOutputDataBuffer struct {
	StreamID uint32
	_        uint32
	Sample   com
	Status   uint32
	_        uint32
	Events   com
}

// encoderInfo 描述一个可用的编码器。
type encoderInfo struct {
	Name     string
	Hardware bool
	act      com
}

// enumEncoders 列出 NV12 → codec 的编码器（硬件在前），调用方负责 release。AV1 只列硬件编码器，并跳过 Intel 的 hybrid AV1 MFT；
// SDR 的 HEVC 只列硬件编码器；HEVC Main10 只列接受 P010 的硬件编码器（HDR，见 hevc_windows.go）。
func enumEncoders(codec Codec) []encoderInfo {
	in := regTypeInfo{mfMediaTypeVideo, mfVideoFormatNV12}
	out := regTypeInfo{mfMediaTypeVideo, mfVideoFormatH264}
	kinds := []bool{true, false}
	switch codec {
	case CodecAV1:
		out.Sub = mfVideoFormatAV1
		kinds = []bool{true}
	case CodecHEVC:
		out.Sub = mfVideoFormatHEVC
		kinds = []bool{true}
	case CodecHEVC10:
		in.Sub, out.Sub = mfVideoFormatP010, mfVideoFormatHEVC
		kinds = []bool{true}
	}
	var list []encoderInfo
	for _, hw := range kinds {
		flags := uintptr(mftEnumFlagSyncMFT | mftEnumFlagSortAndFilter)
		if hw {
			flags = mftEnumFlagHardware | mftEnumFlagSortAndFilter
		}
		var arr uintptr
		var n uint32
		// guidCategory 按值传递：x64 上大于 8 字节的结构体传指针，arm64 上 16 字节的结构体放进两个寄存器。
		// 指针参数必须直接写在 Call 的参数里，才能保证调用期间有效。
		var r uintptr
		if runtime.GOARCH == "arm64" {
			g := (*[2]uint64)(unsafe.Pointer(&mftCategoryVideoEncoder))
			r, _, _ = procMFTEnumEx.Call(uintptr(g[0]), uintptr(g[1]), flags, uintptr(unsafe.Pointer(&in)), uintptr(unsafe.Pointer(&out)), uintptr(unsafe.Pointer(&arr)), uintptr(unsafe.Pointer(&n)))
		} else {
			r, _, _ = procMFTEnumEx.Call(uintptr(unsafe.Pointer(&mftCategoryVideoEncoder)), flags, uintptr(unsafe.Pointer(&in)), uintptr(unsafe.Pointer(&out)), uintptr(unsafe.Pointer(&arr)), uintptr(unsafe.Pointer(&n)))
		}
		if check("MFTEnumEx", r) != nil || arr == 0 {
			continue
		}
		for _, a := range unsafe.Slice((*com)(cPtr(arr)), n) {
			if codec == CodecAV1 && intelHybridAV1(a) {
				a.release()
				continue
			}
			list = append(list, encoderInfo{Name: attrString(a, &mftFriendlyName), Hardware: hw, act: a})
		}
		_, _, _ = procCoTaskMemFree.Call(arr)
	}
	return list
}

// intelHybridAV1 报告 MFT 是否为 Intel 的 hybrid AV1 编码器：Chromium 因为它不稳定而跳过（按 CLSID 识别，
// 见 media_foundation_video_encode_accelerator_win.cc 的 kIntelAV1HybridEncoderCLSID）。未在真机上验证。
func intelHybridAV1(act com) bool {
	var clsid windows.GUID
	if check("GetGUID", vcall(act, attrGetGUID, uintptr(unsafe.Pointer(&mftTransformCLSID)), uintptr(unsafe.Pointer(&clsid)))) != nil {
		return false
	}
	return clsid == clsidIntelHybridAV1
}

// probeEncoder 报告本机是否有 codec 的硬件编码器（只看是否列得出来，打开失败由 Hub 回落）。
func probeEncoder(codec Codec) bool {
	defer comThread()()
	list := enumEncoders(codec)
	for _, info := range list {
		info.act.release()
	}
	return len(list) > 0
}

func attrString(attrs com, key *windows.GUID) string {
	var p uintptr
	var n uint32
	if check("GetAllocatedString", vcall(attrs, attrGetAllocatedString, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&n)))) != nil || p == 0 {
		return ""
	}
	defer procCoTaskMemFree.Call(p) //nolint:errcheck
	return windows.UTF16ToString(unsafe.Slice((*uint16)(cPtr(p)), n))
}

func setUINT32(attrs com, key *windows.GUID, v uint32) error {
	return check("SetUINT32", vcall(attrs, attrSetUINT32, uintptr(unsafe.Pointer(key)), uintptr(v)))
}

func setUINT64(attrs com, key *windows.GUID, v uint64) error {
	return check("SetUINT64", vcall(attrs, attrSetUINT64, uintptr(unsafe.Pointer(key)), uintptr(v)))
}

func setGUID(attrs com, key, v *windows.GUID) error {
	return check("SetGUID", vcall(attrs, attrSetGUID, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(v))))
}

// mfEncoder 是一个打开的 MFT 编码器。
type mfEncoder struct {
	info    encoderInfo
	kind    Codec
	fail    func(error)
	async   bool
	w, h    int
	bitRate int
	// fps 是帧率上限，用于输出类型、GOP 与样本时长；curFPS 是当前的帧率（随码率降低），约一帧的缓冲按它算。
	fps, curFPS int
	// buffer 是码率控制的缓冲（AVEncCommonBufferSize）；defaultBuffer 是打开时读到的编码器默认值（比特，读不到为 0）。
	buffer        EncodeBuffer
	defaultBuffer uint32
	// bufferPinned：默认缓冲下已因放大平均码率改设过缓冲（见 setBufferSize）。
	bufferPinned bool
	// bufferInBytes：这个编码器按字节设缓冲（见 setBufferBits），bufferUnitKnown 表示已经查过。
	bufferUnitKnown, bufferInBytes bool
	mft                            com
	codec                          com // ICodecAPI，可能没有
	events                         com // IMFMediaEventGenerator（异步 MFT）
	provides                       bool
	// gpu：绑定了 DXGI 设备管理器，输入是纹理样本；gpuNote 是没能绑定的原因。
	gpu     bool
	gpuNote string
	outSize uint32
	// soft 是代替 MFT 的 OpenH264（见 newSoftMF），这时没有 mft，同步编码。
	soft  *softEncoder
	out   func(Sample)
	start time.Time
	done  chan struct{}

	mu sync.Mutex
	// outq 是持 mu 时产生、还没交给 out 的输出；unlock 在放开 mu 之后按顺序交出（out 会进 Hub 的锁、同步写网络），
	// outMu 保证不同线程交出的顺序与产生的顺序一致。
	outq       []Sample
	outMu      sync.Mutex
	seqHeader  []byte
	need       int
	pending    com
	pendingKey bool
	closed     bool
	// errRun 是连续出错的次数，出帧后清零；failed：已经调用过 fail；gpuFailed：零拷贝路径上持续出错。
	errRun    int
	failed    bool
	gpuFailed bool
	// dead：异步 MFT 已停止工作（GetEvent 出错或报告了致命的 MEError），不会再有输出，要重建。
	dead bool
	// 诊断计数。
	inputs, outputs int
	lastErr         error
	// lastIn 是最近一个输入样本的时间（100 ns，相对 start），严格递增；submitted 按样本时间记下交给编码器的时刻。
	lastIn    int64
	submitted map[int64]time.Time
	// fed 按样本时间记下 ProcessInput 的时刻（见 Sample.Fed）。
	fed map[int64]time.Time
}

// errNoEncoder 表示没有能用的编码器。
var errNoEncoder = errors.New("desktop: no usable encoder")

// errNoD3DManager 表示编码器不接受 DXGI 设备管理器（不能走零拷贝）。
var errNoD3DManager = errors.New("desktop: encoder rejected the DXGI device manager")

// newEncoder 依次尝试各个编码器，返回第一个能按要求配置的。prefer 非空时只用名字包含它的编码器（诊断用）。
// fail 在 AV1 编码器运行中持续出错时调用一次（H.264 不调用），可以为 nil。mgr 非 0 时让硬件编码器绑定这个 DXGI 设备管理器，
// 先找接受它的编码器，都不接受时再按系统内存输入打开（见 mfEncoder.gpu）。
// rc 给出码率、帧率上限（0 表示 maxFPS）与是否用约一帧的缓冲。
func newEncoder(codec Codec, w, h int, rc rateConfig, prefer string, out func(Sample), fail func(error), mgr com) (*mfEncoder, error) {
	if codec == CodecH264 && useSoft() {
		return newSoftMF(w, h, rc, out)
	}
	if mgr != 0 {
		var notes []string
		enc, err := pickEncoder(codec, w, h, rc, prefer, out, fail, mgr, &notes)
		if err == nil && enc.gpu {
			return enc, nil
		}
		if enc != nil {
			enc.Close()
		}
		enc, err = pickEncoder(codec, w, h, rc, prefer, out, fail, 0, nil)
		if enc != nil {
			enc.gpuNote = strings.Join(notes, "; ")
		}
		return enc, err
	}
	return pickEncoder(codec, w, h, rc, prefer, out, fail, 0, nil)
}

// pickEncoder 返回第一个能按要求配置的编码器。mgr 非 0 时只要接受设备管理器的硬件编码器，不接受的原因记进 notes。
func pickEncoder(codec Codec, w, h int, rc rateConfig, prefer string, out func(Sample), fail func(error), mgr com, notes *[]string) (*mfEncoder, error) {
	list := enumEncoders(codec)
	var errs []string
	var enc *mfEncoder
	for _, info := range list {
		if enc != nil || (prefer != "" && !strings.Contains(strings.ToLower(info.Name), strings.ToLower(prefer))) {
			info.act.release()
			continue
		}
		if mgr != 0 && !info.Hardware {
			info.act.release()
			continue
		}
		e, err := openEncoder(info, codec, w, h, rc, out, fail, mgr)
		if errors.Is(err, errNoD3DManager) {
			*notes = append(*notes, fmt.Sprintf("%s: %v", info.Name, err))
			continue
		}
		if err != nil {
			// openEncoder 失败时已经释放了 info.act。
			errs = append(errs, fmt.Sprintf("%s: %v", info.Name, err))
			continue
		}
		enc = e
	}
	if enc == nil {
		if len(list) == 0 {
			return nil, fmt.Errorf("%w: no %s encoder", errNoEncoder, codec)
		}
		return nil, fmt.Errorf("%w: %s (%s)", errNoEncoder, codec, strings.Join(errs, "; "))
	}
	return enc, nil
}

// newSoftMF 用 OpenH264 代替 MFT（见 soft.go），输入同样是系统内存里的 NV12，同步编码。帧率不超过 softMaxFPS。
func newSoftMF(w, h int, rc rateConfig, out func(Sample)) (*mfEncoder, error) {
	fps := min(cmp.Or(rc.fps, maxFPS), softMaxFPS)
	se, err := newSoftEncoder(w, h, rc.bitRate, fps)
	if err != nil {
		return nil, fmt.Errorf("%w: OpenH264: %v", errNoEncoder, err)
	}
	done := make(chan struct{})
	close(done)
	return &mfEncoder{info: encoderInfo{Name: "OpenH264"}, kind: CodecH264, w: w, h: h, bitRate: rc.bitRate, fps: fps, curFPS: fps, buffer: rc.buffer,
		out: out, start: time.Now(), done: done, soft: se}, nil
}

// encodeSoft 用 OpenH264 编码一帧 NV12（紧密排列）。编码器为守住码率跳过的帧没有输出，与 MFT 丢帧一样。
func (e *mfEncoder) encodeSoft(frame []byte, key bool, captured time.Time) {
	e.mu.Lock()
	defer e.unlock()
	if e.closed {
		return
	}
	n := e.w * e.h
	if len(frame) < n*3/2 {
		e.errLocked(fmt.Errorf("desktop: NV12 frame is %d bytes, want %d", len(frame), n*3/2))
		return
	}
	submitted := time.Now()
	if captured.IsZero() {
		captured = submitted
	}
	e.inputs++
	smp, ok, err := e.soft.encodeNV12(frame[:n], e.w, frame[n:n*3/2], e.w, key, captured)
	if err != nil {
		e.errLocked(err)
		return
	}
	if !ok {
		return
	}
	e.errRun = 0
	e.outputs++
	smp.Captured, smp.Submitted = captured, submitted
	e.outq = append(e.outq, smp)
}

// unlock 放开 mu，再把期间产生的输出交给 out。
func (e *mfEncoder) unlock() {
	q := e.outq
	e.outq = nil
	if len(q) == 0 {
		e.mu.Unlock()
		return
	}
	e.outMu.Lock()
	e.mu.Unlock()
	defer e.outMu.Unlock()
	for _, smp := range q {
		e.out(smp)
	}
}

// rateConfig 是打开编码器时的码率设置。
type rateConfig struct {
	bitRate int
	// fps 是帧率上限，0 表示 maxFPS。
	fps int
	// buffer 是码率控制的缓冲（VBV），码率变化时跟着改。
	buffer EncodeBuffer
}

func openEncoder(info encoderInfo, codec Codec, w, h int, rc rateConfig, out func(Sample), fail func(error), mgr com) (e *mfEncoder, err error) {
	bitRate := rc.bitRate
	e = &mfEncoder{info: info, kind: codec, fail: fail, w: w, h: h, bitRate: bitRate, fps: cmp.Or(rc.fps, maxFPS), curFPS: cmp.Or(rc.fps, maxFPS), buffer: rc.buffer,
		out: out, start: time.Now(), done: make(chan struct{})}
	defer func() {
		if err != nil {
			if e.mft != 0 {
				// 只 Release 不会结束硬件编码会话（NVENC 等同时可开的会话有限），要先 ShutdownObject。
				vcall(info.act, 34)
			}
			e.release()
		}
	}()
	if err = check("ActivateObject", vcall(info.act, 33, uintptr(unsafe.Pointer(&iidIMFTransform)), uintptr(unsafe.Pointer(&e.mft)))); err != nil {
		return e, err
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
	if mgr != 0 {
		// 设备管理器必须和编码器在同一块显卡上：属于别的显卡的 MFT 在这里就拒绝（见 roadmap 的零拷贝实测）。
		// 零拷贝必须绑定：不接受时直接放弃这个编码器，不必再配置、启动事件循环。
		if err = check("SET_D3D_MANAGER", vcall(e.mft, mftProcessMessage, mftMessageSetD3DManager, uintptr(mgr))); err != nil {
			return e, fmt.Errorf("%w: %v", errNoD3DManager, err)
		}
		e.gpu = true
	}
	e.codec, _ = e.mft.query(&iidICodecAPI)
	e.setCodec(&codecRateControlMode, vtUI4, rateControlCBR)
	e.setCodec(&codecMeanBitRate, vtUI4, uint64(bitRate))
	e.setCodec(&codecGOPSize, vtUI4, uint64(e.fps*gopSeconds))
	if e.buffer == BufferHalfSecond {
		e.defaultBuffer, _ = e.codecUint32(&codecBufferSize)
	}
	e.setBufferSize()
	e.setCodec(&codecBPictureCount, vtUI4, 0)
	e.setCodec(&codecLowLatency, vtBool, 0xffff)
	if codec == CodecAV1 || (codec == CodecHEVC && hevcScenario) {
		e.setCodec(&codecScenarioInfo, vtUI4, scenarioDisplayRemoting)
	}

	if err = e.setOutputType(); err != nil {
		return e, err
	}
	if err = e.setInputType(); err != nil {
		return e, err
	}
	var si mftOutputStreamInfo
	if err = check("GetOutputStreamInfo", vcall(e.mft, mftGetOutputStreamInfo, 0, uintptr(unsafe.Pointer(&si)))); err != nil {
		return e, err
	}
	e.provides = si.Flags&(mftOutputStreamProvidesSamples|mftOutputStreamCanProvide) != 0
	e.outSize = max(si.Size, uint32(w*h*3/2))
	if e.async {
		if e.events, err = e.mft.query(&iidIMFMediaEventGenerator); err != nil {
			return e, err
		}
	}
	_ = check("BeginStreaming", vcall(e.mft, mftProcessMessage, mftMessageNotifyBeginStreaming, 0))
	_ = check("StartOfStream", vcall(e.mft, mftProcessMessage, mftMessageNotifyStartOfStream, 0))
	if e.async {
		go e.eventLoop()
	} else {
		close(e.done)
	}
	return e, nil
}

// SetRate 修改平均码率（CBR 下编码器在码流中途生效）与当前帧率（不超过 fps，只用于约一帧的缓冲）。
// 没有 ICodecAPI 时不生效，只能靠降帧率。
func (e *mfEncoder) SetRate(r, fps int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	fps = min(max(fps, 1), e.fps)
	if e.soft != nil {
		e.soft.setRate(r, fps)
		e.bitRate, e.curFPS = r, fps
		return
	}
	if r == e.bitRate && fps == e.curFPS {
		return
	}
	old := e.meanBitRate()
	e.bitRate, e.curFPS = r, fps
	if m := e.meanBitRate(); m != old {
		e.setCodec(&codecMeanBitRate, vtUI4, uint64(m))
	}
	e.setBufferSize()
}

// meanBitRate 返回交给编码器的平均码率。AMD 按输出类型的帧率（fps）分每帧的预算，不看样本时间与时长：
// 降到 curFPS 送帧时实际只出 bitRate × curFPS / fps（2560×1440 桌面画面 15 fps 时约 0.3 倍，中途 SetRate 与
// 直接打开相同，改样本时长也一样，TestWinRateUp 2026-12-20），所以按比例放大。别家的编码器没有测过，不放大。
func (e *mfEncoder) meanBitRate() int {
	if e.curFPS > 0 && e.curFPS < e.fps && strings.HasPrefix(e.info.Name, "AMD") {
		return int(int64(e.bitRate) * int64(e.fps) / int64(e.curFPS))
	}
	return e.bitRate
}

// setBufferSize 设置码率控制的缓冲：约一帧为 bitRate / 当前帧率 比特（按上限算的话，实际帧率较低时每帧最多只能
// 用到一部分码率）；约 0.5 秒为 bitRate / 2 比特，与帧率无关，但不小于编码器的默认值：它的用意是放大缓冲，
// 而 NVIDIA 的默认值（约 22 Mbit，8 Mbps 下约 2.7 秒）本来就更大。AMD 不看默认值：H.264 读不出（为 0），
// HEVC 的默认值约 3 秒，60 fps 时实际码率是目标的 1.1–1.5 倍（TestWinHighRate 2026-12-29）。
// 默认时不设；但 AMD 降帧率放大了平均码率（见 meanBitRate）之后，它的默认缓冲也跟着放大，15 fps 时实际码率超出
// 目标 1.3–1.5 倍，这时起改为约 0.5 秒（bitRate / 2，实际 1.0–1.1 倍；约 1 秒时仍超 1.2–1.3 倍，
// TestWinRateUp 2026-12-20），升回原帧率后也不再改回（读不出默认值）。
// 不支持中途修改的编码器只在打开时生效。
func (e *mfEncoder) setBufferSize() {
	switch e.buffer {
	case BufferDefault:
		if e.meanBitRate() != e.bitRate {
			e.bufferPinned = true
		}
		if e.bufferPinned {
			e.setBufferBits(uint64(e.bitRate / 2))
		}
	case BufferOneFrame:
		e.setBufferBits(uint64(e.bitRate / e.curFPS))
	case BufferHalfSecond:
		bits := uint64(e.bitRate / 2)
		if !strings.HasPrefix(e.info.Name, "AMD") {
			bits = max(bits, uint64(e.defaultBuffer))
		}
		e.setBufferBits(bits)
	}
}

// setBufferBits 把缓冲设为 bits 比特。AMD 的 HEVC MFT 按字节设、按比特读（设 4,000,000 读回 32,000,000，
// 驱动 32.0.21045.35002；同一驱动的 H.264 按比特），不换算的话缓冲大 8 倍，高画质的实际码率是目标的 1.6–3 倍。
// 第一次设完读回来看是哪一种。
func (e *mfEncoder) setBufferBits(bits uint64) {
	if !e.bufferUnitKnown {
		e.setCodec(&codecBufferSize, vtUI4, bits)
		got, ok := e.codecUint32(&codecBufferSize)
		e.bufferUnitKnown, e.bufferInBytes = true, ok && uint64(got) == bits*8
		if !e.bufferInBytes {
			return
		}
	}
	if e.bufferInBytes {
		bits /= 8
	}
	e.setCodec(&codecBufferSize, vtUI4, bits)
}

// codecUint32 读一个 VT_UI4 的 ICodecAPI 属性（GetValue）。
func (e *mfEncoder) codecUint32(api *windows.GUID) (uint32, bool) {
	if e.codec == 0 {
		return 0, false
	}
	var v variant
	if r := vcall(e.codec, 8, uintptr(unsafe.Pointer(api)), uintptr(unsafe.Pointer(&v))); int32(r) < 0 || v.VT != vtUI4 {
		return 0, false
	}
	return uint32(v.Val), true
}

func (e *mfEncoder) setCodec(api *windows.GUID, vt uint16, v uint64) {
	if e.codec == 0 {
		return
	}
	val := variant{VT: vt, Val: v}
	vcall(e.codec, 9, uintptr(unsafe.Pointer(api)), uintptr(unsafe.Pointer(&val)))
}

func newMediaType() (com, error) {
	var t com
	r, _, _ := procMFCreateMediaType.Call(uintptr(unsafe.Pointer(&t)))
	return t, check("MFCreateMediaType", r)
}

func (e *mfEncoder) commonType(t com) {
	_ = setGUID(t, &mfMTMajorType, &mfMediaTypeVideo)
	_ = setUINT64(t, &mfMTFrameSize, uint64(e.w)<<32|uint64(e.h))
	_ = setUINT64(t, &mfMTFrameRate, uint64(e.fps)<<32|1)
	_ = setUINT64(t, &mfMTPixelAspectRatio, 1<<32|1)
	_ = setUINT32(t, &mfMTInterlaceMode, mfVideoInterlaceProgr)
	_ = setUINT32(t, &mfMTVideoNominalRange, mfNominalRange16235)
	if e.kind == CodecHEVC10 {
		_ = setUINT32(t, &mfMTYUVMatrix, mfVideoTransferBT2020)
		_ = setUINT32(t, &mfMTVideoPrimaries, mfVideoPrimariesBT2020)
		_ = setUINT32(t, &mfMTTransferFunction, mfVideoTransFunc2084)
		return
	}
	_ = setUINT32(t, &mfMTYUVMatrix, mfVideoTransferBT709)
	_ = setUINT32(t, &mfMTVideoPrimaries, mfVideoPrimariesBT709)
	_ = setUINT32(t, &mfMTTransferFunction, mfVideoTransFunc709)
}

// inputFormat 是输入的像素格式：HEVC Main10 是 P010，其余是 NV12。
func (e *mfEncoder) inputFormat() windows.GUID {
	if e.kind == CodecHEVC10 {
		return mfVideoFormatP010
	}
	return mfVideoFormatNV12
}

// setOutputType 设置输出。H.264 优先 Constrained Baseline（与 SDP 的 profile-level-id 42e01f 一致），不支持时用 Baseline；
// AV1 不指定 profile，硬件编码器默认 Main（8 bit 4:2:0）；HEVC 是 Main（profile-id=1，SDR）或 Main10（profile-id=2，HDR）。
func (e *mfEncoder) setOutputType() error {
	if e.kind == CodecAV1 || e.kind.hevc() {
		t, err := newMediaType()
		if err != nil {
			return err
		}
		e.commonType(t)
		sub := mfVideoFormatAV1
		switch e.kind {
		case CodecHEVC:
			sub = mfVideoFormatHEVC
			_ = setUINT32(t, &mfMTMPEG2Profile, hevcProfileMain)
		case CodecHEVC10:
			sub = mfVideoFormatHEVC
			_ = setUINT32(t, &mfMTMPEG2Profile, hevcProfileMain10)
		}
		_ = setGUID(t, &mfMTSubtype, &sub)
		_ = setUINT32(t, &mfMTAvgBitrate, uint32(e.bitRate))
		err = check("SetOutputType", vcall(e.mft, mftSetOutputType, 0, uintptr(t), 0))
		t.release()
		return err
	}
	var err error
	for _, profile := range []uint32{h264ProfileConstrained, h264ProfileBaseline} {
		var t com
		if t, err = newMediaType(); err != nil {
			return err
		}
		e.commonType(t)
		_ = setGUID(t, &mfMTSubtype, &mfVideoFormatH264)
		_ = setUINT32(t, &mfMTAvgBitrate, uint32(e.bitRate))
		_ = setUINT32(t, &mfMTMPEG2Profile, profile)
		err = check("SetOutputType", vcall(e.mft, mftSetOutputType, 0, uintptr(t), 0))
		t.release()
		if err == nil {
			return nil
		}
	}
	return err
}

// setInputType 设置 NV12（HEVC 是 P010）输入；自己构造的类型不被接受时，从编码器提供的类型里找。
func (e *mfEncoder) setInputType() error {
	t, err := newMediaType()
	if err != nil {
		return err
	}
	e.commonType(t)
	in := e.inputFormat()
	_ = setGUID(t, &mfMTSubtype, &in)
	err = check("SetInputType", vcall(e.mft, mftSetInputType, 0, uintptr(t), 0))
	t.release()
	if err == nil {
		return nil
	}
	for i := uintptr(0); ; i++ {
		var at com
		if check("GetInputAvailableType", vcall(e.mft, mftGetInputAvailableType, 0, i, uintptr(unsafe.Pointer(&at)))) != nil {
			return err
		}
		var sub windows.GUID
		vcall(at, 10, uintptr(unsafe.Pointer(&mfMTSubtype)), uintptr(unsafe.Pointer(&sub)))
		if sub == in {
			e.commonType(at)
			err2 := check("SetInputType", vcall(e.mft, mftSetInputType, 0, uintptr(at), 0))
			at.release()
			if err2 == nil {
				return nil
			}
			continue
		}
		at.release()
	}
}

// newSample 把一帧 NV12 复制进新的 IMFSample。
func (e *mfEncoder) newSample(frame []byte) (com, error) {
	var buf, s com
	r, _, _ := procMFCreateMemoryBuffer.Call(uintptr(len(frame)), uintptr(unsafe.Pointer(&buf)))
	if err := check("MFCreateMemoryBuffer", r); err != nil {
		return 0, err
	}
	defer buf.release()
	var p uintptr
	if err := check("Lock", vcall(buf, 3, uintptr(unsafe.Pointer(&p)), 0, 0)); err != nil {
		return 0, err
	}
	copy(unsafe.Slice((*byte)(cPtr(p)), len(frame)), frame)
	vcall(buf, 4)
	vcall(buf, 6, uintptr(len(frame)))
	r, _, _ = procMFCreateSample.Call(uintptr(unsafe.Pointer(&s)))
	if err := check("MFCreateSample", r); err != nil {
		return 0, err
	}
	vcall(s, 42, uintptr(buf))
	return s, nil
}

// Encode 提交一帧，采集时刻按现在算（诊断与测试用）。
func (e *mfEncoder) Encode(frame []byte, key bool) { e.EncodeAt(frame, key, time.Time{}) }

// EncodeAt 提交一帧，captured 是画面的采集时刻（为零时按现在算）。异步编码器还没要输入时只保留最新的一帧。
func (e *mfEncoder) EncodeAt(frame []byte, key bool, captured time.Time) {
	if e.soft != nil {
		e.encodeSoft(frame, key, captured)
		return
	}
	s, err := e.newSample(frame)
	if err != nil {
		e.mu.Lock()
		e.errLocked(err)
		e.mu.Unlock()
		return
	}
	e.submit(s, key, captured)
}

// EncodeSample 提交一个现成的样本（零拷贝路径的纹理样本），接管调用方的一个引用。
func (e *mfEncoder) EncodeSample(s com, key bool, captured time.Time) {
	e.submit(s, key, captured)
}

// stampLocked 把采集时刻写进样本时间（编码器原样带到输出上，由 outputLocked 读回），保证严格递增。
func (e *mfEncoder) stampLocked(s com, captured time.Time) {
	now := time.Now()
	if captured.IsZero() {
		captured = now
	}
	t := int64(captured.Sub(e.start) / 100)
	if t <= e.lastIn {
		t = e.lastIn + 1
	}
	e.lastIn = t
	vcall(s, 36, uintptr(t))
	vcall(s, 38, uintptr(10_000_000/e.fps))
	if e.submitted == nil {
		e.submitted = map[int64]time.Time{}
	}
	if len(e.submitted) >= 64 {
		// 编码器丢掉的帧不会有输出：只留较新的一半。
		for k := range e.submitted {
			if k < t-int64(time.Second/100) {
				delete(e.submitted, k)
				delete(e.fed, k)
			}
		}
	}
	e.submitted[t] = now
}

// timesLocked 由输出样本的时间取回采集、提交与送入编码器的时刻。
func (e *mfEncoder) timesLocked(s com) (captured, submitted, fed time.Time) {
	var t int64
	if check("GetSampleTime", vcall(s, 35, uintptr(unsafe.Pointer(&t)))) != nil {
		return
	}
	submitted, fed = e.submitted[t], e.fed[t]
	delete(e.submitted, t)
	delete(e.fed, t)
	if submitted.IsZero() {
		return time.Time{}, time.Time{}, time.Time{}
	}
	return e.start.Add(time.Duration(t) * 100), submitted, fed
}

// Busy 报告异步编码器是否还没取走上一帧（再提交会把它顶掉）。
func (e *mfEncoder) Busy() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.pending != 0
}

// GPUFailed 报告零拷贝路径上编码器是否持续出错（之后应改走系统内存）。
func (e *mfEncoder) GPUFailed() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.gpuFailed
}

func (e *mfEncoder) submit(s com, key bool, captured time.Time) {
	e.mu.Lock()
	defer e.unlock()
	if e.closed {
		s.release()
		return
	}
	e.stampLocked(s, captured)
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

func (e *mfEncoder) feedLocked() {
	if e.pending == 0 {
		return
	}
	if e.pendingKey {
		e.setCodec(&codecForceKeyFrame, vtUI4, 1)
	}
	var t int64
	if check("GetSampleTime", vcall(e.pending, 35, uintptr(unsafe.Pointer(&t)))) == nil {
		if e.fed == nil {
			e.fed = map[int64]time.Time{}
		}
		e.fed[t] = time.Now()
	}
	err := check("ProcessInput", vcall(e.mft, mftProcessInput, 0, uintptr(e.pending), 0))
	e.pending.release()
	e.pending = 0
	if err != nil {
		// 这一帧没送进去：关键帧请求留给下一帧。
		e.errLocked(err)
		return
	}
	e.pendingKey = false
	e.inputs++
	e.need = max(e.need-1, 0)
}

// mftOutputDataBufferIncomplete 是 MFT_OUTPUT_DATA_BUFFER_INCOMPLETE：这次之后还有输出，要再调用 ProcessOutput。
const mftOutputDataBufferIncomplete = 0x01000000

// outputLocked 取出一个编码结果，返回是否可能还有更多。
func (e *mfEncoder) outputLocked() bool {
	more, _ := e.processOutputLocked()
	return more
}

// processOutputLocked 调用一次 ProcessOutput。more：同步编码器可能还有输出；again：这次的输出还没取到
// （输出类型变了已重新协商，或者 MFT 标记了 INCOMPLETE），异步编码器不会为它再发 METransformHaveOutput，要立即再取。
func (e *mfEncoder) processOutputLocked() (more, again bool) {
	var s com
	if !e.provides {
		var err error
		if s, err = emptySample(e.outSize); err != nil {
			e.errLocked(err)
			return false, false
		}
	}
	db := mftOutputDataBuffer{Sample: s}
	var status uint32
	r := vcall(e.mft, mftProcessOutput, 0, 1, uintptr(unsafe.Pointer(&db)), uintptr(unsafe.Pointer(&status)))
	db.Events.release()
	incomplete := db.Status&mftOutputDataBufferIncomplete != 0
	switch {
	case uint32(r) == mfETransformStreamChange:
		s.release()
		var t com
		if check("GetOutputAvailableType", vcall(e.mft, mftGetOutputAvailableType, 0, 0, uintptr(unsafe.Pointer(&t)))) == nil {
			vcall(e.mft, mftSetOutputType, 0, uintptr(t), 0)
			t.release()
		}
		// 新的输出类型可能要更大的输出缓冲。
		var si mftOutputStreamInfo
		if check("GetOutputStreamInfo", vcall(e.mft, mftGetOutputStreamInfo, 0, uintptr(unsafe.Pointer(&si)))) == nil {
			e.outSize = max(si.Size, uint32(e.w*e.h*3/2))
		}
		e.seqHeader = nil
		return true, true
	case uint32(r) == mfETransformNeedMoreInput:
		s.release()
		return false, false
	case int32(r) < 0:
		if db.Sample != s {
			db.Sample.release()
		}
		s.release()
		e.errLocked(&hrError{"ProcessOutput", uint32(r)})
		return false, false
	}
	// 自带样本的编码器可以返回成功但不给样本（MFT_OUTPUT_DATA_BUFFER_NO_SAMPLE，如码控丢帧）。
	if db.Sample == 0 {
		return incomplete, incomplete
	}
	data := sampleBytes(db.Sample)
	// MFSampleExtension_CleanPoint 标记关键帧；不是所有编码器都设置。
	var clean uint32
	if check("GetUINT32", vcall(db.Sample, attrGetUINT32, uintptr(unsafe.Pointer(&mfSampleCleanPoint)), uintptr(unsafe.Pointer(&clean)))) != nil {
		clean = 0
	}
	captured, submitted, fed := e.timesLocked(db.Sample)
	db.Sample.release()
	if len(data) > 0 {
		e.errRun = 0
		e.emitLocked(Sample{Data: data, Keyframe: clean != 0, Captured: captured, Submitted: submitted, Fed: fed, Encoded: time.Now()})
	}
	return true, incomplete
}

// maxOutputRetries 是一个 METransformHaveOutput 最多连续调用 ProcessOutput 的次数（见 processOutputLocked 的 again）。
const maxOutputRetries = 4

// errLocked 记下错误。零拷贝路径上连续出错 zeroCopyFailAfter 次时先标记 gpuFailed（由采集改走系统内存重建）；
// 系统内存路径上 AV1 编码器连续出错 av1FailAfter 次时调用一次 fail，由 Hub 改用 H.264。
func (e *mfEncoder) errLocked(err error) {
	e.lastErr = err
	e.errRun++
	if e.gpu {
		e.gpuFailed = e.gpuFailed || e.errRun >= zeroCopyFailAfter
		return
	}
	if e.kind != CodecH264 && e.fail != nil && !e.failed && e.errRun >= av1FailAfter {
		e.failed = true
		go e.fail(err)
	}
}

// fatalLocked 记下让编码器无法继续的错误：零拷贝时直接改走系统内存，AV1 / H265 直接让 Hub 改编码，其他情况由采集重建。
func (e *mfEncoder) fatalLocked(err error) {
	e.lastErr = err
	e.dead = true
	if e.gpu {
		e.gpuFailed = true
		return
	}
	if e.kind != CodecH264 && e.fail != nil && !e.failed {
		e.failed = true
		go e.fail(err)
	}
}

// Dead 报告编码器是否已经停止工作（见 mfEncoder.dead）。
func (e *mfEncoder) Dead() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.dead
}

// failing 返回编码器停止工作或连续出错 av1FailAfter 次的原因（nil 表示正常）。
func (e *mfEncoder) failing() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.dead || e.errRun >= av1FailAfter {
		return cmp.Or(e.lastErr, errors.New("encoder stopped"))
	}
	return nil
}

func emptySample(size uint32) (com, error) {
	var buf, s com
	r, _, _ := procMFCreateMemoryBuffer.Call(uintptr(size), uintptr(unsafe.Pointer(&buf)))
	if err := check("MFCreateMemoryBuffer", r); err != nil {
		return 0, err
	}
	defer buf.release()
	r, _, _ = procMFCreateSample.Call(uintptr(unsafe.Pointer(&s)))
	if err := check("MFCreateSample", r); err != nil {
		return 0, err
	}
	vcall(s, 42, uintptr(buf))
	return s, nil
}

func sampleBytes(s com) []byte {
	if s == 0 {
		return nil
	}
	var buf com
	if check("ConvertToContiguousBuffer", vcall(s, 41, uintptr(unsafe.Pointer(&buf)))) != nil {
		return nil
	}
	defer buf.release()
	var p uintptr
	var maxLen, cur uint32
	if check("Lock", vcall(buf, 3, uintptr(unsafe.Pointer(&p)), uintptr(unsafe.Pointer(&maxLen)), uintptr(unsafe.Pointer(&cur)))) != nil {
		return nil
	}
	defer vcall(buf, 4)
	return slices.Clone(unsafe.Slice((*byte)(cPtr(p)), cur))
}

// emitLocked 输出一帧。smp.Keyframe 先是编码器的 CleanPoint 标记。
func (e *mfEncoder) emitLocked(smp Sample) {
	switch e.kind {
	case CodecAV1:
		e.emitAV1Locked(smp)
	case CodecHEVC, CodecHEVC10:
		e.emitH265Locked(smp)
	default:
		e.emitH264Locked(smp)
	}
}

// emitH265Locked 输出 Annex B：IRAP 帧前缺少 VPS / SPS / PPS 时，从输出类型的序列头补上。
func (e *mfEncoder) emitH265Locked(smp Sample) {
	e.outputs++
	data := smp.Data
	key := hevcKeyframe(data)
	if key && !hevcHasVPS(data) {
		if e.seqHeader == nil {
			e.seqHeader = e.sequenceHeader()
		}
		data = append(slices.Clone(e.seqHeader), data...)
	}
	smp.Data, smp.Keyframe = data, key
	e.outq = append(e.outq, smp)
}

// emitAV1Locked 输出 AV1：每个关键帧前都带 sequence header。码流里带了就记下来，没带时补上（来自码流或输出类型的序列头）。
func (e *mfEncoder) emitAV1Locked(smp Sample) {
	e.outputs++
	data := smp.Data
	key := smp.Keyframe || av1Keyframe(data)
	if av1HasOBU(data, obuSequenceHeader) {
		e.seqHeader = av1SequenceHeader(data)
	} else if key {
		if e.seqHeader == nil {
			e.seqHeader = av1SequenceHeader(e.sequenceHeader())
		}
		data = append(slices.Clone(e.seqHeader), data...)
	}
	smp.Data, smp.Keyframe = data, key
	e.outq = append(e.outq, smp)
}

// emitH264Locked 输出 Annex B：关键帧前缺少 SPS / PPS 时，从输出类型的序列头补上。
func (e *mfEncoder) emitH264Locked(smp Sample) {
	e.outputs++
	data := smp.Data
	key := isKeyframe(data)
	if key && !slices.Contains(nalTypes(data), nalSPS) {
		if e.seqHeader == nil {
			e.seqHeader = e.sequenceHeader()
		}
		data = append(slices.Clone(e.seqHeader), data...)
	}
	smp.Data, smp.Keyframe = data, key
	e.outq = append(e.outq, smp)
}

func (e *mfEncoder) sequenceHeader() []byte {
	var t com
	if check("GetOutputCurrentType", vcall(e.mft, mftGetOutputCurrentType, 0, uintptr(unsafe.Pointer(&t)))) != nil {
		return []byte{}
	}
	defer t.release()
	var n uint32
	if check("GetBlobSize", vcall(t, attrGetBlobSize, uintptr(unsafe.Pointer(&mfMTMPEGSequenceHeader)), uintptr(unsafe.Pointer(&n)))) != nil || n == 0 {
		return []byte{}
	}
	b := make([]byte, n)
	if check("GetBlob", vcall(t, attrGetBlob, uintptr(unsafe.Pointer(&mfMTMPEGSequenceHeader)), uintptr(unsafe.Pointer(&b[0])), uintptr(n), 0)) != nil {
		return []byte{}
	}
	return b
}

// eventLoop 处理异步 MFT 的事件，直到编码器关闭。
func (e *mfEncoder) eventLoop() {
	defer close(e.done)
	defer comThread()()
	for {
		var ev com
		if err := check("GetEvent", vcall(e.events, 3, 0, uintptr(unsafe.Pointer(&ev)))); err != nil {
			// 不是 Close 引起的（如驱动重置、设备移除）：编码器不会再出帧，马上让采集重建，不要一直停在最后一帧。
			e.mu.Lock()
			if !e.closed {
				e.fatalLocked(err)
			}
			e.mu.Unlock()
			return
		}
		var typ uint32
		vcall(ev, 33, uintptr(unsafe.Pointer(&typ)))
		var status uint32
		if typ == meError {
			vcall(ev, 35, uintptr(unsafe.Pointer(&status))) // IMFMediaEvent::GetStatus
		}
		ev.release()
		e.mu.Lock()
		if e.closed {
			e.mu.Unlock()
			return
		}
		switch typ {
		case meError:
			// MEError 带着失败的 HRESULT 时流已经终止，通常只发这一次。
			if int32(status) < 0 {
				e.fatalLocked(&hrError{"MEError", status})
			} else {
				e.errLocked(errors.New("desktop: encoder reported MEError"))
			}
		case meTransformNeedInput:
			e.need++
			e.feedLocked()
		case meTransformHaveOutput:
			for range maxOutputRetries {
				if _, again := e.processOutputLocked(); !again {
					break
				}
			}
		}
		e.unlock()
	}
}

// lastError 返回最近一次错误。
func (e *mfEncoder) lastError() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.lastErr
}

// stats 返回诊断信息。
func (e *mfEncoder) stats() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	kind := "software"
	if e.info.Hardware {
		kind = "hardware"
	}
	mode := "sync"
	if e.async {
		mode = "async"
	}
	if e.gpu {
		mode += ", zero-copy"
	}
	s := fmt.Sprintf("%s %s (%s, %s) %dx%d inputs=%d outputs=%d", e.kind, e.info.Name, kind, mode, e.w, e.h, e.inputs, e.outputs)
	if e.lastErr != nil {
		s += " lastErr=" + e.lastErr.Error()
	}
	return s
}

func (e *mfEncoder) Close() {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	e.closed = true
	if e.soft != nil {
		e.mu.Unlock()
		e.soft.close()
		return
	}
	// 持锁停止并关闭 MFT：eventLoop 拿到锁后先看 closed，不会与这里并发调用 ProcessInput / ProcessOutput。
	// 关闭让阻塞的 GetEvent 返回；先 flush 并结束流，有的硬件 MFT 只靠 ShutdownObject 不会唤醒 GetEvent。
	if e.mft != 0 {
		_ = check("Flush", vcall(e.mft, mftProcessMessage, mftMessageCommandFlush, 0))
		_ = check("EndStreaming", vcall(e.mft, mftProcessMessage, mftMessageNotifyEndStreaming, 0))
	}
	vcall(e.info.act, 34) // IMFActivate::ShutdownObject
	e.mu.Unlock()
	select {
	case <-e.done:
	case <-time.After(encoderShutdownWait):
		// eventLoop 还卡在 GetEvent 里，这时释放 events 与 MFT 就是释放后使用：等它退出后再释放，一直不退就留着。
		// 调用方随后释放的纹理与设备只是减引用，MFT 自己还拿着引用。
		go func() {
			<-e.done
			e.mu.Lock()
			defer e.mu.Unlock()
			e.release()
		}()
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.release()
}

func (e *mfEncoder) release() {
	releaseAll(&e.pending, &e.events, &e.codec, &e.mft, &e.info.act)
}
