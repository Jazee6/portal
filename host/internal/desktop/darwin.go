//go:build darwin

package desktop

import (
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// macOS：ScreenCaptureKit 采集（420v 像素缓冲）→ VideoToolbox H.264 硬件编码，全部经 purego 调用，不依赖 cgo。

const (
	pixelFormat420v  = 0x34323076 // kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange
	codecH264        = 0x61766331 // kCMVideoCodecType_H264 'avc1'
	cmTimeValid      = 1
	scOutputScreen   = 0 // SCStreamOutputTypeScreen
	scStatusComplete = 0 // SCFrameStatusComplete
)

// cmTime 对应 CMTime。
type cmTime struct {
	Value     int64
	Timescale int32
	Flags     uint32
	Epoch     int64
}

var (
	macOnce sync.Once
	macErr  error

	// CoreGraphics
	cgPreflightScreenCaptureAccess func() bool
	cgRequestScreenCaptureAccess   func() bool
	cgGetActiveDisplayList         func(max uint32, ids *uint32, count *uint32) int32
	cgMainDisplayID                func() uint32
	cgDisplayCopyDisplayMode       func(id uint32) uintptr
	cgDisplayModeGetPixelWidth     func(mode uintptr) uintptr
	cgDisplayModeGetRefreshRate    func(mode uintptr) float64
	cgDisplayModeGetPixelHeight    func(mode uintptr) uintptr
	cgDisplayModeRelease           func(mode uintptr)

	// CoreFoundation
	cfRelease              func(uintptr)
	cfArrayGetCount        func(uintptr) int
	cfArrayGetValueAtIndex func(uintptr, int) uintptr
	cfDictionaryGetValue   func(dict, key uintptr) uintptr
	cfBooleanGetValue      func(uintptr) bool
	kCFBooleanTrue         uintptr
	kCFBooleanFalse        uintptr

	// CoreMedia / CoreVideo
	cmSampleBufferGetSampleAttachmentsArray            func(sb uintptr, create bool) uintptr
	cmSampleBufferGetImageBuffer                       func(sb uintptr) uintptr
	cmSampleBufferGetDataBuffer                        func(sb uintptr) uintptr
	cmSampleBufferGetFormatDescription                 func(sb uintptr) uintptr
	cmBlockBufferGetDataLength                         func(bb uintptr) uintptr
	cmBlockBufferCopyDataBytes                         func(bb, offset, length uintptr, dst unsafe.Pointer) int32
	cmVideoFormatDescriptionGetH264ParameterSetAtIndex func(fd, index uintptr, ptr *uintptr, size *uintptr, count *uintptr, nalHeaderLen *int32) int32
	cvPixelBufferRetain                                func(uintptr) uintptr
	cvPixelBufferRelease                               func(uintptr)
	cvPixelBufferLockBaseAddress                       func(pb uintptr, flags uint64) int32
	cvPixelBufferUnlockBaseAddress                     func(pb uintptr, flags uint64) int32
	cvPixelBufferGetWidth                              func(pb uintptr) uintptr
	cvPixelBufferGetHeight                             func(pb uintptr) uintptr
	cvPixelBufferGetBaseAddressOfPlane                 func(pb, plane uintptr) uintptr
	cvPixelBufferGetBytesPerRowOfPlane                 func(pb, plane uintptr) uintptr
	kCMSampleAttachmentKeyNotSync                      uintptr

	// VideoToolbox
	vtCompressionSessionCreate      func(alloc uintptr, w, h int32, codec uint32, spec, srcAttrs, dataAlloc, cb, refcon uintptr, out *uintptr) int32
	vtSessionSetProperty            func(session, key, value uintptr) int32
	vtCompressionSessionPrepare     func(session uintptr) int32
	vtCompressionSessionEncodeFrame func(session, pixelBuffer uintptr, pts, duration cmTime, props, refcon uintptr, flags unsafe.Pointer) int32
	vtCompressionSessionInvalidate  func(session uintptr)
	vtKeys                          map[string]uintptr

	// ScreenCaptureKit / libdispatch / objc
	scFrameInfoStatus   uintptr
	dispatchQueueCreate func(label string, attr uintptr) uintptr
	dispatchRelease     func(obj uintptr)
	autoreleasePoolPush func() uintptr
	autoreleasePoolPop  func(uintptr)
	msgSendCMTime       func(id objc.ID, sel objc.SEL, t cmTime)
	outputClass         objc.Class
	vtCallback          uintptr

	streamsMu sync.Mutex
	// byOutput 与 byRefcon 把回调映射回 Go 的 macStream。
	byOutput  = map[objc.ID]*macStream{}
	byRefcon  = map[uintptr]*macStream{}
	refconSeq uintptr
)

func framework(name string) (uintptr, error) {
	return purego.Dlopen("/System/Library/Frameworks/"+name+".framework/"+name, purego.RTLD_NOW|purego.RTLD_GLOBAL)
}

// symbolValue 读取导出的全局常量（如 CFStringRef）。
func symbolValue(lib uintptr, name string) (uintptr, error) {
	p, err := purego.Dlsym(lib, name)
	if err != nil {
		return 0, err
	}
	return *(*uintptr)(cPtr(p)), nil
}

func loadMac() error {
	macOnce.Do(func() { macErr = doLoadMac() })
	return macErr
}

func doLoadMac() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("desktop: %v", r)
		}
	}()
	libs := map[string]uintptr{}
	for _, n := range []string{"CoreFoundation", "CoreGraphics", "CoreMedia", "CoreVideo", "VideoToolbox", "ScreenCaptureKit"} {
		h, err := framework(n)
		if err != nil {
			return fmt.Errorf("desktop: load %s: %w", n, err)
		}
		libs[n] = h
	}
	sys, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return err
	}
	objcLib, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return err
	}
	reg := func(fptr any, lib uintptr, name string) { purego.RegisterLibFunc(fptr, lib, name) }

	cg := libs["CoreGraphics"]
	reg(&cgPreflightScreenCaptureAccess, cg, "CGPreflightScreenCaptureAccess")
	reg(&cgRequestScreenCaptureAccess, cg, "CGRequestScreenCaptureAccess")
	reg(&cgGetActiveDisplayList, cg, "CGGetActiveDisplayList")
	reg(&cgMainDisplayID, cg, "CGMainDisplayID")
	reg(&cgDisplayCopyDisplayMode, cg, "CGDisplayCopyDisplayMode")
	reg(&cgDisplayModeGetPixelWidth, cg, "CGDisplayModeGetPixelWidth")
	reg(&cgDisplayModeGetRefreshRate, cg, "CGDisplayModeGetRefreshRate")
	reg(&cgDisplayModeGetPixelHeight, cg, "CGDisplayModeGetPixelHeight")
	reg(&cgDisplayModeRelease, cg, "CGDisplayModeRelease")

	cf := libs["CoreFoundation"]
	reg(&cfRelease, cf, "CFRelease")
	reg(&cfArrayGetCount, cf, "CFArrayGetCount")
	reg(&cfArrayGetValueAtIndex, cf, "CFArrayGetValueAtIndex")
	reg(&cfDictionaryGetValue, cf, "CFDictionaryGetValue")
	reg(&cfBooleanGetValue, cf, "CFBooleanGetValue")
	if kCFBooleanTrue, err = symbolValue(cf, "kCFBooleanTrue"); err != nil {
		return err
	}
	if kCFBooleanFalse, err = symbolValue(cf, "kCFBooleanFalse"); err != nil {
		return err
	}

	cm := libs["CoreMedia"]
	reg(&cmSampleBufferGetSampleAttachmentsArray, cm, "CMSampleBufferGetSampleAttachmentsArray")
	reg(&cmSampleBufferGetImageBuffer, cm, "CMSampleBufferGetImageBuffer")
	reg(&cmSampleBufferGetDataBuffer, cm, "CMSampleBufferGetDataBuffer")
	reg(&cmSampleBufferGetFormatDescription, cm, "CMSampleBufferGetFormatDescription")
	reg(&cmBlockBufferGetDataLength, cm, "CMBlockBufferGetDataLength")
	reg(&cmBlockBufferCopyDataBytes, cm, "CMBlockBufferCopyDataBytes")
	reg(&cmVideoFormatDescriptionGetH264ParameterSetAtIndex, cm, "CMVideoFormatDescriptionGetH264ParameterSetAtIndex")
	if kCMSampleAttachmentKeyNotSync, err = symbolValue(cm, "kCMSampleAttachmentKey_NotSync"); err != nil {
		return err
	}
	cv := libs["CoreVideo"]
	reg(&cvPixelBufferRetain, cv, "CVPixelBufferRetain")
	reg(&cvPixelBufferRelease, cv, "CVPixelBufferRelease")
	reg(&cvPixelBufferLockBaseAddress, cv, "CVPixelBufferLockBaseAddress")
	reg(&cvPixelBufferUnlockBaseAddress, cv, "CVPixelBufferUnlockBaseAddress")
	reg(&cvPixelBufferGetWidth, cv, "CVPixelBufferGetWidth")
	reg(&cvPixelBufferGetHeight, cv, "CVPixelBufferGetHeight")
	reg(&cvPixelBufferGetBaseAddressOfPlane, cv, "CVPixelBufferGetBaseAddressOfPlane")
	reg(&cvPixelBufferGetBytesPerRowOfPlane, cv, "CVPixelBufferGetBytesPerRowOfPlane")

	vt := libs["VideoToolbox"]
	reg(&vtCompressionSessionCreate, vt, "VTCompressionSessionCreate")
	reg(&vtSessionSetProperty, vt, "VTSessionSetProperty")
	reg(&vtCompressionSessionPrepare, vt, "VTCompressionSessionPrepareToEncodeFrames")
	reg(&vtCompressionSessionEncodeFrame, vt, "VTCompressionSessionEncodeFrame")
	reg(&vtCompressionSessionInvalidate, vt, "VTCompressionSessionInvalidate")
	vtKeys = map[string]uintptr{}
	for _, k := range []string{
		"kVTCompressionPropertyKey_RealTime", "kVTCompressionPropertyKey_ProfileLevel",
		"kVTCompressionPropertyKey_AllowFrameReordering", "kVTCompressionPropertyKey_MaxKeyFrameIntervalDuration",
		"kVTCompressionPropertyKey_AverageBitRate", "kVTCompressionPropertyKey_ExpectedFrameRate",
		"kVTCompressionPropertyKey_DataRateLimits",
		"kVTEncodeFrameOptionKey_ForceKeyFrame", "kVTVideoEncoderSpecification_EnableLowLatencyRateControl",
		"kVTProfileLevel_H264_Baseline_AutoLevel",
	} {
		v, err := symbolValue(vt, k)
		if err != nil {
			return err
		}
		vtKeys[k] = v
	}
	// Constrained Baseline 从 macOS 12 起才有。
	if v, err := symbolValue(vt, "kVTProfileLevel_H264_ConstrainedBaseline_AutoLevel"); err == nil {
		vtKeys["profile"] = v
	} else {
		vtKeys["profile"] = vtKeys["kVTProfileLevel_H264_Baseline_AutoLevel"]
	}

	if scFrameInfoStatus, err = symbolValue(libs["ScreenCaptureKit"], "SCStreamFrameInfoStatus"); err != nil {
		return err
	}
	reg(&dispatchQueueCreate, sys, "dispatch_queue_create")
	reg(&dispatchRelease, sys, "dispatch_release")
	reg(&autoreleasePoolPush, objcLib, "objc_autoreleasePoolPush")
	reg(&autoreleasePoolPop, objcLib, "objc_autoreleasePoolPop")
	reg(&msgSendCMTime, objcLib, "objc_msgSend")

	// 没有任何已加载的镜像引用 SCStreamOutput 时运行时里查不到这个协议；ScreenCaptureKit 只按方法名回调，不要求声明。
	var protos []*objc.Protocol
	if p := objc.GetProtocol("SCStreamOutput"); p != nil {
		protos = append(protos, p)
	}
	outputClass, err = objc.RegisterClass("PortalStreamOutput", objc.GetClass("NSObject"), protos, nil, []objc.MethodDef{{
		Cmd: objc.RegisterName("stream:didOutputSampleBuffer:ofType:"),
		Fn:  onCapturedFrame,
	}, {
		Cmd: objc.RegisterName("stream:didStopWithError:"),
		Fn:  onStreamStopped,
	}})
	if err != nil {
		return err
	}
	vtCallback = purego.NewCallback(onEncodedFrame)
	return nil
}

