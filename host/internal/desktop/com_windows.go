//go:build windows

package desktop

import (
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows 的 COM / Win32 调用，全部经 x/sys/windows 与 syscall，不依赖 cgo。
// vtable 序号与结构体布局按 mingw-w64 头文件核对过；布局另有编译期断言（见 layout_windows.go）。

var (
	modUser32   = windows.NewLazySystemDLL("user32.dll")
	modKernel32 = windows.NewLazySystemDLL("kernel32.dll")
	modOle32    = windows.NewLazySystemDLL("ole32.dll")
	modDXGI     = windows.NewLazySystemDLL("dxgi.dll")
	modD3D11    = windows.NewLazySystemDLL("d3d11.dll")
	modMFPlat   = windows.NewLazySystemDLL("mfplat.dll")

	procSetProcessDpiAwarenessContext = modUser32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware            = modUser32.NewProc("SetProcessDPIAware")
	procCoInitializeEx                = modOle32.NewProc("CoInitializeEx")
	procCoUninitialize                = modOle32.NewProc("CoUninitialize")
	procCoIncrementMTAUsage           = modOle32.NewProc("CoIncrementMTAUsage")
	procCoTaskMemFree                 = modOle32.NewProc("CoTaskMemFree")
	procCreateDXGIFactory1            = modDXGI.NewProc("CreateDXGIFactory1")
	procD3D11CreateDevice             = modD3D11.NewProc("D3D11CreateDevice")
	procMFStartup                     = modMFPlat.NewProc("MFStartup")
	procMFTEnumEx                     = modMFPlat.NewProc("MFTEnumEx")
	procMFCreateMediaType             = modMFPlat.NewProc("MFCreateMediaType")
	procMFCreateSample                = modMFPlat.NewProc("MFCreateSample")
	procMFCreateMemoryBuffer          = modMFPlat.NewProc("MFCreateMemoryBuffer")
)

// HRESULT
const (
	sOK                       = 0
	sFalse                    = 1
	eNotImpl                  = 0x80004001
	eAccessDenied             = 0x80070005
	dxgiErrorNotFound         = 0x887A0002
	dxgiErrorUnsupported      = 0x887A0004
	dxgiErrorAccessLost       = 0x887A0026
	dxgiErrorWaitTimeout      = 0x887A0027
	dxgiErrorMoreData         = 0x887A0003
	mfETransformNeedMoreInput = 0xC00D6D72
	mfETransformStreamChange  = 0xC00D6D61
	mfEShutdown               = 0xC00D3E85
)

var (
	mfMTMajorType             = windows.GUID{Data1: 0x48eba18e, Data2: 0xf8c9, Data3: 0x4687, Data4: [8]byte{0xbf, 0x11, 0x0a, 0x74, 0xc9, 0xf9, 0x6a, 0x8f}}
	mfMTSubtype               = windows.GUID{Data1: 0xf7e34c9a, Data2: 0x42e8, Data3: 0x4714, Data4: [8]byte{0xb7, 0x4b, 0xcb, 0x29, 0xd7, 0x2c, 0x35, 0xe5}}
	mfMTFrameSize             = windows.GUID{Data1: 0x1652c33d, Data2: 0xd6b2, Data3: 0x4012, Data4: [8]byte{0xb8, 0x34, 0x72, 0x03, 0x08, 0x49, 0xa3, 0x7d}}
	mfMTFrameRate             = windows.GUID{Data1: 0xc459a2e8, Data2: 0x3d2c, Data3: 0x4e44, Data4: [8]byte{0xb1, 0x32, 0xfe, 0xe5, 0x15, 0x6c, 0x7b, 0xb0}}
	mfMTPixelAspectRatio      = windows.GUID{Data1: 0xc6376a1e, Data2: 0x8d0a, Data3: 0x4027, Data4: [8]byte{0xbe, 0x45, 0x6d, 0x9a, 0x0a, 0xd3, 0x9b, 0xb6}}
	mfMTAvgBitrate            = windows.GUID{Data1: 0x20332624, Data2: 0xfb0d, Data3: 0x4d9e, Data4: [8]byte{0xbd, 0x0d, 0xcb, 0xf6, 0x78, 0x6c, 0x10, 0x2e}}
	mfMTInterlaceMode         = windows.GUID{Data1: 0xe2724bb8, Data2: 0xe676, Data3: 0x4806, Data4: [8]byte{0xb4, 0xb2, 0xa8, 0xd6, 0xef, 0xb4, 0x4c, 0xcd}}
	mfMTMPEG2Profile          = windows.GUID{Data1: 0xad76a80b, Data2: 0x2d5c, Data3: 0x4e0b, Data4: [8]byte{0xb3, 0x75, 0x64, 0xe5, 0x20, 0x13, 0x70, 0x36}}
	mfMTMPEGSequenceHeader    = windows.GUID{Data1: 0x3c036de7, Data2: 0x3ad0, Data3: 0x4c9e, Data4: [8]byte{0x92, 0x16, 0xee, 0x6d, 0x6a, 0xc2, 0x1c, 0xb3}}
	mfMTYUVMatrix             = windows.GUID{Data1: 0x3e23d450, Data2: 0x2c75, Data3: 0x4d25, Data4: [8]byte{0xa0, 0x0e, 0xb9, 0x16, 0x70, 0xd1, 0x23, 0x27}}
	mfMTVideoNominalRange     = windows.GUID{Data1: 0xc21b8ee5, Data2: 0xb956, Data3: 0x4071, Data4: [8]byte{0x8d, 0xaf, 0x32, 0x5e, 0xdf, 0x5c, 0xab, 0x11}}
	mfMTVideoPrimaries        = windows.GUID{Data1: 0xdbfbe4d7, Data2: 0x0740, Data3: 0x4ee0, Data4: [8]byte{0x81, 0x92, 0x85, 0x0a, 0xb0, 0xe2, 0x19, 0x35}}
	mfMTTransferFunction      = windows.GUID{Data1: 0x5fb0fce9, Data2: 0xbe5c, Data3: 0x4935, Data4: [8]byte{0xa8, 0x11, 0xec, 0x83, 0x8f, 0x8e, 0xed, 0x93}}
	mftCategoryVideoEncoder   = windows.GUID{Data1: 0xf79eac7d, Data2: 0xe545, Data3: 0x4387, Data4: [8]byte{0xbd, 0xee, 0xd6, 0x47, 0xd7, 0xbd, 0xe4, 0x2a}}
	mfTransformAsync          = windows.GUID{Data1: 0xf81a699a, Data2: 0x649a, Data3: 0x497d, Data4: [8]byte{0x8c, 0x73, 0x29, 0xf8, 0xfe, 0xd6, 0xad, 0x7a}}
	mfTransformAsyncUnlock    = windows.GUID{Data1: 0xe5666d6b, Data2: 0x3422, Data3: 0x4eb6, Data4: [8]byte{0xa4, 0x21, 0xda, 0x7d, 0xb1, 0xf8, 0xe2, 0x07}}
	mfLowLatency              = windows.GUID{Data1: 0x9c27891a, Data2: 0xed7a, Data3: 0x40e1, Data4: [8]byte{0x88, 0xe8, 0xb2, 0x27, 0x27, 0xa0, 0x24, 0xee}}
	mftFriendlyName           = windows.GUID{Data1: 0x314ffbae, Data2: 0x5b41, Data3: 0x4c95, Data4: [8]byte{0x9c, 0x19, 0x4e, 0x7d, 0x58, 0x6f, 0xac, 0xe3}}
	codecRateControlMode      = windows.GUID{Data1: 0x1c0608e9, Data2: 0x370c, Data3: 0x4710, Data4: [8]byte{0x8a, 0x58, 0xcb, 0x61, 0x81, 0xc4, 0x24, 0x23}}
	codecMeanBitRate          = windows.GUID{Data1: 0xf7222374, Data2: 0x2144, Data3: 0x4815, Data4: [8]byte{0xb5, 0x50, 0xa3, 0x7f, 0x8e, 0x12, 0xee, 0x52}}
	codecBufferSize           = windows.GUID{Data1: 0x0db96574, Data2: 0xb6a4, Data3: 0x4c8b, Data4: [8]byte{0x81, 0x06, 0x37, 0x73, 0xde, 0x03, 0x10, 0xcd}}
	codecGOPSize              = windows.GUID{Data1: 0x95f31b26, Data2: 0x95a4, Data3: 0x41aa, Data4: [8]byte{0x93, 0x03, 0x24, 0x6a, 0x7f, 0xc6, 0xee, 0xf1}}
	codecBPictureCount        = windows.GUID{Data1: 0x8d390aac, Data2: 0xdc5c, Data3: 0x4200, Data4: [8]byte{0xb5, 0x7f, 0x81, 0x4d, 0x04, 0xba, 0xba, 0xb2}}
	codecForceKeyFrame        = windows.GUID{Data1: 0x398c1b98, Data2: 0x8353, Data3: 0x475a, Data4: [8]byte{0x9e, 0xf2, 0x8f, 0x26, 0x5d, 0x26, 0x3, 0x45}}
	codecLowLatency           = windows.GUID{Data1: 0x9c27891a, Data2: 0xed7a, Data3: 0x40e1, Data4: [8]byte{0x88, 0xe8, 0xb2, 0x27, 0x27, 0xa0, 0x24, 0xee}}
	iidIDXGIFactory1          = windows.GUID{Data1: 0x770aae78, Data2: 0xf26f, Data3: 0x4dba, Data4: [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
	iidIDXGIOutput1           = windows.GUID{Data1: 0x00cddea8, Data2: 0x939b, Data3: 0x4b83, Data4: [8]byte{0xa3, 0x40, 0xa6, 0x85, 0x22, 0x66, 0x66, 0xcc}}
	iidID3D11VideoDevice      = windows.GUID{Data1: 0x10ec4d5b, Data2: 0x975a, Data3: 0x4689, Data4: [8]byte{0xb9, 0xe4, 0xd0, 0xaa, 0xc3, 0x0f, 0xe3, 0x33}}
	iidID3D11VideoContext     = windows.GUID{Data1: 0x61f21c45, Data2: 0x3c0e, Data3: 0x4a74, Data4: [8]byte{0x9c, 0xea, 0x67, 0x10, 0x0d, 0x9a, 0xd5, 0xe4}}
	iidID3D11Texture2D        = windows.GUID{Data1: 0x6f15aaf2, Data2: 0xd208, Data3: 0x4e89, Data4: [8]byte{0x9a, 0xb4, 0x48, 0x95, 0x35, 0xd3, 0x4f, 0x9c}}
	iidIMFTransform           = windows.GUID{Data1: 0xbf94c121, Data2: 0x5b05, Data3: 0x4e6f, Data4: [8]byte{0x80, 0x00, 0xba, 0x59, 0x89, 0x61, 0x41, 0x4d}}
	iidIMFMediaEventGenerator = windows.GUID{Data1: 0x2cd0bd52, Data2: 0xbcd5, Data3: 0x4b89, Data4: [8]byte{0xb6, 0x2c, 0xea, 0xdc, 0x0c, 0x03, 0x1e, 0x7d}}
	iidICodecAPI              = windows.GUID{Data1: 0x901db4c7, Data2: 0x31ce, Data3: 0x41a2, Data4: [8]byte{0x85, 0xdc, 0x8f, 0xa0, 0xbf, 0x41, 0xb8, 0xda}}
	mfMediaTypeVideo          = windows.GUID{Data1: 0x73646976, Data2: 0x0000, Data3: 0x0010, Data4: [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}}
	mfVideoFormatH264         = windows.GUID{Data1: 0x34363248, Data2: 0x0000, Data3: 0x0010, Data4: [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}}
	mfVideoFormatNV12         = windows.GUID{Data1: 0x3231564e, Data2: 0x0000, Data3: 0x0010, Data4: [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}}
	mfVideoFormatAV1          = windows.GUID{Data1: 0x31305641, Data2: 0x0000, Data3: 0x0010, Data4: [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}} // FCC('AV01')
	mfVideoFormatHEVC         = windows.GUID{Data1: 0x43564548, Data2: 0x0000, Data3: 0x0010, Data4: [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}} // FCC('HEVC')
	mfVideoFormatP010         = windows.GUID{Data1: 0x30313050, Data2: 0x0000, Data3: 0x0010, Data4: [8]byte{0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}} // FCC('P010')
	mfSampleCleanPoint        = windows.GUID{Data1: 0x9cdf01d8, Data2: 0xa0f0, Data3: 0x43ba, Data4: [8]byte{0xb0, 0x77, 0xea, 0xa0, 0x6c, 0xbd, 0x72, 0x8a}}
	mftTransformCLSID         = windows.GUID{Data1: 0x6821c42b, Data2: 0x65a4, Data3: 0x4e82, Data4: [8]byte{0x99, 0xbc, 0x9a, 0x88, 0x20, 0x5e, 0xcd, 0x0c}}
	codecScenarioInfo         = windows.GUID{Data1: 0xb28a6e64, Data2: 0x3ff9, Data3: 0x446a, Data4: [8]byte{0x8a, 0x4b, 0x0d, 0x7a, 0x53, 0x41, 0x32, 0x36}}
	// clsidIntelHybridAV1 是 Intel hybrid AV1 编码器 MFT 的 CLSID {62C053CE-5357-4794-8C5A-FBEFFEFFB82D}。
	clsidIntelHybridAV1 = windows.GUID{Data1: 0x62c053ce, Data2: 0x5357, Data3: 0x4794, Data4: [8]byte{0x8c, 0x5a, 0xfb, 0xef, 0xfe, 0xff, 0xb8, 0x2d}}
)

// cPtr 把系统返回的地址转为 unsafe.Pointer（地址不由 Go 管理，不受 GC 移动影响）。
func cPtr(p uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&p)) }

// hrError 是失败的 HRESULT。
type hrError struct {
	op string
	hr uint32
}

func (e *hrError) Error() string { return fmt.Sprintf("desktop: %s: HRESULT 0x%08X", e.op, e.hr) }

func check(op string, r uintptr) error {
	if int32(r) < 0 {
		return &hrError{op, uint32(r)}
	}
	return nil
}

// com 是 COM 接口指针。
type com uintptr

// vcall 调用 COM 方法 i（vtable 序号，IUnknown 的三个方法占 0–2）。
//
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

func (c com) query(iid *windows.GUID) (com, error) {
	var out com
	return out, check("QueryInterface", vcall(c, 0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out))))
}

