//go:build darwin

package desktop

import (
	"sync"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// macOS 的 HEVC：VideoToolbox 硬件编码，SDR 用 Main（8 bit，沿用 420v 采集，见 ADR-0012），HDR 用 Main10（见 hdr_darwin.go）。

var (
	hevcOnce sync.Once
	hevcErr  error
	// hevcKeys 是 HEVC 用到的 CFString 常量；cmHEVCParameterSet 同 H.264 的版本。
	hevcKeys           map[string]uintptr
	cmHEVCParameterSet func(fd, index uintptr, ptr *uintptr, size *uintptr, count *uintptr, nalHeaderLen *int32) int32
	hevcProbe          struct {
		once sync.Once
		ok   bool
	}
)

// loadHEVC 加载 HEVC 编码用到的符号（一次）。
func loadHEVC() error {
	hevcOnce.Do(func() { hevcErr = doLoadHEVC() })
	return hevcErr
}

func doLoadHEVC() error {
	if err := loadMac(); err != nil {
		return err
	}
	vt, err := framework("VideoToolbox")
	if err != nil {
		return err
	}
	hevcKeys = map[string]uintptr{}
	for _, n := range []string{"kVTProfileLevel_HEVC_Main_AutoLevel", "kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder",
		"kVTVideoEncoderSpecification_EnableLowLatencyRateControl"} {
		v, err := symbolValue(vt, n)
		if err != nil {
			return err
		}
		hevcKeys[n] = v
	}
	cm, err := framework("CoreMedia")
	if err != nil {
		return err
	}
	purego.RegisterLibFunc(&cmHEVCParameterSet, cm, "CMVideoFormatDescriptionGetHEVCParameterSetAtIndex")
	return nil
}

// HEVC 报告能否编 SDR 的 HEVC：能建出 HEVC Main 的硬件编码会话（探测一次）。
func (macSource) HEVC() bool {
	hevcProbe.once.Do(func() {
		if loadHEVC() != nil {
			return
		}
		s := &macStream{hevc: true, fpsCap: maxFPS}
		if s.createEncoder(640, 360, 1_000_000) == nil {
			hevcProbe.ok = true
			vtCompressionSessionInvalidate(s.session)
			cfRelease(s.session)
		}
	})
	return hevcProbe.ok
}

// hevcEncoderSpec 返回 HEVC 编码会话的编码器规格：要求硬件编码（不用软件 HEVC），并开低延迟码率控制。
func hevcEncoderSpec() objc.ID {
	keys := [2]objc.ID{objc.ID(hevcKeys["kVTVideoEncoderSpecification_RequireHardwareAcceleratedVideoEncoder"]), objc.ID(hevcKeys["kVTVideoEncoderSpecification_EnableLowLatencyRateControl"])}
	vals := [2]objc.ID{objc.ID(kCFBooleanTrue), objc.ID(kCFBooleanTrue)}
	return class("NSDictionary").Send(sel("dictionaryWithObjects:forKeys:count:"), &vals[0], &keys[0], uintptr(len(keys)))
}