// withPool 在固定的系统线程上、在 autorelease pool 中运行 fn。
func withPool(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := autoreleasePoolPush()
	defer autoreleasePoolPop(pool)
	fn()
}

// cPtr 把 C 返回的地址转为 unsafe.Pointer（地址不由 Go 管理，不受 GC 移动影响）。
func cPtr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

func sel(name string) objc.SEL { return objc.RegisterName(name) }

func class(name string) objc.ID { return objc.ID(objc.GetClass(name)) }

func nsNumberInt(v int) objc.ID { return class("NSNumber").Send(sel("numberWithLongLong:"), int64(v)) }

// ===== Source =====

type macSource struct{}

// NewSource 返回本机的 Desktop 实现。没有屏幕录制权限时返回 ErrScreenPermission（并触发系统授权提示）。
func NewSource() (Source, error) {
	if err := loadMac(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	if !cgPreflightScreenCaptureAccess() {
		cgRequestScreenCaptureAccess()
		return nil, ErrScreenPermission
	}
	if softForced {
		prefetchSoft()
	}
	return macSource{}, nil
}

func (macSource) Displays() ([]Display, error) {
	var ids [16]uint32
	var n uint32
	if cgGetActiveDisplayList(uint32(len(ids)), &ids[0], &n) != 0 {
		return nil, errors.New("desktop: CGGetActiveDisplayList failed")
	}
	main := cgMainDisplayID()
	out := make([]Display, 0, n)
	for i, id := range ids[:n] {
		w, h := pixelSize(id)
		out = append(out, Display{ID: fmt.Sprint(id), Name: fmt.Sprintf("Display %d", i+1), Width: w, Height: h, Primary: id == main})
	}
	return out, nil
}

func pixelSize(id uint32) (int, int) {
	mode := cgDisplayCopyDisplayMode(id)
	if mode == 0 {
		return 0, 0
	}
	defer cgDisplayModeRelease(mode)
	return int(cgDisplayModeGetPixelWidth(mode)), int(cgDisplayModeGetPixelHeight(mode))
}

type macStream struct {
	out    func(Sample)
	refcon uintptr
	start  time.Time

	// wantRate、wantFPS 是 SetRate 要求的码率与帧率，由编码路径取用。
	wantRate atomic.Int64
	wantFPS  atomic.Int32
	// fpsCap 是帧率上限（StreamConfig.FPS，已按显示器刷新率截过）；lowDelay：码率控制的缓冲约为一帧（DataRateLimits）。
	// 约 0.5 秒（BufferHalfSecond）不设：DataRateLimits 在低延迟码率控制下设置成功却没有效果（见 roadmap），设了也是假的，
	// 所以 macOS 上沿用编码器的默认缓冲。
	fpsCap   int
	lowDelay bool
	// hevc：编 HEVC（StreamConfig.Codec 为 CodecHEVC 或 CodecHEVC10，见 hevc_darwin.go）；
	// hdr：HEVC Main10、BT.2020 PQ（CodecHEVC10，见 hdr_darwin.go），否则是 Main（8 bit，420v 采集）。
	hevc, hdr bool

	mu      sync.Mutex
	session uintptr
	// soft 是 OpenH264 编码（见 soft.go）：PORTAL_OPENH264=1，或 VideoToolbox 打不开 H.264 时代替 session，同步编码。
	soft     *softEncoder
	last     uintptr // 最近一帧的 CVPixelBuffer（已 retain），画面静止时用来补关键帧
	forceKey bool
	closed   bool
	// rate 是编码器当前的码率；limitFPS 是 DataRateLimits 当前按的帧率（lowDelay 时）；lastEncode 是上次提交编码的时间。
	rate       int
	limitFPS   int
	lastEncode time.Time
	// dirty：last 还没编码（帧率限制时延后）；trailing：已安排延后编码。
	dirty, trailing bool
	// lastCaptured 是 last 的采集时刻；lastPTS 是最近提交的帧的 PTS（相对 start），严格递增。
	lastCaptured time.Time
	lastPTS      time.Duration
	// submitted 按 PTS 记下交给编码器的时刻（在编码回调里取回，用 tmu 保护：回调不拿 mu）。
	tmu       sync.Mutex
	submitted map[time.Duration]time.Time

	// refine 安排静止补清（见 refine.go）。
	refine *refiner

	scStream objc.ID
	output   objc.ID
	// cursor 轮询光标并推送；为 nil 时光标由 showsCursor 画进画面。
	cursor *cursorWatch

	// fail 是 StreamConfig.Fail：VideoToolbox 运行中出错，或系统停掉了采集（见 onStreamStopped）时调用一次。
	fail     func(error)
	failOnce sync.Once
	stopping atomic.Bool
	// keyPTS 是在途的强制关键帧的 PTS（-1 表示没有）：编码失败或被丢掉时重新请求，不让新观看者一直等。
	keyPTS atomic.Int64
	// keyRetry 是上次重新请求关键帧的时刻（UnixNano）：码率很紧时编码器可能一再丢掉大的关键帧，限制重试频率，不让每帧都强制关键帧。
	keyRetry atomic.Int64
}

// keyRetryGap 是重新请求丢失的关键帧的最小间隔。
const keyRetryGap = 500 * time.Millisecond

// failed 报告运行中的编码错误或采集中断。异步调用 fail：可能在持有 mu 时调用，而 Hub 持有自己的锁时也会调用 Stream 的方法。
func (s *macStream) failed(err error) {
	if s.fail == nil || s.stopping.Load() {
		return
	}
	s.failOnce.Do(func() { go s.fail(err) })
}

// Open 编码 H.264、HEVC Main，或 HDR 时编码 HEVC Main10：macOS 没有 AV1 编码器，macSource 不实现 AV1Source，cfg.Codec 不会是 CodecAV1。
func (macSource) Open(displayID string, cfg StreamConfig, out func(Sample)) (Stream, error) {
	var id uint32
	if _, err := fmt.Sscan(displayID, &id); err != nil {
		return nil, fmt.Errorf("desktop: bad display %q", displayID)
	}
	pw, ph := pixelSize(id)
	w, h, rate := encodeSize(cfg.Quality, cfg.HighBitRate, pw, ph)
	if w == 0 || h == 0 {
		return nil, fmt.Errorf("desktop: display %q not found", displayID)
	}
	hevc, hdr := cfg.Codec.hevc(), cfg.Codec == CodecHEVC10
	if hevc {
		if err := loadHEVC(); err != nil {
			return nil, err
		}
	}
	if hdr {
		if err := loadHDR(); err != nil {
			return nil, err
		}
	}
	display, err := findSCDisplay(id)
	if err != nil {
		return nil, captureError(err)
	}
	// 编码器打不开时也要释放（SCContentFilter 自己 retain 了显示器）。
	defer withPool(func() { display.Send(sel("release")) })
	s := &macStream{out: out, start: time.Now(), forceKey: true, cursor: watchCursor(id, cfg.Cursor),
		fpsCap: refreshCap(cmp.Or(cfg.FPS, maxFPS), refreshRate(id)), lowDelay: cfg.Buffer == BufferOneFrame, hevc: hevc, hdr: hdr}
	s.wantFPS.Store(int32(s.fpsCap))
	s.fail = cfg.Fail
	s.keyPTS.Store(-1)
	s.refine = newRefiner(displayID, rate, s.fpsCap, s.lowDelay, s.refineTick)
	streamsMu.Lock()
	refconSeq++
	s.refcon = refconSeq
	byRefcon[s.refcon] = s
	streamsMu.Unlock()
	switch {
	case !hevc && softForced && softAllowed():
		w, h, err = s.createSoft(w, h, rate)
	default:
		if err = s.createEncoder(w, h, rate); err != nil && !hevc && softAllowed() {
			// VideoToolbox 打不开 H.264（如某些虚拟机）：改用 OpenH264。
			w, h, err = s.createSoft(w, h, rate)
		}
	}
	if err != nil {
		s.unregister()
		return nil, err
	}
	if err := s.startCapture(display, w, h); err != nil {
		s.cursor = nil
		s.Close()
		return nil, captureError(err)
	}
	if s.cursor != nil {
		s.cursor.run()
	}
	return s, nil
}

// findSCDisplay 经 SCShareableContent 取得 SCDisplay（已 retain）。
func findSCDisplay(id uint32) (objc.ID, error) {
	type result struct {
		display objc.ID
		err     error
	}
	done := make(chan result, 1)
	// abandoned：等待已超时，之后到的回调不再 retain（没有人会 release）。
	var mu sync.Mutex
	abandoned := false
	block := objc.NewBlock(func(_ objc.Block, content objc.ID, nsErr objc.ID) {
		mu.Lock()
		defer mu.Unlock()
		if abandoned {
			return
		}
		if content == 0 {
			done <- result{err: fmt.Errorf("desktop: SCShareableContent: %s", describe(nsErr))}
			return
		}
		displays := content.Send(sel("displays"))
		n := int(displays.Send(sel("count")))
		for i := range n {
			d := displays.Send(sel("objectAtIndex:"), uintptr(i))
			if uint32(d.Send(sel("displayID"))) == id {
				d.Send(sel("retain"))
				done <- result{display: d}
				return
			}
		}
		done <- result{err: fmt.Errorf("desktop: display %d not shareable", id)}
	})
	defer block.Release()
	withPool(func() {
		class("SCShareableContent").Send(sel("getShareableContentWithCompletionHandler:"), block)
	})
	select {
	case r := <-done:
		return r.display, r.err
	case <-time.After(10 * time.Second):
		mu.Lock()
		abandoned = true
		mu.Unlock()
		// 回调恰好在超时与加锁之间送达：释放它 retain 的显示器。
		select {
		case r := <-done:
			if r.display != 0 {
				withPool(func() { r.display.Send(sel("release")) })
			}
		default:
		}
		return 0, errors.New("desktop: SCShareableContent timed out")
	}
}

func describe(nsErr objc.ID) string {
	if nsErr == 0 {
		return "unknown error"
	}
	desc := nsErr.Send(sel("localizedDescription"))
	return goString(desc)
}

func goString(ns objc.ID) string {
	if ns == 0 {
		return ""
	}
	p := ns.Send(sel("UTF8String"))
	if p == 0 {
		return ""
	}
	var b []byte
	for i := uintptr(0); ; i++ {
		c := *(*byte)(cPtr(uintptr(p) + i))
		if c == 0 {
			break
		}
		b = append(b, c)
	}
	return string(b)
}

func (s *macStream) createEncoder(w, h, bitRate int) error {
	var err error
	withPool(func() {
		spec := class("NSDictionary").Send(sel("dictionaryWithObject:forKey:"), objc.ID(kCFBooleanTrue), objc.ID(vtKeys["kVTVideoEncoderSpecification_EnableLowLatencyRateControl"]))
		codec, profile := uint32(codecH264), vtKeys["profile"]
		if s.hevc {
			spec, codec, profile = hevcEncoderSpec(), codecHEVC, hevcKeys["kVTProfileLevel_HEVC_Main_AutoLevel"]
			if s.hdr {
				profile = hdrKeys["kVTProfileLevel_HEVC_Main10_AutoLevel"]
			}
		}
		var session uintptr
		if st := vtCompressionSessionCreate(0, int32(w), int32(h), codec, uintptr(spec), 0, 0, vtCallback, s.refcon, &session); st != 0 {
			err = fmt.Errorf("desktop: VTCompressionSessionCreate: %d", st)
			return
		}
		set := func(key string, v uintptr) { vtSessionSetProperty(session, vtKeys[key], v) }
		set("kVTCompressionPropertyKey_RealTime", kCFBooleanTrue)
		if st := vtSessionSetProperty(session, vtKeys["kVTCompressionPropertyKey_ProfileLevel"], profile); st != 0 && s.hevc {
			// 不接受 Main / Main10：这台机器编不了这种 HEVC。
			vtCompressionSessionInvalidate(session)
			cfRelease(session)
			err = fmt.Errorf("desktop: HEVC profile (Main10 %v): %d", s.hdr, st)
			return
		}
		if s.hdr {
			setHDRProperties(session)
		}
		set("kVTCompressionPropertyKey_AllowFrameReordering", kCFBooleanFalse)
		set("kVTCompressionPropertyKey_MaxKeyFrameIntervalDuration", uintptr(nsNumberInt(10)))
		set("kVTCompressionPropertyKey_AverageBitRate", uintptr(nsNumberInt(bitRate)))
		set("kVTCompressionPropertyKey_ExpectedFrameRate", uintptr(nsNumberInt(s.fpsCap)))
		if s.lowDelay {
			// 不支持时忽略（只是缓冲不变），不让打开失败。
			vtSessionSetProperty(session, vtKeys["kVTCompressionPropertyKey_DataRateLimits"], dataRateLimits(bitRate, s.fpsCap))
			s.limitFPS = s.fpsCap
		}
		// 硬件编码器常在这一步才真正分配：失败时打开失败（H.264 改用 OpenH264，HEVC 不当作支持）。
		if st := vtCompressionSessionPrepare(session); st != 0 {
			vtCompressionSessionInvalidate(session)
			cfRelease(session)
			err = fmt.Errorf("desktop: VTCompressionSessionPrepareToEncodeFrames: %d", st)
			return
		}
		s.session = session
		s.rate = bitRate
	})
	return err
}

func (s *macStream) startCapture(display objc.ID, w, h int) error {
	var err error
	withPool(func() {
		filter := class("SCContentFilter").Send(sel("alloc")).Send(sel("initWithDisplay:excludingWindows:"), display, class("NSArray").Send(sel("array")))
		defer filter.Send(sel("release"))
		cfg := class("SCStreamConfiguration").Send(sel("alloc")).Send(sel("init"))
		defer cfg.Send(sel("release"))
		cfg.Send(sel("setWidth:"), uintptr(w))
		cfg.Send(sel("setHeight:"), uintptr(h))
		cfg.Send(sel("setPixelFormat:"), uint32(pixelFormat420v))
		if s.hdr {
			configureHDRCapture(cfg)
		}
		cfg.Send(sel("setShowsCursor:"), s.cursor == nil)
		cfg.Send(sel("setQueueDepth:"), uintptr(5))
		msgSendCMTime(cfg, sel("setMinimumFrameInterval:"), cmTime{Value: 1, Timescale: int32(s.fpsCap), Flags: cmTimeValid})

		s.output = objc.ID(outputClass).Send(sel("alloc")).Send(sel("init"))
		streamsMu.Lock()
		byOutput[s.output] = s
		streamsMu.Unlock()
		// output 同时是 delegate（SCStream 不 retain 它，output 在 stream 之后释放）。
		s.scStream = class("SCStream").Send(sel("alloc")).Send(sel("initWithFilter:configuration:delegate:"), filter, cfg, s.output)
		queue := dispatchQueueCreate("com.vuiki.portal.capture\x00", 0)
		defer dispatchRelease(queue) // addStreamOutput 自己 retain 了队列
		var nsErr objc.ID
		ok := objc.Send[bool](s.scStream, sel("addStreamOutput:type:sampleHandlerQueue:error:"), s.output, uintptr(scOutputScreen), queue, unsafe.Pointer(&nsErr))
		if !ok {
			err = fmt.Errorf("desktop: addStreamOutput: %s", describe(nsErr))
		}
	})
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	block := objc.NewBlock(func(_ objc.Block, nsErr objc.ID) {
		if nsErr != 0 {
			done <- fmt.Errorf("desktop: startCapture: %s", describe(nsErr))
			return
		}
		done <- nil
	})
	defer block.Release()
	withPool(func() { s.scStream.Send(sel("startCaptureWithCompletionHandler:"), block) })
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		return errors.New("desktop: startCapture timed out")
	}
}

