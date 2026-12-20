//go:build windows

package desktop

import (
	"errors"
	"fmt"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// HDR 码流（HEVC Main10，BT.2020 PQ，见 ADR-0010）：着色器把画面转成 PQ 编码的 BT.2020 RGB（10 位，见 hdr_windows.go），
// 视频处理器按 ID3D11VideoContext1 的色彩空间转成 P010，再交给接受 P010 的硬件 HEVC 编码器。显示器关掉 HDR 后
// 桌面变回 BGRA，同样转成 PQ 继续编码（SDR 白在 203 尼特），由 Hub 在下次重新选编码时改回 H.264。
// 这些 GUID、常量与 vtable 序号按 Windows SDK 头文件（d3d11.h、d3d11_1.h、dxgi1_6.h、dxgicommon.h、mfobjects.h）核对过，未在真机上验证。

const (
	dxgiFormatR10G10B10A2 = 24
	dxgiFormatP010        = 104
	// DXGI_COLOR_SPACE_TYPE
	dxgiColorSpaceRGBFullG2084P2020     = 12 // DXGI_COLOR_SPACE_RGB_FULL_G2084_NONE_P2020（HDR 桌面）
	dxgiColorSpaceYCbCrStudioG2084P2020 = 13 // DXGI_COLOR_SPACE_YCBCR_STUDIO_G2084_LEFT_P2020
	// D3D11_VIDEO_PROCESSOR_FORMAT_SUPPORT
	vpFormatSupportInput  = 0x1
	vpFormatSupportOutput = 0x2
	// ID3D11VideoProcessorEnumerator(1) 的方法序号。
	venumCheckFormat            = 8
	venum1CheckFormatConversion = 13
	// ID3D11VideoContext1 的方法序号（接在 ID3D11VideoContext 的 65 个之后）。
	vctx1SetOutputCS1 = 70
	vctx1SetStreamCS1 = 74
	// IDXGIOutput6::GetDesc1
	output6GetDesc1 = 27
)

var (
	iidID3D11VideoContext1             = windows.GUID{Data1: 0xa7f026da, Data2: 0xa5f8, Data3: 0x4487, Data4: [8]byte{0xa5, 0x64, 0x15, 0xe3, 0x43, 0x57, 0x65, 0x1e}}
	iidID3D11VideoProcessorEnumerator1 = windows.GUID{Data1: 0x465217f2, Data2: 0x5568, Data3: 0x43cf, Data4: [8]byte{0xb5, 0xb9, 0xf6, 0x1d, 0x54, 0x53, 0x1c, 0xa1}}
	iidIDXGIOutput6                    = windows.GUID{Data1: 0x068346e8, Data2: 0xaaec, Data3: 0x4b84, Data4: [8]byte{0xad, 0xd7, 0x13, 0x7f, 0x51, 0x3f, 0x77, 0xa1}}
)

// errHDRConvert 表示这台机器转不出 HDR 码流（视频处理器或着色器不支持），由 Hub 改用 H.264。
var errHDRConvert = errors.New("desktop: HDR conversion unsupported")

// dxgiOutputDesc1 是 DXGI_OUTPUT_DESC1。
type dxgiOutputDesc1 struct {
	DeviceName            [32]uint16
	Desktop               rect
	Attached              int32
	Rotation              uint32
	Monitor               uintptr
	BitsPerColor          uint32
	ColorSpace            uint32
	Primaries             [8]float32
	MinLuminance          float32
	MaxLuminance          float32
	MaxFullFrameLuminance float32
}

var (
	hevcOnce  sync.Once
	hevcAvail bool
)

// HDR 报告本机是否有接受 P010 的硬件 HEVC 编码器（第一次调用时列举，不打开编码器）。
func (winSource) HDR() bool {
	hevcOnce.Do(func() {
		if loadMF() != nil {
			return
		}
		defer comThread()()
		list := enumEncoders(CodecHEVC10)
		for _, info := range list {
			info.act.release()
		}
		hevcAvail = len(list) > 0
	})
	return hevcAvail
}

// HDRDisplay 报告显示器现在是否开着 HDR（输出的色彩空间是 BT.2020 PQ）。
func (winSource) HDRDisplay(displayID string) bool {
	adapter, output, err := findOutput(displayID)
	if err != nil {
		return false
	}
	defer adapter.release()
	defer output.release()
	output6, err := output.query(&iidIDXGIOutput6)
	if err != nil {
		return false
	}
	defer output6.release()
	var d dxgiOutputDesc1
	if check("GetDesc1", vcall(output6, output6GetDesc1, uintptr(unsafe.Pointer(&d)))) != nil {
		return false
	}
	return d.ColorSpace == dxgiColorSpaceRGBFullG2084P2020
}

// outFormat 是视频处理器输出、送进编码器的格式。
func (c *capture) outFormat() uint32 {
	if c.pq {
		return dxgiFormatP010
	}
	return dxgiFormatNV12
}

// sampleBytes 是输出每个样本的字节数（P010 是 16 位）。
func (c *capture) sampleBytes() int {
	if c.pq {
		return 2
	}
	return 1
}

// setupPQ 准备 HDR 码流的转换：视频处理器（10 位 RGB → P010）与着色器（→ PQ）。
func (c *capture) setupPQ(display string) error {
	if forceCPUConvert {
		return fmt.Errorf("%w: needs the video processor", errHDRConvert)
	}
	if err := c.setupGPU(); err != nil {
		return fmt.Errorf("%w: %v", errHDRConvert, err)
	}
	c.gpu = true
	if err := c.setupHDR(display); err != nil {
		return fmt.Errorf("%w: %v", errHDRConvert, err)
	}
	return nil
}

// checkVPFormats 确认视频处理器能读 in、写 out，并且（系统支持时）能从 BT.2020 PQ RGB 转到 BT.2020 PQ YCbCr。
func checkVPFormats(venum com, in, out uint32) error {
	var fin, fout uint32
	if err := check("CheckVideoProcessorFormat", vcall(venum, venumCheckFormat, uintptr(in), uintptr(unsafe.Pointer(&fin)))); err != nil {
		return err
	}
	if err := check("CheckVideoProcessorFormat", vcall(venum, venumCheckFormat, uintptr(out), uintptr(unsafe.Pointer(&fout)))); err != nil {
		return err
	}
	if fin&vpFormatSupportInput == 0 || fout&vpFormatSupportOutput == 0 {
		return fmt.Errorf("video processor: format %d → %d unsupported (flags %#x, %#x)", in, out, fin, fout)
	}
	venum1, err := venum.query(&iidID3D11VideoProcessorEnumerator1)
	if err != nil {
		return nil // 旧系统没有这个接口，只能直接试
	}
	defer venum1.release()
	var ok int32
	if err := check("CheckVideoProcessorFormatConversion", vcall(venum1, venum1CheckFormatConversion, uintptr(in), dxgiColorSpaceRGBFullG2084P2020,
		uintptr(out), dxgiColorSpaceYCbCrStudioG2084P2020, uintptr(unsafe.Pointer(&ok)))); err != nil {
		return err
	}
	if ok == 0 {
		return errors.New("video processor: BT.2020 PQ RGB → YCbCr unsupported")
	}
	return nil
}

// setPQColorSpaces 把视频处理器的输入设为 BT.2020 PQ RGB（全范围）、输出设为 BT.2020 PQ YCbCr（有限范围）。
func (c *capture) setPQColorSpaces() error {
	vctx1, err := c.vctx.query(&iidID3D11VideoContext1)
	if err != nil {
		return err
	}
	defer vctx1.release()
	vcall(vctx1, vctx1SetOutputCS1, uintptr(c.vp), dxgiColorSpaceYCbCrStudioG2084P2020)
	vcall(vctx1, vctx1SetStreamCS1, uintptr(c.vp), 0, dxgiColorSpaceRGBFullG2084P2020)
	return nil
}
