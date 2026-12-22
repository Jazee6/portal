//go:build windows

package audio

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows：WASAPI 环回采集默认输出设备（eRender / eConsole），经 x/sys/windows 调 COM vtable，不依赖 cgo。
// 先请求 48 kHz 立体声 float32 并让 WASAPI 转换（AUTOCONVERTPCM），不接受时按设备的混音格式采集，自己下混、重采样。
// 用轮询而不是事件：事件驱动的环回要 Windows 10 1703 起才可靠。没有声音时 WASAPI 不出数据，这里按真实时间补静音，
// 让编码不停在半帧上。每秒检查一次默认设备，变了就换到新设备上；设备失效（拔掉耳机）时同样重新打开。

var (
	modOle32             = windows.NewLazySystemDLL("ole32.dll")
	procCoInitializeEx   = modOle32.NewProc("CoInitializeEx")
	procCoUninitialize   = modOle32.NewProc("CoUninitialize")
	procCoCreateInstance = modOle32.NewProc("CoCreateInstance")
	procCoTaskMemFree    = modOle32.NewProc("CoTaskMemFree")

	clsidMMDeviceEnumerator = windows.GUID{Data1: 0xbcde0395, Data2: 0xe52f, Data3: 0x467c, Data4: [8]byte{0x8e, 0x3d, 0xc4, 0x57, 0x92, 0x91, 0x69, 0x2e}}
	iidIMMDeviceEnumerator  = windows.GUID{Data1: 0xa95664d2, Data2: 0x9614, Data3: 0x4f35, Data4: [8]byte{0xa7, 0x46, 0xde, 0x8d, 0xb6, 0x36, 0x17, 0xe6}}
	iidIAudioClient         = windows.GUID{Data1: 0x1cb9ad4c, Data2: 0xdbfa, Data3: 0x4c32, Data4: [8]byte{0xb1, 0x78, 0xc2, 0xf5, 0x68, 0xa7, 0x03, 0xb2}}
	iidIAudioCaptureClient  = windows.GUID{Data1: 0xc8adbd64, Data2: 0xe71e, Data3: 0x48a0, Data4: [8]byte{0xa4, 0xde, 0x18, 0x5c, 0x39, 0x5c, 0xd3, 0x17}}
	subtypeIEEEFloat        = windows.GUID{Data1: 0x00000003, Data2: 0x0000, Data3: 0x0010, Data4: [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}}
)

const (
	clsctxAll             = 0x17
	coinitMultithreaded   = 0x0
	eRender               = 0
	eConsole              = 0
	audclntShareModeShare = 0

	streamFlagsLoopback          = 0x00020000
	streamFlagsAutoConvertPCM    = 0x80000000
	streamFlagsSrcDefaultQuality = 0x08000000

	bufferFlagsSilent = 0x2

	waveFormatIEEEFloat     = 0x0003
	waveFormatTagExtensible = 0xfffe

	// bufferDuration 是 WASAPI 缓冲的时长（100 ns 单位），pollInterval 是读取间隔。
	bufferDuration = 100 * 10_000
	pollInterval   = 10 * time.Millisecond
	// silenceAfter：这么久没有数据就按真实时间补静音。
	silenceAfter = 30 * time.Millisecond
	// devicePoll 是检查默认设备是否变化的间隔。
	devicePoll = time.Second
)

// waveFormatExtensible 对应 WAVEFORMATEXTENSIBLE（前 18 字节是 WAVEFORMATEX）。
// WAVEFORMATEXTENSIBLE 是 40 字节（WAVEFORMATEX 的 18 字节按 2 字节对齐，后面紧跟扩展字段）。
var _ = [1]struct{}{}[unsafe.Sizeof(waveFormatExtensible{})-40]

type waveFormatExtensible struct {
	FormatTag      uint16
	Channels       uint16
	SamplesPerSec  uint32
	AvgBytesPerSec uint32
	BlockAlign     uint16
	BitsPerSample  uint16
	Size           uint16
	ValidBits      uint16
	ChannelMask    uint32
	SubFormat      windows.GUID
}

func cPtr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

type hrError struct {
	op string
	hr uint32
}

func (e *hrError) Error() string { return fmt.Sprintf("audio: %s: HRESULT 0x%08X", e.op, e.hr) }

func check(op string, r uintptr) error {
	if int32(r) < 0 {
		return &hrError{op, uint32(r)}
	}
	return nil
}

type com uintptr

//go:uintptrescapes
func vcall(obj com, i int, args ...uintptr) uintptr {
	vtbl := *(*uintptr)(cPtr(uintptr(obj)))
	fn := *(*uintptr)(cPtr(vtbl + uintptr(i)*unsafe.Sizeof(uintptr(0))))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{uintptr(obj)}, args...)...)
	return r
}