// onStreamStopped 是 SCStreamDelegate 的回调：系统停掉了采集（拔掉显示器、停止共享、撤销权限……），之后不会再有画面。
func onStreamStopped(self objc.ID, _ objc.SEL, _ objc.ID, nsErr objc.ID) {
	streamsMu.Lock()
	s := byOutput[self]
	streamsMu.Unlock()
	if s != nil {
		s.failed(captureError(fmt.Errorf("SCStream stopped: %s", describe(nsErr))))
	}
}

// onCapturedFrame 是 SCStreamOutput 的回调，在采集队列上调用。
func onCapturedFrame(self objc.ID, _ objc.SEL, _ objc.ID, sampleBuffer uintptr, typ int) {
	if typ != scOutputScreen {
		return
	}
	streamsMu.Lock()
	s := byOutput[self]
	streamsMu.Unlock()
	if s == nil || !frameComplete(sampleBuffer) {
		return
	}
	pb := cmSampleBufferGetImageBuffer(sampleBuffer)
	if pb == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	cvPixelBufferRetain(pb)
	if s.last != 0 {
		cvPixelBufferRelease(s.last)
	}
	s.last = pb
	s.lastCaptured = time.Now()
	s.dirty = true
	// 帧率限制：间隔不够时延后编码最新的一帧，画面停下时最后一帧也会发出去。
	gap := time.Second / time.Duration(max(s.wantFPS.Load(), 1))
	if wait := gap - time.Since(s.lastEncode); wait > 0 {
		if !s.trailing {
			s.trailing = true
			time.AfterFunc(wait, func() {
				withPool(func() {
					s.mu.Lock()
					defer s.mu.Unlock()
					s.trailing = false
					if s.dirty && s.last != 0 && !s.closed {
						s.encodeLocked(s.last, s.lastCaptured, false)
					}
				})
			})
		}
		return
	}
	s.encodeLocked(pb, s.lastCaptured, false)
}

