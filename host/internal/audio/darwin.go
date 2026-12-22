//go:build darwin

package audio

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// macOS：ScreenCaptureKit 的 capturesAudio（macOS 13 起，用的是屏幕录制权限）。音频要挂在一个 SCStream 上，SCStream 必须带
// display filter，所以单独开一个只取音频的流：主显示器、2×2 的画面、每秒最多一帧，只注册音频输出。
// 和 Desktop 的显示器采集分开，音频不随观看的显示器打开关闭。全部经 purego 调用，不依赖 cgo。

const (
	scOutputAudio = 1 // SCStreamOutputTypeAudio

	kAudioFormatFlagIsFloat          = 1 << 0
	kAudioFormatFlagIsNonInterleaved = 1 << 5
	// kCMSampleBufferFlag_AudioBufferList_Assure16ByteAlignment
	assure16ByteAlignment = 1 << 0
	cmTimeValid           = 1
)

type cmTime struct {
	Value     int64
	Timescale int32
	Flags     uint32
	Epoch     int64
}

// audioStreamBasicDescription 对应 AudioStreamBasicDescription。
type audioStreamBasicDescription struct {
	SampleRate       float64
	FormatID         uint32
	FormatFlags      uint32
	BytesPerPacket   uint32
	FramesPerPacket  uint32
	BytesPerFrame    uint32
	ChannelsPerFrame uint32
	BitsPerChannel   uint32
	Reserved         uint32
}

// audioBuffer 对应 AudioBuffer；audioBufferList 对应最多两个缓冲的 AudioBufferList（mBuffers 按指针对齐，从偏移 8 开始）。
type audioBuffer struct {
	NumberChannels uint32
	DataByteSize   uint32
	Data           uintptr
}

type audioBufferList struct {
	NumberBuffers uint32
	_             uint32
	Buffers       [2]audioBuffer
}

var (
	macOnce sync.Once
	macErr  error

	cfRelease                                               func(uintptr)
	cmSampleBufferGetFormatDescription                      func(sb uintptr) uintptr
	cmSampleBufferGetNumSamples                             func(sb uintptr) int
	cmAudioFormatDescriptionGetStreamBasicDescription       func(fd uintptr) uintptr
	cmSampleBufferGetAudioBufferListWithRetainedBlockBuffer func(sb uintptr, sizeNeeded *uintptr, list unsafe.Pointer, listSize uintptr, bbAlloc, bbMemAlloc uintptr, flags uint32, blockBuffer *uintptr) int32
	cgPreflightScreenCaptureAccess                          func() bool
	cgMainDisplayID                                         func() uint32
	dispatchQueueCreate                                     func(label string, attr uintptr) uintptr
	dispatchRelease                                         func(obj uintptr)
	autoreleasePoolPush                                     func() uintptr
	autoreleasePoolPop                                      func(uintptr)
	msgSendCMTime                                           func(id objc.ID, sel objc.SEL, t cmTime)
	outputClass                                             objc.Class

	capturesMu sync.Mutex
	byOutput   = map[objc.ID]*macCapture{}
)

func framework(name string) (uintptr, error) {
	return purego.Dlopen("/System/Library/Frameworks/"+name+".framework/"+name, purego.RTLD_NOW|purego.RTLD_GLOBAL)
}

func loadMac() error {
	macOnce.Do(func() { macErr = doLoadMac() })
	return macErr
}