func (c com) release() {
	if c != 0 {
		vcall(c, 2)
	}
}

type winSource struct{}

// NewSource 返回本机的系统音频采集。
func NewSource() (Source, error) {
	if err := procCoCreateInstance.Find(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	return winSource{}, nil
}

type winCapture struct {
	out  func([]float32, time.Time)
	stop chan struct{}
	done chan struct{}
}

// Open 不用 fail：设备换了或失效时 run 自己重新打开。
func (winSource) Open(out func([]float32, time.Time), _ func(error)) (Capture, error) {
	c := &winCapture{out: out, stop: make(chan struct{}), done: make(chan struct{})}
	ready := make(chan error, 1)
	go c.run(ready)
	if err := <-ready; err != nil {
		<-c.done
		return nil, err
	}
	return c, nil
}

func (c *winCapture) Close() {
	select {
	case <-c.stop:
	default:
		close(c.stop)
	}
	<-c.done
}

// run 在固定的系统线程上初始化 COM 并采集，直到 Close。第一次打开设备的结果交给 ready。
func (c *winCapture) run(ready chan<- error) {
	defer close(c.done)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := check("CoInitializeEx", syscallN(procCoInitializeEx, 0, coinitMultithreaded)); err != nil {
		ready <- err
		return
	}
	defer syscallN(procCoUninitialize)
	var enum com
	if err := check("CoCreateInstance", syscallN(procCoCreateInstance, uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&enum)))); err != nil {
		ready <- err
		return
	}
	defer enum.release()
	first := true
	for {
		d, err := openDevice(enum)
		if first {
			ready <- err
			first = false
			if err != nil {
				return
			}
		}
		if err == nil {
			err = c.capture(enum, d)
			d.close()
		}
		// 设备换了或失效：稍等后重新打开；失效或打开失败时（如没有输出设备）每秒重试，只是换了默认设备则马上打开。
		select {
		case <-c.stop:
			return
		case <-time.After(pollInterval):
		}
		if err != nil && !errors.Is(err, errDeviceChanged) {
			select {
			case <-c.stop:
				return
			case <-time.After(devicePoll):
			}
		}
	}
}

// device 是打开的环回采集。
type device struct {
	id      string
	client  com
	capture com
	// convert 为 nil 时设备直接给 48 kHz 立体声 float32；否则按混音格式转换。
	convert *converter
}

func (d *device) close() {
	if d.client != 0 {
		vcall(d.client, 11) // Stop
	}
	d.capture.release()
	d.client.release()
}

// syscallN 与 vcall 一样标 uintptrescapes：调用方当场转成 uintptr 的指针在调用期间有效。
//
//go:uintptrescapes
func syscallN(p *windows.LazyProc, args ...uintptr) uintptr {
	r, _, _ := p.Call(args...)
	return r
}

// defaultID 返回默认输出设备的 ID 与设备对象（调用方释放）。
func defaultID(enum com) (string, com, error) {
	var dev com
	if err := check("GetDefaultAudioEndpoint", vcall(enum, 4, eRender, eConsole, uintptr(unsafe.Pointer(&dev)))); err != nil {
		return "", 0, err
	}
	var p uintptr
	if err := check("GetId", vcall(dev, 5, uintptr(unsafe.Pointer(&p)))); err != nil {
		dev.release()
		return "", 0, err
	}
	id := windows.UTF16PtrToString((*uint16)(cPtr(p)))
	syscallN(procCoTaskMemFree, p)
	return id, dev, nil
}

func openDevice(enum com) (*device, error) {
	id, dev, err := defaultID(enum)
	if err != nil {
		return nil, err
	}
	defer dev.release()
	d := &device{id: id}
	want := waveFormatExtensible{
		FormatTag: waveFormatTagExtensible, Channels: Channels, SamplesPerSec: SampleRate,
		AvgBytesPerSec: SampleRate * Channels * 4, BlockAlign: Channels * 4, BitsPerSample: 32, Size: 22,
		ValidBits: 32, ChannelMask: 0x3, SubFormat: subtypeIEEEFloat,
	}
	if err := d.init(dev, &want, streamFlagsLoopback|streamFlagsAutoConvertPCM|streamFlagsSrcDefaultQuality); err != nil {
		// 不接受自动转换：按混音格式采集，自己转换。
		d.client.release()
		d.client = 0
		if err := d.initMix(dev); err != nil {
			d.client.release()
			return nil, err
		}
	}
	if err := check("GetService", vcall(d.client, 14, uintptr(unsafe.Pointer(&iidIAudioCaptureClient)), uintptr(unsafe.Pointer(&d.capture)))); err != nil {
		d.close()
		return nil, err
	}
	if err := check("Start", vcall(d.client, 10)); err != nil {
		d.close()
		return nil, err
	}
	return d, nil
}