// frameComplete 检查 SCStreamFrameInfoStatus：画面没有变化时 ScreenCaptureKit 也会回调（Idle），不需要编码。
func frameComplete(sb uintptr) bool {
	arr := cmSampleBufferGetSampleAttachmentsArray(sb, false)
	if arr == 0 || cfArrayGetCount(arr) == 0 {
		return false
	}
	num := objc.ID(cfDictionaryGetValue(cfArrayGetValueAtIndex(arr, 0), scFrameInfoStatus))
	return num != 0 && int(num.Send(sel("integerValue"))) == scStatusComplete
}

// SetRate 只记下要求，下一帧编码前生效。帧率不超过打开时的上限。
func (s *macStream) SetRate(bitRate, fps int) {
	s.wantRate.Store(int64(bitRate))
	s.wantFPS.Store(int32(min(fps, s.fpsCap)))
}

// refreshRate 返回显示器的刷新率（Hz），取不到时为 0。
func refreshRate(id uint32) float64 {
	mode := cgDisplayCopyDisplayMode(id)
	if mode == 0 {
		return 0
	}
	defer cgDisplayModeRelease(mode)
	return cgDisplayModeGetRefreshRate(mode)
}

// dataRateLimits 返回约一帧的硬上限：任意 1/fps 秒内不超过 bitRate/fps 比特（低延迟缓冲）。
func dataRateLimits(bitRate, fps int) uintptr {
	objs := [2]objc.ID{nsNumberInt(bitRate / 8 / fps), class("NSNumber").Send(sel("numberWithDouble:"), 1/float64(fps))}
	return uintptr(class("NSArray").Send(sel("arrayWithObjects:count:"), unsafe.Pointer(&objs[0]), uintptr(len(objs))))
}