func doLoadMac() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("audio: %v", r)
		}
	}()
	libs := map[string]uintptr{}
	for _, n := range []string{"CoreFoundation", "CoreGraphics", "CoreMedia", "ScreenCaptureKit"} {
		h, err := framework(n)
		if err != nil {
			return fmt.Errorf("audio: load %s: %w", n, err)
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
	reg(&cfRelease, libs["CoreFoundation"], "CFRelease")
	reg(&cgPreflightScreenCaptureAccess, libs["CoreGraphics"], "CGPreflightScreenCaptureAccess")
	reg(&cgMainDisplayID, libs["CoreGraphics"], "CGMainDisplayID")
	cm := libs["CoreMedia"]
	reg(&cmSampleBufferGetFormatDescription, cm, "CMSampleBufferGetFormatDescription")
	reg(&cmSampleBufferGetNumSamples, cm, "CMSampleBufferGetNumSamples")
	reg(&cmAudioFormatDescriptionGetStreamBasicDescription, cm, "CMAudioFormatDescriptionGetStreamBasicDescription")
	reg(&cmSampleBufferGetAudioBufferListWithRetainedBlockBuffer, cm, "CMSampleBufferGetAudioBufferListWithRetainedBlockBuffer")
	reg(&dispatchQueueCreate, sys, "dispatch_queue_create")
	reg(&dispatchRelease, sys, "dispatch_release")
	reg(&autoreleasePoolPush, objcLib, "objc_autoreleasePoolPush")
	reg(&autoreleasePoolPop, objcLib, "objc_autoreleasePoolPop")
	reg(&msgSendCMTime, objcLib, "objc_msgSend")
	if !objc.Send[bool](objc.ID(objc.GetClass("SCStreamConfiguration")), sel("instancesRespondToSelector:"), sel("setCapturesAudio:")) {
		return errors.New("audio: ScreenCaptureKit audio capture needs macOS 13 or later")
	}
	var protos []*objc.Protocol
	if p := objc.GetProtocol("SCStreamOutput"); p != nil {
		protos = append(protos, p)
	}
	outputClass, err = objc.RegisterClass("PortalAudioOutput", objc.GetClass("NSObject"), protos, nil, []objc.MethodDef{{
		Cmd: objc.RegisterName("stream:didOutputSampleBuffer:ofType:"),
		Fn:  onAudio,
	}, {
		Cmd: objc.RegisterName("stream:didStopWithError:"),
		Fn:  onStreamStopped,
	}})
	return err
}

func withPool(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := autoreleasePoolPush()
	defer autoreleasePoolPop(pool)
	fn()
}

func cPtr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

func sel(name string) objc.SEL { return objc.RegisterName(name) }

func class(name string) objc.ID { return objc.ID(objc.GetClass(name)) }

func describe(nsErr objc.ID) string {
	if nsErr == 0 {
		return "unknown error"
	}
	p := nsErr.Send(sel("localizedDescription")).Send(sel("UTF8String"))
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

type macSource struct{}

// NewSource 返回本机的系统音频采集。没有屏幕录制权限时返回错误（Desktop 那边已经引导过授权）。
func NewSource() (Source, error) {
	if err := loadMac(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	if !cgPreflightScreenCaptureAccess() {
		return nil, errors.New("audio: needs Screen & System Audio Recording permission")
	}
	return macSource{}, nil
}

type macCapture struct {
	out    func([]float32, time.Time)
	fail   func(error)
	stream objc.ID
	output objc.ID

	mu     sync.Mutex
	closed bool
	pcm    []float32
}

func (macSource) Open(out func([]float32, time.Time), fail func(error)) (Capture, error) {
	display, err := mainSCDisplay()
	if err != nil {
		return nil, err
	}
	c := &macCapture{out: out, fail: fail}
	withPool(func() {
		defer display.Send(sel("release"))
		filter := class("SCContentFilter").Send(sel("alloc")).Send(sel("initWithDisplay:excludingWindows:"), display, class("NSArray").Send(sel("array")))
		defer filter.Send(sel("release"))
		cfg := class("SCStreamConfiguration").Send(sel("alloc")).Send(sel("init"))
		defer cfg.Send(sel("release"))
		cfg.Send(sel("setWidth:"), uintptr(2))
		cfg.Send(sel("setHeight:"), uintptr(2))
		msgSendCMTime(cfg, sel("setMinimumFrameInterval:"), cmTime{Value: 1, Timescale: 1, Flags: cmTimeValid})
		cfg.Send(sel("setShowsCursor:"), false)
		cfg.Send(sel("setCapturesAudio:"), true)
		cfg.Send(sel("setSampleRate:"), uintptr(SampleRate))
		cfg.Send(sel("setChannelCount:"), uintptr(Channels))
		cfg.Send(sel("setExcludesCurrentProcessAudio:"), true)
		c.output = objc.ID(outputClass).Send(sel("alloc")).Send(sel("init"))
		capturesMu.Lock()
		byOutput[c.output] = c
		capturesMu.Unlock()
		// output 同时是 delegate（SCStream 不 retain 它，output 在 stream 之后释放）。
		c.stream = class("SCStream").Send(sel("alloc")).Send(sel("initWithFilter:configuration:delegate:"), filter, cfg, c.output)
		queue := dispatchQueueCreate("com.vuiki.portal.audio\x00", 0)
		defer dispatchRelease(queue) // addStreamOutput 自己 retain 了队列
		var nsErr objc.ID
		if !objc.Send[bool](c.stream, sel("addStreamOutput:type:sampleHandlerQueue:error:"), c.output, uintptr(scOutputAudio), queue, unsafe.Pointer(&nsErr)) {
			err = fmt.Errorf("audio: addStreamOutput: %s", describe(nsErr))
		}
	})
	if err == nil {
		if err = c.start(); err != nil {
			// 超时后系统可能还会把采集开起来：先停掉，不留下停不了的采集（菜单栏的录制指示一直亮着）。
			withPool(func() { c.stream.Send(sel("stopCaptureWithCompletionHandler:"), objc.ID(0)) })
		}
	}
	if err != nil {
		c.release()
		return nil, err
	}
	return c, nil
}

func (c *macCapture) start() error {
	done := make(chan error, 1)
	block := objc.NewBlock(func(_ objc.Block, nsErr objc.ID) {
		if nsErr != 0 {
			done <- fmt.Errorf("audio: startCapture: %s", describe(nsErr))
			return
		}
		done <- nil
	})
	defer block.Release()
	withPool(func() { c.stream.Send(sel("startCaptureWithCompletionHandler:"), block) })
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		return errors.New("audio: startCapture timed out")
	}
}

// mainSCDisplay 经 SCShareableContent 取得主显示器的 SCDisplay（已 retain）；找不到主显示器时取第一个。
func mainSCDisplay() (objc.ID, error) {
	type result struct {
		display objc.ID
		err     error
	}
	main := cgMainDisplayID()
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
			done <- result{err: fmt.Errorf("audio: SCShareableContent: %s", describe(nsErr))}
			return
		}
		displays := content.Send(sel("displays"))
		n := int(displays.Send(sel("count")))
		var pick objc.ID
		for i := range n {
			d := displays.Send(sel("objectAtIndex:"), uintptr(i))
			if pick == 0 || uint32(d.Send(sel("displayID"))) == main {
				pick = d
			}
		}
		if pick == 0 {
			done <- result{err: errors.New("audio: no shareable display")}
			return
		}
		pick.Send(sel("retain"))
		done <- result{display: pick}
	})
	defer block.Release()
	withPool(func() { class("SCShareableContent").Send(sel("getShareableContentWithCompletionHandler:"), block) })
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
		return 0, errors.New("audio: SCShareableContent timed out")
	}
}