// releaseAll 依次释放并清零。
func releaseAll(cs ...*com) {
	for _, c := range cs {
		c.release()
		*c = 0
	}
}

var (
	dpiOnce sync.Once
	mfOnce  sync.Once
	mfErr   error
)

// dpiAware 让进程按物理像素工作：显示器矩形、光标坐标、Desktop Duplication 的画面不再被缩放虚拟化。
func dpiAware() {
	dpiOnce.Do(func() {
		const perMonitorAwareV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = -4
		if procSetProcessDpiAwarenessContext.Find() == nil {
			if r, _, _ := procSetProcessDpiAwarenessContext.Call(perMonitorAwareV2); r != 0 {
				return
			}
		}
		_, _, _ = procSetProcessDPIAware.Call()
	})
}

var mtaOnce sync.Once

// comThread 锁定当前系统线程并进入 MTA，返回离开的函数（配对 CoUninitialize 并解锁线程）。D3D / MF 对象只在这样的线程上使用。
// Go 会复用系统线程，不配对的话每次调用都在这个线程上多留一层初始化。进程里一直保留一份 MTA 引用
// （CoIncrementMTAUsage），最后一个线程离开时 MTA 也不会被拆掉，已创建的对象在别的线程上照常可用。
func comThread() func() {
	mtaOnce.Do(func() {
		if procCoIncrementMTAUsage.Find() == nil {
			var cookie uintptr
			_, _, _ = procCoIncrementMTAUsage.Call(uintptr(unsafe.Pointer(&cookie)))
		}
	})
	runtime.LockOSThread()
	const coinitMultithreaded = 0
	r, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
	if r != sOK && r != sFalse {
		// RPC_E_CHANGED_MODE：这个线程已经是 STA（不该出现在 Go 的线程上），不能配对 CoUninitialize。
		return runtime.UnlockOSThread
	}
	return func() {
		_, _, _ = procCoUninitialize.Call()
		runtime.UnlockOSThread()
	}
}

// loadMF 加载 Media Foundation。Windows N / KN 版本没有 mfplat.dll。
func loadMF() error {
	mfOnce.Do(func() {
		defer comThread()()
		if mfErr = modMFPlat.Load(); mfErr != nil {
			return
		}
		const mfVersion = 0x00020070
		r, _, _ := procMFStartup.Call(mfVersion, 0)
		mfErr = check("MFStartup", r)
	})
	return mfErr
}

// loadD3D 加载 DXGI 与 D3D11。
func loadD3D() error {
	for _, d := range []*windows.LazyDLL{modDXGI, modD3D11} {
		if err := d.Load(); err != nil {
			return err
		}
	}
	return nil
}