// encodeLocked 提交一帧，captured 是这一帧的采集时刻（PTS 由它算出，经 sourceFrameRefCon 带到编码回调）。
// refine：这是静止补清帧（重新编码最近一帧）；否则是画面变化或关键帧，之前的补清作废。
func (s *macStream) encodeLocked(pb uintptr, captured time.Time, refine bool) {
	if r := int(s.wantRate.Load()); r > 0 && r != s.rate {
		s.rate = r
		if s.soft == nil {
			vtSessionSetProperty(s.session, vtKeys["kVTCompressionPropertyKey_AverageBitRate"], uintptr(nsNumberInt(r)))
		}
		s.limitFPS = 0
	}
	s.refine.setRate(s.rate, int(max(s.wantFPS.Load(), 1)))
	// 约一帧的缓冲按当前帧率算（码率降低时帧率也降）：按上限算的话，实际帧率较低时每帧最多只能用到一部分码率。
	if fps := int(max(s.wantFPS.Load(), 1)); s.lowDelay && fps != s.limitFPS && s.soft == nil {
		s.limitFPS = fps
		vtSessionSetProperty(s.session, vtKeys["kVTCompressionPropertyKey_DataRateLimits"], dataRateLimits(s.rate, fps))
	}
	now := time.Now()
	s.dirty = false
	if !refine {
		// 补清帧不占帧率间隔：画面一变化就能马上编码。
		s.lastEncode = now
	}
	d := captured.Sub(s.start)
	if d <= s.lastPTS {
		d = s.lastPTS + 1
	}
	s.lastPTS = d
	if s.soft != nil {
		s.encodeSoft(pb, d, now, refine)
		return
	}
	s.tmu.Lock()
	if s.submitted == nil {
		s.submitted = map[time.Duration]time.Time{}
	}
	if len(s.submitted) >= 64 {
		// 编码器丢掉的帧不会回调：清掉一秒以前的。
		for k := range s.submitted {
			if k < d-time.Second {
				delete(s.submitted, k)
			}
		}
	}
	s.submitted[d] = now
	s.tmu.Unlock()
	pts := cmTime{Value: int64(d), Timescale: 1_000_000_000, Flags: cmTimeValid}
	// 先记账再提交：编码回调在别的线程上，可能比这里先到。
	if refine {
		s.refine.refined(now)
	} else {
		s.refine.changed(now)
	}
	var props uintptr
	forced := s.forceKey
	if forced {
		s.forceKey = false
		s.keyPTS.Store(int64(d))
		props = uintptr(class("NSDictionary").Send(sel("dictionaryWithObject:forKey:"), objc.ID(kCFBooleanTrue), objc.ID(vtKeys["kVTEncodeFrameOptionKey_ForceKeyFrame"])))
	}
	if st := vtCompressionSessionEncodeFrame(s.session, pb, pts, cmTime{}, props, uintptr(d), nil); st != 0 {
		// 没有交出去：不会有回调。撤销记账，关键帧请求留到下一帧。
		s.tmu.Lock()
		delete(s.submitted, d)
		s.tmu.Unlock()
		if forced {
			s.forceKey = true
			s.keyPTS.CompareAndSwap(int64(d), -1)
		}
		s.refine.output(now, 0)
		s.failed(fmt.Errorf("desktop: VTCompressionSessionEncodeFrame: %d", st))
	}
}