// onStreamStopped 是 SCStreamDelegate 的回调：系统停掉了采集（拔掉显示器、停止共享、撤销权限……），之后不会再有声音。
func onStreamStopped(self objc.ID, _ objc.SEL, _ objc.ID, nsErr objc.ID) {
	capturesMu.Lock()
	c := byOutput[self]
	capturesMu.Unlock()
	if c == nil {
		return
	}
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if !closed {
		c.fail(fmt.Errorf("audio: SCStream stopped: %s", describe(nsErr)))
	}
}

// onAudio 是 SCStreamOutput 的回调，在音频队列上调用。
func onAudio(self objc.ID, _ objc.SEL, _ objc.ID, sampleBuffer uintptr, typ int) {
	if typ != scOutputAudio {
		return
	}
	capturesMu.Lock()
	c := byOutput[self]
	capturesMu.Unlock()
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	pcm, ok := c.read(sampleBuffer)
	if !ok || len(pcm) == 0 {
		return
	}
	frames := len(pcm) / Channels
	c.out(pcm, time.Now().Add(-time.Duration(frames)*time.Second/SampleRate))
}

// read 把一个音频 CMSampleBuffer 转成 48 kHz 立体声交错的 float32。格式在运行时读取：ScreenCaptureKit 通常给非交错的
// float32（每个声道一个缓冲），也处理交错与单声道；其他格式丢弃。
func (c *macCapture) read(sb uintptr) ([]float32, bool) {
	fd := cmSampleBufferGetFormatDescription(sb)
	if fd == 0 {
		return nil, false
	}
	asbdPtr := cmAudioFormatDescriptionGetStreamBasicDescription(fd)
	if asbdPtr == 0 {
		return nil, false
	}
	asbd := *(*audioStreamBasicDescription)(cPtr(asbdPtr))
	if asbd.FormatFlags&kAudioFormatFlagIsFloat == 0 || asbd.BitsPerChannel != 32 || int(asbd.SampleRate) != SampleRate {
		return nil, false
	}
	ch := int(asbd.ChannelsPerFrame)
	if ch < 1 {
		return nil, false
	}
	frames := cmSampleBufferGetNumSamples(sb)
	if frames <= 0 {
		return nil, false
	}
	var list audioBufferList
	var block uintptr
	if st := cmSampleBufferGetAudioBufferListWithRetainedBlockBuffer(sb, nil, unsafe.Pointer(&list), unsafe.Sizeof(list), 0, 0, assure16ByteAlignment, &block); st != 0 {
		return nil, false
	}
	defer func() {
		if block != 0 {
			cfRelease(block)
		}
	}()
	if cap(c.pcm) < frames*Channels {
		c.pcm = make([]float32, frames*Channels)
	}
	pcm := c.pcm[:frames*Channels]
	nonInterleaved := asbd.FormatFlags&kAudioFormatFlagIsNonInterleaved != 0
	switch {
	case nonInterleaved && int(list.NumberBuffers) >= min(ch, 2):
		left := floats(list.Buffers[0], frames)
		right := left
		if ch >= 2 {
			right = floats(list.Buffers[1], frames)
		}
		if left == nil || right == nil {
			return nil, false
		}
		for i := range frames {
			pcm[2*i], pcm[2*i+1] = left[i], right[i]
		}
	case !nonInterleaved && list.NumberBuffers >= 1:
		src := floats(list.Buffers[0], frames*ch)
		if src == nil {
			return nil, false
		}
		for i := range frames {
			l := src[i*ch]
			r := l
			if ch >= 2 {
				r = src[i*ch+1]
			}
			pcm[2*i], pcm[2*i+1] = l, r
		}
	default:
		return nil, false
	}
	return pcm, true
}

// floats 返回缓冲里的前 n 个 float32；缓冲不够大时返回 nil。
func floats(b audioBuffer, n int) []float32 {
	if b.Data == 0 || int(b.DataByteSize) < n*4 {
		return nil
	}
	return unsafe.Slice((*float32)(cPtr(b.Data)), n)
}

func (c *macCapture) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.mu.Unlock()
	done := make(chan struct{})
	block := objc.NewBlock(func(_ objc.Block, _ objc.ID) { close(done) })
	withPool(func() { c.stream.Send(sel("stopCaptureWithCompletionHandler:"), block) })
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
	block.Release()
	c.release()
}

func (c *macCapture) release() {
	capturesMu.Lock()
	delete(byOutput, c.output)
	capturesMu.Unlock()
	withPool(func() {
		if c.stream != 0 {
			c.stream.Send(sel("release"))
		}
		if c.output != 0 {
			c.output.Send(sel("release"))
		}
	})
}
