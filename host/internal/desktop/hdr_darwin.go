//go:build darwin

package desktop

import (
	"errors"
	"sync"

	"github.com/ebitengine/purego/objc"
)

// macOS 的 HDR（见 ADR-0010）：ScreenCaptureKit 按 captureDynamicRange = HDRCanonicalDisplay 采集（macOS 15+），
// 像素格式 x420（10 bit 4:2:0，有限范围），色彩空间直接要 BT.2100 PQ，由 ScreenCaptureKit 做色域与传递函数的转换；
// VideoToolbox 用 HEVC Main10 硬件编码，码流的 VUI 标为 BT.2020 / PQ / BT.2020 NCL。HDR 显示器按 NSScreen 的
// maximumPotentialExtendedDynamicRangeColorComponentValue > 1 判断（外接显示器要在系统设置里打开 HDR；内建 XDR 屏总是 HDR）。

const (
	pixelFormatX420 = 0x78343230 // kCVPixelFormatType_420YpCbCr10BiPlanarVideoRange
	codecHEVC       = 0x68766331 // kCMVideoCodecType_HEVC 'hvc1'
	// scDynamicRangeHDRCanonical 是 SCCaptureDynamicRangeHDRCanonicalDisplay：与本机显示器的亮度能力无关的 HDR，适合发给别的显示器。
	scDynamicRangeHDRCanonical = 2
)

var errHDRUnsupported = errors.New("desktop: HDR capture needs macOS 15")

var (
	hdrOnce sync.Once
	hdrErr  error
	// hdrKeys 是 HDR 用到的 CFString 常量（HEVC 共用的在 hevcKeys）。
	hdrKeys  map[string]uintptr
	hdrProbe struct {
		once sync.Once
		ok   bool
	}
)

// loadHDR 加载 HDR 用到的符号（一次）。系统太旧（没有这些符号）时返回错误，macSource 报告不支持 HDR。
func loadHDR() error {
	hdrOnce.Do(func() { hdrErr = doLoadHDR() })
	return hdrErr
}

func doLoadHDR() error {
	if err := loadHEVC(); err != nil {
		return err
	}
	if _, err := framework("AppKit"); err != nil {
		return err
	}
	hdrKeys = map[string]uintptr{}
	for lib, names := range map[string][]string{
		"CoreGraphics": {"kCGColorSpaceITUR_2100_PQ"},
		"VideoToolbox": {"kVTProfileLevel_HEVC_Main10_AutoLevel", "kVTCompressionPropertyKey_ColorPrimaries",
			"kVTCompressionPropertyKey_TransferFunction", "kVTCompressionPropertyKey_YCbCrMatrix"},
		"CoreVideo": {"kCVImageBufferColorPrimaries_ITU_R_2020", "kCVImageBufferTransferFunction_SMPTE_ST_2084_PQ", "kCVImageBufferYCbCrMatrix_ITU_R_2020"},
	} {
		h, err := framework(lib)
		if err != nil {
			return err
		}
		for _, n := range names {
			v, err := symbolValue(h, n)
			if err != nil {
				return err
			}
			hdrKeys[n] = v
		}
	}
	// captureDynamicRange 从 macOS 15 起才有。
	if !objc.Send[bool](class("SCStreamConfiguration"), sel("instancesRespondToSelector:"), sel("setCaptureDynamicRange:")) {
		return errHDRUnsupported
	}
	return nil
}

// HDR 报告能否编 HDR：系统有 HDR 采集，并且能建出 HEVC Main10 的硬件编码会话（探测一次）。
func (macSource) HDR() bool {
	hdrProbe.once.Do(func() {
		if loadHDR() != nil {
			return
		}
		s := &macStream{hevc: true, hdr: true, fpsCap: maxFPS}
		if s.createEncoder(640, 360, 1_000_000) == nil {
			hdrProbe.ok = true
			vtCompressionSessionInvalidate(s.session)
			cfRelease(s.session)
		}
	})
	return hdrProbe.ok
}

// HDRDisplay 报告显示器现在能否显示 HDR（EDR 的潜在上限大于 1）。
func (macSource) HDRDisplay(displayID string) bool {
	if loadHDR() != nil {
		return false
	}
	hdr := false
	withPool(func() {
		screens := class("NSScreen").Send(sel("screens"))
		key := class("NSString").Send(sel("stringWithUTF8String:"), "NSScreenNumber\x00")
		for i := range int(screens.Send(sel("count"))) {
			sc := screens.Send(sel("objectAtIndex:"), uintptr(i))
			num := sc.Send(sel("deviceDescription")).Send(sel("objectForKey:"), key)
			if num == 0 || goString(num.Send(sel("stringValue"))) != displayID {
				continue
			}
			hdr = objc.Send[float64](sc, sel("maximumPotentialExtendedDynamicRangeColorComponentValue")) > 1
			return
		}
	})
	return hdr
}

// setHDRProperties 把编码会话设为 HEVC Main10、BT.2020 PQ。
func setHDRProperties(session uintptr) {
	set := func(key, v string) { vtSessionSetProperty(session, hdrKeys[key], hdrKeys[v]) }
	set("kVTCompressionPropertyKey_ColorPrimaries", "kCVImageBufferColorPrimaries_ITU_R_2020")
	set("kVTCompressionPropertyKey_TransferFunction", "kCVImageBufferTransferFunction_SMPTE_ST_2084_PQ")
	set("kVTCompressionPropertyKey_YCbCrMatrix", "kCVImageBufferYCbCrMatrix_ITU_R_2020")
}

// configureHDRCapture 让 ScreenCaptureKit 输出 BT.2100 PQ 的 x420 画面。
func configureHDRCapture(cfg objc.ID) {
	cfg.Send(sel("setCaptureDynamicRange:"), uintptr(scDynamicRangeHDRCanonical))
	cfg.Send(sel("setPixelFormat:"), uint32(pixelFormatX420))
	cfg.Send(sel("setColorSpaceName:"), objc.ID(hdrKeys["kCGColorSpaceITUR_2100_PQ"]))
}