// createSoft 改用 OpenH264：编码尺寸与帧率按软件编码的上限截断，返回截断后的尺寸（采集按它输出）。
func (s *macStream) createSoft(w, h, bitRate int) (int, int, error) {
	w, h = softSize(w, h)
	s.fpsCap = min(s.fpsCap, softMaxFPS)
	s.wantFPS.Store(int32(s.fpsCap))
	enc, err := newSoftEncoder(w, h, bitRate, s.fpsCap)
	if err != nil {
		return 0, 0, err
	}
	s.soft, s.rate = enc, bitRate
	return w, h, nil
}

// cvLockReadOnly 是 kCVPixelBufferLock_ReadOnly。
const cvLockReadOnly = 1

// encodeSoft 用 OpenH264 同步编码一帧（420v，即 NV12），持有 s.mu。pts 是相对 start 的时间戳。
func (s *macStream) encodeSoft(pb uintptr, pts time.Duration, now time.Time, refine bool) {
	s.soft.setRate(s.rate, int(max(s.wantFPS.Load(), 1)))
	if refine {
		s.refine.refined(now)
	} else {
		s.refine.changed(now)
	}
	key := s.forceKey
	s.forceKey = false
	smp, ok, err := s.softFrame(pb, key, s.start.Add(pts))
	if !ok {
		if err != nil {
			s.forceKey = s.forceKey || key
			if rateLog != nil {
				rateLog.Printf("openh264: %v", err)
			}
		}
		s.refine.output(time.Now(), 0)
		return
	}
	smp.Captured, smp.Submitted = s.start.Add(pts), now
	smp.Refine = s.refine.output(smp.Encoded, len(smp.Data))
	s.out(smp)
}

