//go:build windows

package desktop

import (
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

// Media Foundation H.264 编码：优先硬件 MFT（通常是异步的），不可用时回落到微软的软件编码器。输入是系统内存中的 NV12。

const (
	mftEnumFlagSyncMFT       = 0x01
	mftEnumFlagHardware      = 0x04
	mftEnumFlagSortAndFilter = 0x40

	mftMessageNotifyBeginStreaming = 0x10000000
	mftMessageNotifyStartOfStream  = 0x10000003
	mftOutputStreamProvidesSamples = 0x100
	mftOutputStreamCanProvide      = 0x200

	meTransformNeedInput   = 601
	meTransformHaveOutput  = 602
	mfVideoInterlaceProgr  = 2
	mfVideoTransferBT709   = 1
	mfNominalRange16235    = 2
	mfVideoPrimariesBT709  = 2
	mfVideoTransFunc709    = 5
	h264ProfileConstrained = 256
	h264ProfileBaseline    = 66
	vtBool                 = 11
	vtUI4                  = 19
	rateControlCBR         = 0
	gopFrames              = maxFPS * 10
	frameDuration100ns     = 10_000_000 / maxFPS
	encoderShutdownWait    = 2 * time.Second
)

// IMFAttributes / IMFMediaType 的方法序号。
const (
	attrGetUINT32          = 7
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

// enumEncoders 列出 NV12 → H.264 的编码器（硬件在前），调用方负责 release。
func enumEncoders() []encoderInfo {
	in := regTypeInfo{mfMediaTypeVideo, mfVideoFormatNV12}
	out := regTypeInfo{mfMediaTypeVideo, mfVideoFormatH264}
	var list []encoderInfo
	for _, hw := range []bool{true, false} {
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
			list = append(list, encoderInfo{Name: attrString(a, &mftFriendlyName), Hardware: hw, act: a})
		}
		_, _, _ = procCoTaskMemFree.Call(arr)
	}
	return list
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
	info     encoderInfo
	async    bool
	w, h     int
	bitRate  int
	mft      com
	codec    com // ICodecAPI，可能没有
	events   com // IMFMediaEventGenerator（异步 MFT）
	provides bool
	outSize  uint32
	out      func(Sample)
	start    time.Time
	done     chan struct{}

	mu         sync.Mutex
	seqHeader  []byte
	need       int
	pending    com
	pendingKey bool
	closed     bool
	// 诊断计数。
	inputs, outputs int
	lastErr         error
}

// newEncoder 依次尝试各个编码器，返回第一个能按要求配置的。prefer 非空时只用名字包含它的编码器（诊断用）。
func newEncoder(w, h, bitRate int, prefer string, out func(Sample)) (*mfEncoder, error) {
	list := enumEncoders()
	var errs []string
	var enc *mfEncoder
	for _, info := range list {
		if enc != nil || (prefer != "" && !strings.Contains(strings.ToLower(info.Name), strings.ToLower(prefer))) {
			info.act.release()
			continue
		}
		e, err := openEncoder(info, w, h, bitRate, out)
		if err != nil {
			// openEncoder 失败时已经释放了 info.act。
			errs = append(errs, fmt.Sprintf("%s: %v", info.Name, err))
			continue
		}
		enc = e
	}
	if enc == nil {
		if len(list) == 0 {
			return nil, errors.New("desktop: no H.264 encoder")
		}
		return nil, fmt.Errorf("desktop: no usable H.264 encoder (%s)", strings.Join(errs, "; "))
	}
	return enc, nil
}

func openEncoder(info encoderInfo, w, h, bitRate int, out func(Sample)) (e *mfEncoder, err error) {
	e = &mfEncoder{info: info, w: w, h: h, bitRate: bitRate, out: out, start: time.Now(), done: make(chan struct{})}
	defer func() {
		if err != nil {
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
	e.codec, _ = e.mft.query(&iidICodecAPI)
	e.setCodec(&codecRateControlMode, vtUI4, rateControlCBR)
	e.setCodec(&codecMeanBitRate, vtUI4, uint64(bitRate))
	e.setCodec(&codecGOPSize, vtUI4, gopFrames)
	e.setCodec(&codecBPictureCount, vtUI4, 0)
	e.setCodec(&codecLowLatency, vtBool, 0xffff)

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

// SetBitRate 修改平均码率（CBR 下编码器在码流中途生效）。没有 ICodecAPI 时不生效，只能靠降帧率。
func (e *mfEncoder) SetBitRate(r int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	e.bitRate = r
	e.setCodec(&codecMeanBitRate, vtUI4, uint64(r))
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
	_ = setUINT64(t, &mfMTFrameRate, uint64(maxFPS)<<32|1)
	_ = setUINT64(t, &mfMTPixelAspectRatio, 1<<32|1)
	_ = setUINT32(t, &mfMTInterlaceMode, mfVideoInterlaceProgr)
	_ = setUINT32(t, &mfMTYUVMatrix, mfVideoTransferBT709)
	_ = setUINT32(t, &mfMTVideoNominalRange, mfNominalRange16235)
	_ = setUINT32(t, &mfMTVideoPrimaries, mfVideoPrimariesBT709)
	_ = setUINT32(t, &mfMTTransferFunction, mfVideoTransFunc709)
}

// setOutputType 设置 H.264 输出：优先 Constrained Baseline（与 SDP 的 profile-level-id 42e01f 一致），不支持时用 Baseline。
func (e *mfEncoder) setOutputType() error {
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

// setInputType 设置 NV12 输入；自己构造的类型不被接受时，从编码器提供的类型里找 NV12。
func (e *mfEncoder) setInputType() error {
	t, err := newMediaType()
	if err != nil {
		return err
	}
	e.commonType(t)
	_ = setGUID(t, &mfMTSubtype, &mfVideoFormatNV12)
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
		if sub == mfVideoFormatNV12 {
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
	vcall(s, 36, uintptr(time.Since(e.start)/100))
	vcall(s, 38, frameDuration100ns)
	return s, nil
}

// Encode 提交一帧。异步编码器还没要输入时只保留最新的一帧。
func (e *mfEncoder) Encode(frame []byte, key bool) {
	s, err := e.newSample(frame)
	if err != nil {
		e.mu.Lock()
		e.lastErr = err
		e.mu.Unlock()
		return
	}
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

func (e *mfEncoder) feedLocked() {
	if e.pending == 0 {
		return
	}
	if e.pendingKey {
		e.setCodec(&codecForceKeyFrame, vtUI4, 1)
	}
	err := check("ProcessInput", vcall(e.mft, mftProcessInput, 0, uintptr(e.pending), 0))
	e.pending.release()
	e.pending, e.pendingKey = 0, false
	if err != nil {
		e.lastErr = err
		return
	}
	e.inputs++
	e.need = max(e.need-1, 0)
}

// outputLocked 取出一个编码结果，返回是否可能还有更多。
func (e *mfEncoder) outputLocked() bool {
	var s com
	if !e.provides {
		var err error
		if s, err = emptySample(e.outSize); err != nil {
			e.lastErr = err
			return false
		}
	}
	db := mftOutputDataBuffer{Sample: s}
	var status uint32
	r := vcall(e.mft, mftProcessOutput, 0, 1, uintptr(unsafe.Pointer(&db)), uintptr(unsafe.Pointer(&status)))
	db.Events.release()
	switch {
	case uint32(r) == mfETransformStreamChange:
		s.release()
		var t com
		if check("GetOutputAvailableType", vcall(e.mft, mftGetOutputAvailableType, 0, 0, uintptr(unsafe.Pointer(&t)))) == nil {
			vcall(e.mft, mftSetOutputType, 0, uintptr(t), 0)
			t.release()
		}
		e.seqHeader = nil
		return true
	case uint32(r) == mfETransformNeedMoreInput:
		s.release()
		return false
	case int32(r) < 0:
		s.release()
		e.lastErr = &hrError{"ProcessOutput", uint32(r)}
		return false
	}
	data := sampleBytes(db.Sample)
	db.Sample.release()
	if len(data) > 0 {
		e.emitLocked(data)
	}
	return true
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

// emitLocked 输出 Annex B：关键帧前缺少 SPS / PPS 时，从输出类型的序列头补上。
func (e *mfEncoder) emitLocked(data []byte) {
	e.outputs++
	key := isKeyframe(data)
	if key && !slices.Contains(nalTypes(data), nalSPS) {
		if e.seqHeader == nil {
			e.seqHeader = e.sequenceHeader()
		}
		data = append(slices.Clone(e.seqHeader), data...)
	}
	e.out(Sample{Data: data, Keyframe: key})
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
		if check("GetEvent", vcall(e.events, 3, 0, uintptr(unsafe.Pointer(&ev)))) != nil {
			return
		}
		var typ uint32
		vcall(ev, 33, uintptr(unsafe.Pointer(&typ)))
		ev.release()
		e.mu.Lock()
		if e.closed {
			e.mu.Unlock()
			return
		}
		switch typ {
		case meTransformNeedInput:
			e.need++
			e.feedLocked()
		case meTransformHaveOutput:
			e.outputLocked()
		}
		e.mu.Unlock()
	}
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
	s := fmt.Sprintf("%s (%s, %s) %dx%d inputs=%d outputs=%d", e.info.Name, kind, mode, e.w, e.h, e.inputs, e.outputs)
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
	e.mu.Unlock()
	// 关闭 MFT 让阻塞的 GetEvent 返回。
	vcall(e.info.act, 34)
	select {
	case <-e.done:
	case <-time.After(encoderShutdownWait):
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.release()
}

func (e *mfEncoder) release() {
	releaseAll(&e.pending, &e.events, &e.codec, &e.mft, &e.info.act)
}