func (d *device) activate(dev com) error {
	return check("Activate", vcall(dev, 3, uintptr(unsafe.Pointer(&iidIAudioClient)), clsctxAll, 0, uintptr(unsafe.Pointer(&d.client))))
}

func (d *device) init(dev com, f *waveFormatExtensible, flags uintptr) error {
	if err := d.activate(dev); err != nil {
		return err
	}
	return check("Initialize", vcall(d.client, 3, audclntShareModeShare, flags, bufferDuration, 0, uintptr(unsafe.Pointer(f)), 0))
}

func (d *device) initMix(dev com) error {
	if err := d.activate(dev); err != nil {
		return err
	}
	var p uintptr
	if err := check("GetMixFormat", vcall(d.client, 8, uintptr(unsafe.Pointer(&p)))); err != nil {
		return err
	}
	defer syscallN(procCoTaskMemFree, p)
	f := (*waveFormatExtensible)(cPtr(p))
	float := f.FormatTag == waveFormatIEEEFloat || (f.FormatTag == waveFormatTagExtensible && f.SubFormat == subtypeIEEEFloat)
	if !float || f.BitsPerSample != 32 || f.Channels == 0 || f.SamplesPerSec == 0 {
		return fmt.Errorf("audio: unsupported mix format (tag 0x%x, %d bit, %d ch, %d Hz)", f.FormatTag, f.BitsPerSample, f.Channels, f.SamplesPerSec)
	}
	var mask uint32
	if f.FormatTag == waveFormatTagExtensible {
		mask = f.ChannelMask
	}
	d.convert = newConverter(int(f.Channels), mask, int(f.SamplesPerSec))
	return check("Initialize", vcall(d.client, 3, audclntShareModeShare, streamFlagsLoopback, bufferDuration, 0, p, 0))
}

var errDeviceChanged = errors.New("audio: default device changed")

// capture 读取 d 直到 Close、默认设备变化或设备失效。
func (c *winCapture) capture(enum com, d *device) error {
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	lastCheck := time.Now()
	lastEnd := time.Now()
	var pcm []float32
	for {
		select {
		case <-c.stop:
			return nil
		case <-tick.C:
		}
		for {
			var next uint32
			if r := vcall(d.capture, 5, uintptr(unsafe.Pointer(&next))); int32(r) < 0 {
				return check("GetNextPacketSize", r)
			}
			if next == 0 {
				break
			}
			var data uintptr
			var frames, flags uint32
			if err := check("GetBuffer", vcall(d.capture, 3, uintptr(unsafe.Pointer(&data)), uintptr(unsafe.Pointer(&frames)),
				uintptr(unsafe.Pointer(&flags)), 0, 0)); err != nil {
				return err
			}
			now := time.Now()
			if d.convert == nil {
				n := int(frames) * Channels
				if cap(pcm) < n {
					pcm = make([]float32, n)
				}
				pcm = pcm[:n]
				if flags&bufferFlagsSilent != 0 || data == 0 {
					clear(pcm)
				} else {
					copy(pcm, unsafe.Slice((*float32)(cPtr(data)), n))
				}
			} else {
				var src []float32
				if flags&bufferFlagsSilent == 0 && data != 0 {
					src = unsafe.Slice((*float32)(cPtr(data)), int(frames)*d.convert.channels)
				}
				pcm = d.convert.run(pcm[:0], src, int(frames))
			}
			vcall(d.capture, 4, uintptr(frames))
			if len(pcm) > 0 {
				dur := time.Duration(len(pcm)/Channels) * time.Second / SampleRate
				c.out(pcm, now.Add(-dur))
				lastEnd = now
			}
		}
		// 没有数据：按真实时间补静音（DTX 让它几乎不占带宽），一段声音的结尾不会卡在半帧上。
		// 空档超过 resync（休眠、长时间卡住）时只补一帧把残留的半帧推出去：Hub 看到之后的时间戳跳过去会自己重新对齐，
		// 不按真实时长补（休眠 10 分钟就是 230 MB 的静音和 3 万帧编码）。
		if now := time.Now(); now.Sub(lastEnd) > silenceAfter {
			gap := now.Sub(lastEnd)
			if gap > resync {
				gap = FrameSamples * time.Second / SampleRate
			}
			n := int(gap*SampleRate/time.Second) * Channels
			if cap(pcm) < n {
				pcm = make([]float32, n)
			}
			pcm = pcm[:n]
			clear(pcm)
			c.out(pcm, lastEnd)
			lastEnd = now
		}
		if time.Since(lastCheck) >= devicePoll {
			lastCheck = time.Now()
			id, dev, err := defaultID(enum)
			if err == nil {
				dev.release()
				if id != d.id {
					return errDeviceChanged
				}
			}
		}
	}
}