// softFrame 锁住像素缓冲，把两个平面交给 OpenH264。尺寸与编码器不符（采集刚改设置）时跳过这一帧。
func (s *macStream) softFrame(pb uintptr, key bool, captured time.Time) (Sample, bool, error) {
	w, h := s.soft.w, s.soft.h
	if int(cvPixelBufferGetWidth(pb)) != w || int(cvPixelBufferGetHeight(pb)) != h {
		return Sample{}, false, fmt.Errorf("frame is %dx%d, encoder is %dx%d", cvPixelBufferGetWidth(pb), cvPixelBufferGetHeight(pb), w, h)
	}
	if st := cvPixelBufferLockBaseAddress(pb, cvLockReadOnly); st != 0 {
		return Sample{}, false, fmt.Errorf("CVPixelBufferLockBaseAddress: %d", st)
	}
	defer cvPixelBufferUnlockBaseAddress(pb, cvLockReadOnly)
	ys, uvs := int(cvPixelBufferGetBytesPerRowOfPlane(pb, 0)), int(cvPixelBufferGetBytesPerRowOfPlane(pb, 1))
	yp, uvp := cvPixelBufferGetBaseAddressOfPlane(pb, 0), cvPixelBufferGetBaseAddressOfPlane(pb, 1)
	if yp == 0 || uvp == 0 || ys < w || uvs < w {
		return Sample{}, false, errors.New("bad NV12 planes")
	}
	y := unsafe.Slice((*byte)(cPtr(yp)), ys*h)
	uv := unsafe.Slice((*byte)(cPtr(uvp)), uvs*h/2)
	return s.soft.encodeNV12(y, ys, uv, uvs, key, captured)
}

// refineTick 在静止补清到时重新编码最近一帧（refiner 的 wake）。
func (s *macStream) refineTick() {
	withPool(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed || s.last == 0 || s.dirty {
			// dirty：新画面正等着按帧率编码，编码时会重新安排补清。
			return
		}
		now := time.Now()
		t, ok := s.refine.due(now)
		if !ok {
			return
		}
		if t.After(now) {
			s.refine.arm(now)
			return
		}
		s.encodeLocked(s.last, now, true)
	})
}

// vtEncodeInfoFrameDropped 是 kVTEncodeInfo_FrameDropped：编码器为了守住码率丢掉了这一帧。
const vtEncodeInfoFrameDropped = 1 << 1

// onEncodedFrame 是 VTCompressionOutputCallback。
func onEncodedFrame(refcon, frameRefcon uintptr, status int32, info uint32, sb uintptr) {
	streamsMu.Lock()
	s := byRefcon[refcon]
	streamsMu.Unlock()
	if s == nil {
		return
	}
	pts := time.Duration(frameRefcon)
	if status != 0 || sb == 0 {
		s.tmu.Lock()
		delete(s.submitted, pts)
		s.tmu.Unlock()
		if info&vtEncodeInfoFrameDropped != 0 && s.refine != nil {
			s.refine.output(time.Now(), 0)
		}
		// 丢掉或编坏的是强制关键帧：重新请求（不能在这里拿 mu，编码回调可能就在 EncodeFrame 里同步调用）。
		if s.keyPTS.CompareAndSwap(int64(pts), -1) {
			if now, last := time.Now().UnixNano(), s.keyRetry.Load(); now-last >= int64(keyRetryGap) && s.keyRetry.CompareAndSwap(last, now) {
				go s.Keyframe()
			}
		}
		if status != 0 {
			s.failed(fmt.Errorf("desktop: VideoToolbox encode: %d", status))
		}
		return
	}
	s.keyPTS.CompareAndSwap(int64(pts), -1)
	s.tmu.Lock()
	sub, ok := s.submitted[pts]
	delete(s.submitted, pts)
	s.tmu.Unlock()
	if smp, ok2 := annexB(sb, s.hevc); ok2 {
		smp.Encoded = time.Now()
		if s.refine != nil {
			smp.Refine = s.refine.output(smp.Encoded, len(smp.Data))
		}
		if ok {
			smp.Captured, smp.Submitted = s.start.Add(pts), sub
		}
		s.out(smp)
	}
}

// annexB 把 VideoToolbox 输出的 AVCC（4 字节长度前缀）转为 Annex B，关键帧前加 SPS / PPS（hevc 时为 VPS / SPS / PPS）。
func annexB(sb uintptr, hevc bool) (Sample, bool) {
	bb := cmSampleBufferGetDataBuffer(sb)
	if bb == 0 {
		return Sample{}, false
	}
	n := cmBlockBufferGetDataLength(bb)
	if n == 0 {
		return Sample{}, false
	}
	avcc := make([]byte, n)
	if cmBlockBufferCopyDataBytes(bb, 0, n, unsafe.Pointer(&avcc[0])) != 0 {
		return Sample{}, false
	}
	key := true
	if arr := cmSampleBufferGetSampleAttachmentsArray(sb, false); arr != 0 && cfArrayGetCount(arr) > 0 {
		if v := cfDictionaryGetValue(cfArrayGetValueAtIndex(arr, 0), kCMSampleAttachmentKeyNotSync); v != 0 && cfBooleanGetValue(v) {
			key = false
		}
	}
	startCode := []byte{0, 0, 0, 1}
	out := make([]byte, 0, len(avcc)+256)
	if key {
		fd := cmSampleBufferGetFormatDescription(sb)
		paramSet := cmVideoFormatDescriptionGetH264ParameterSetAtIndex
		if hevc {
			paramSet = cmHEVCParameterSet
		}
		var ptr, size, count uintptr
		var hdr int32
		if paramSet(fd, 0, &ptr, &size, &count, &hdr) == 0 {
			for i := uintptr(0); i < count; i++ {
				if paramSet(fd, i, &ptr, &size, nil, nil) != 0 {
					break
				}
				out = append(out, startCode...)
				out = append(out, unsafe.Slice((*byte)(cPtr(ptr)), size)...)
			}
		}
	}
	nals, ok := splitAVCC(avcc)
	if !ok {
		return Sample{}, false
	}
	for _, nal := range nals {
		out = append(out, startCode...)
		out = append(out, nal...)
	}
	return Sample{Data: out, Keyframe: key}, true
}

// splitAVCC 按 4 字节大端长度前缀拆出 NALU。
func splitAVCC(b []byte) ([][]byte, bool) {
	var nals [][]byte
	for len(b) > 0 {
		if len(b) < 4 {
			return nil, false
		}
		l := binary.BigEndian.Uint32(b)
		b = b[4:]
		if uint64(l) > uint64(len(b)) {
			return nil, false
		}
		nals = append(nals, b[:l])
		b = b[l:]
	}
	return nals, true
}

// keyframeWait 是请求关键帧后等待新画面的时间，超时则用最近一帧重新编码（画面静止时没有新帧）。
const keyframeWait = 100 * time.Millisecond

func (s *macStream) Keyframe() {
	s.mu.Lock()
	s.forceKey = true
	s.mu.Unlock()
	time.AfterFunc(keyframeWait, func() {
		withPool(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.forceKey && s.last != 0 && !s.closed {
				// 画面静止：重新编码的这一帧代表现在的画面。
				s.encodeLocked(s.last, time.Now(), false)
			}
		})
	})
}

func (s *macStream) unregister() {
	streamsMu.Lock()
	delete(byRefcon, s.refcon)
	if s.output != 0 {
		delete(byOutput, s.output)
	}
	streamsMu.Unlock()
}

func (s *macStream) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.mu.Unlock()
	s.stopping.Store(true)
	if s.refine != nil {
		s.refine.close()
	}
	if s.cursor != nil {
		s.cursor.Close()
	}
	if s.scStream != 0 {
		done := make(chan struct{})
		block := objc.NewBlock(func(_ objc.Block, _ objc.ID) { close(done) })
		withPool(func() { s.scStream.Send(sel("stopCaptureWithCompletionHandler:"), block) })
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		block.Release()
	}
	s.mu.Lock()
	if s.soft != nil {
		s.soft.close()
		s.soft = nil
	}
	if s.session != 0 {
		vtCompressionSessionInvalidate(s.session)
		cfRelease(s.session)
		s.session = 0
	}
	if s.last != 0 {
		cvPixelBufferRelease(s.last)
		s.last = 0
	}
	s.mu.Unlock()
	s.unregister()
	withPool(func() {
		if s.scStream != 0 {
			s.scStream.Send(sel("release"))
		}
		if s.output != 0 {
			s.output.Send(sel("release"))
		}
	})
}
