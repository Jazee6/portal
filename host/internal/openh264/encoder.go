//go:build darwin || linux || windows

package openh264

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

// Lib 是加载好的 OpenH264。
type Lib struct {
	create, destroy uintptr
}

func open(path string) (*Lib, error) {
	h, err := dlopen(path)
	if err != nil {
		return nil, fmt.Errorf("openh264: load %s: %w", path, err)
	}
	l := &Lib{}
	var version uintptr
	for name, p := range map[string]*uintptr{"WelsCreateSVCEncoder": &l.create, "WelsDestroySVCEncoder": &l.destroy, "WelsGetCodecVersionEx": &version} {
		if *p, err = dlsym(h, name); err != nil {
			dlclose(h)
			return nil, fmt.Errorf("openh264: %s: %w", name, err)
		}
	}
	// 结构体布局按 2.7 写死，版本不符时不用（哈希已经限定了文件，这里防的是测试或手动替换）。
	v := new(codecVersion)
	purego.SyscallN(version, uintptr(unsafe.Pointer(v)))
	if v.Major != 2 || v.Minor != 7 {
		dlclose(h)
		return nil, fmt.Errorf("openh264: version %d.%d.%d, want %s", v.Major, v.Minor, v.Revision, Version)
	}
	return l, nil
}

// Config 是编码器的设置。
type Config struct {
	Width, Height int
	// BitRate 是目标码率（bit/s），FPS 是帧率上限。
	BitRate, FPS int
	// Threads 是编码线程数（每个线程编一个 slice），0 表示按 CPU 核数，最多 4。
	Threads int
}

// Frame 是编码后的一帧。
type Frame struct {
	// Data 是 Annex B，关键帧前带 SPS / PPS。
	Data     []byte
	Keyframe bool
	// Skipped：编码器为守住码率丢掉了这一帧，Data 为空。
	Skipped bool
}

// Encoder 是一个 H.264 Constrained Baseline 编码器（屏幕内容、实时）。各方法不能并发调用。
type Encoder struct {
	lib  *Lib
	enc  uintptr // ISVCEncoder*
	vtbl uintptr
	w, h int
	pic  *sourcePicture
	info *frameBSInfo
	pin  runtime.Pinner

	closeOnce sync.Once
}

// NewEncoder 创建编码器。宽高必须是偶数。
func (l *Lib) NewEncoder(c Config) (*Encoder, error) {
	if c.Width <= 0 || c.Height <= 0 || c.Width%2 != 0 || c.Height%2 != 0 {
		return nil, fmt.Errorf("openh264: invalid size %dx%d", c.Width, c.Height)
	}
	var enc uintptr
	if r, _, _ := purego.SyscallN(l.create, uintptr(unsafe.Pointer(&enc))); r != 0 || enc == 0 {
		return nil, fmt.Errorf("openh264: WelsCreateSVCEncoder: %d", int32(r))
	}
	e := &Encoder{lib: l, enc: enc, vtbl: *(*uintptr)(cPtr(enc)), w: c.Width, h: c.Height, pic: new(sourcePicture), info: new(frameBSInfo)}
	// 默认的日志级别会往 stderr 写警告，终端被 TUI 占用。
	quiet := new(int32) // WELS_LOG_QUIET
	e.call(vSetOption, optionTraceLevel, uintptr(unsafe.Pointer(quiet)))

	p := new(encParamExt)
	if r := e.call(vGetDefaultParams, uintptr(unsafe.Pointer(p))); r != 0 {
		e.destroy()
		return nil, fmt.Errorf("openh264: GetDefaultParams: %d", r)
	}
	threads := c.Threads
	if threads <= 0 {
		threads = min(runtime.NumCPU(), 4)
	}
	fps := float32(max(c.FPS, 1))
	p.UsageType = screenContentRealTime
	p.PicWidth, p.PicHeight = int32(c.Width), int32(c.Height)
	p.TargetBitrate = int32(c.BitRate)
	p.MaxBitrate = int32(c.BitRate)
	p.RCMode = rcBitrateMode
	p.MaxFrameRate = fps
	p.TemporalLayerNum = 1
	p.SpatialLayerNum = 1
	p.ComplexityMode = lowComplexity
	p.IntraPeriod = 0 // 只在请求时出关键帧
	p.NumRefFrame = 1
	p.SpsPpsIDStrategy = constantID
	p.EntropyCodingModeFlag = 0 // CAVLC（Baseline）
	p.EnableFrameSkip = true
	p.MultipleThreadIdc = uint16(threads)
	p.EnableDenoise = false
	p.EnableBackgroundDetection = true
	p.EnableAdaptiveQuant = true
	p.EnableSceneChangeDetect = false // 场景切换不自动出 IDR，关键帧由调用方请求
	l0 := &p.SpatialLayers[0]
	l0.VideoWidth, l0.VideoHeight = int32(c.Width), int32(c.Height)
	l0.FrameRate = fps
	l0.SpatialBitrate, l0.MaxSpatialBitrate = int32(c.BitRate), int32(c.BitRate)
	l0.ProfileIdc = proBaseline
	l0.SliceArgument.SliceMode = smSingleSlice
	if threads > 1 {
		l0.SliceArgument.SliceMode = smFixedSlcNum
		l0.SliceArgument.SliceNum = uint32(threads)
	}
	// 与其他平台一样标记为 BT.709 有限范围。
	l0.VideoSignalTypePresent = true
	l0.VideoFormat = 5 // undef
	l0.FullRange = false
	l0.ColorDescriptionPresent = true
	l0.ColorPrimaries, l0.TransferCharacteristics, l0.ColorMatrix = 1, 1, 1
	if r := e.call(vInitializeExt, uintptr(unsafe.Pointer(p))); r != 0 {
		e.destroy()
		return nil, fmt.Errorf("openh264: InitializeExt: %d", r)
	}
	runtime.KeepAlive(p)
	runtime.KeepAlive(quiet)
	return e, nil
}

// call 调用 vtable 中的第 i 个函数，第一个参数是编码器本身。
// uintptrescapes 让调用方当场转成 uintptr 的指针所指对象留在堆上，调用期间不随栈搬移。
//
//go:uintptrescapes
func (e *Encoder) call(i int, args ...uintptr) int32 {
	fn := *(*uintptr)(cPtr(e.vtbl + uintptr(i)*unsafe.Sizeof(uintptr(0))))
	r, _, _ := purego.SyscallN(fn, append([]uintptr{e.enc}, args...)...)
	return int32(r)
}

// Encode 编码一帧 I420：y 的行距为 strideY，u、v 的行距为 strideUV。ms 是时间戳（毫秒，递增），用于码率控制。
func (e *Encoder) Encode(y, u, v []byte, strideY, strideUV int, ms int64) (Frame, error) {
	if e.enc == 0 {
		return Frame{}, errors.New("openh264: encoder closed")
	}
	// 行距小于宽度（包括负数）时下面的长度检查不能保证编码器只读切片内的内存。
	if strideY < e.w || strideUV < e.w/2 {
		return Frame{}, fmt.Errorf("openh264: stride %d/%d too small for width %d", strideY, strideUV, e.w)
	}
	if len(y) < strideY*(e.h-1)+e.w || len(u) < strideUV*(e.h/2-1)+e.w/2 || len(v) < strideUV*(e.h/2-1)+e.w/2 {
		return Frame{}, errors.New("openh264: plane too small")
	}
	*e.pic = sourcePicture{ColorFormat: videoFormatI420, PicWidth: int32(e.w), PicHeight: int32(e.h), TimeStamp: ms}
	e.pic.Stride = [4]int32{int32(strideY), int32(strideUV), int32(strideUV), 0}
	e.pic.Data = [4]unsafe.Pointer{unsafe.Pointer(&y[0]), unsafe.Pointer(&u[0]), unsafe.Pointer(&v[0]), nil}
	e.pin.Pin(&y[0])
	e.pin.Pin(&u[0])
	e.pin.Pin(&v[0])
	e.pin.Pin(e.pic)
	e.pin.Pin(e.info)
	r := e.call(vEncodeFrame, uintptr(unsafe.Pointer(e.pic)), uintptr(unsafe.Pointer(e.info)))
	e.pin.Unpin()
	e.pic.Data = [4]unsafe.Pointer{}
	if r != 0 {
		return Frame{}, fmt.Errorf("openh264: EncodeFrame: %d", r)
	}
	switch e.info.FrameType {
	case frameTypeSkip:
		return Frame{Skipped: true}, nil
	case frameTypeInvalid:
		return Frame{}, errors.New("openh264: EncodeFrame: invalid frame")
	}
	out := make([]byte, 0, max(e.info.FrameSizeInBytes, 0))
	for i := range int(min(max(e.info.LayerNum, 0), maxLayersOfFrame)) {
		l := &e.info.LayerInfo[i]
		if l.NalCount <= 0 || l.BsBuf == 0 || l.NalLengthInByte == 0 {
			continue
		}
		size := 0
		for _, n := range unsafe.Slice((*int32)(cPtr(l.NalLengthInByte)), l.NalCount) {
			if n < 0 {
				return Frame{}, fmt.Errorf("openh264: EncodeFrame: NAL length %d", n)
			}
			size += int(n)
		}
		out = append(out, unsafe.Slice((*byte)(cPtr(l.BsBuf)), size)...)
	}
	return Frame{Data: out, Keyframe: e.info.FrameType == frameTypeIDR}, nil
}

// ForceKeyframe 让下一帧编成 IDR。
func (e *Encoder) ForceKeyframe() {
	if e.enc != 0 {
		// ForceIntraFrame(bool bIDR, int iLayerId = -1)：C++ 的默认参数要显式传，-1 表示所有层。
		e.call(vForceIntraFrame, 1, ^uintptr(0))
	}
}

// SetRate 修改目标码率（bit/s）与帧率，不中断码流。
func (e *Encoder) SetRate(bitRate, fps int) error {
	if e.enc == 0 {
		return errors.New("openh264: encoder closed")
	}
	// 先放开上限再改目标：目标高于上限时会被截断。
	maxRate := &bitrateInfo{Layer: spatialLayerAll, Bitrate: int32(bitRate)}
	rate := &bitrateInfo{Layer: spatialLayerAll, Bitrate: int32(bitRate)}
	f := new(float32)
	*f = float32(max(fps, 1))
	r1 := e.call(vSetOption, optionMaxBitrate, uintptr(unsafe.Pointer(maxRate)))
	r2 := e.call(vSetOption, optionBitrate, uintptr(unsafe.Pointer(rate)))
	r3 := e.call(vSetOption, optionFrameRate, uintptr(unsafe.Pointer(f)))
	runtime.KeepAlive(maxRate)
	runtime.KeepAlive(rate)
	runtime.KeepAlive(f)
	if r1 != 0 || r2 != 0 || r3 != 0 {
		return fmt.Errorf("openh264: SetOption: %d %d %d", r1, r2, r3)
	}
	return nil
}

// Close 释放编码器。
func (e *Encoder) Close() { e.closeOnce.Do(e.destroy) }

func (e *Encoder) destroy() {
	if e.enc == 0 {
		return
	}
	e.call(vUninitialize)
	purego.SyscallN(e.lib.destroy, e.enc)
	e.enc = 0
}

// cPtr 把编码器内存的地址转成指针（不是 Go 的内存，GC 不管）。
func cPtr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }
