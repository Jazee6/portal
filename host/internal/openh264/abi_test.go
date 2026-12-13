package openh264

import (
	"testing"
	"unsafe"
)

// 期望值由 clang 编译 OpenH264 2.7.0 的头文件得到（arm64；x86_64 与 Windows x64 同为自然对齐，布局相同）。
func TestLayout(t *testing.T) {
	var p encParamExt
	var l spatialLayerConfig
	var s sourcePicture
	var b layerBSInfo
	var f frameBSInfo
	cases := []struct {
		name      string
		got, want uintptr
	}{
		{"sizeof SEncParamExt", unsafe.Sizeof(p), 924},
		{"sizeof SSpatialLayerConfig", unsafe.Sizeof(l), 200},
		{"sizeof SSliceArgument", unsafe.Sizeof(l.SliceArgument), 152},
		{"sizeof SSourcePicture", unsafe.Sizeof(s), 80},
		{"sizeof SLayerBSInfo", unsafe.Sizeof(b), 56},
		{"sizeof SFrameBSInfo", unsafe.Sizeof(f), 7192},
		{"sizeof SBitrateInfo", unsafe.Sizeof(bitrateInfo{}), 8},
		{"SEncParamExt.sSpatialLayers", unsafe.Offsetof(p.SpatialLayers), 32},
		{"SEncParamExt.iComplexityMode", unsafe.Offsetof(p.ComplexityMode), 832},
		{"SEncParamExt.bEnableFrameSkip", unsafe.Offsetof(p.EnableFrameSkip), 860},
		{"SEncParamExt.iMaxBitrate", unsafe.Offsetof(p.MaxBitrate), 864},
		{"SEncParamExt.iMultipleThreadIdc", unsafe.Offsetof(p.MultipleThreadIdc), 892},
		{"SEncParamExt.iLoopFilterDisableIdc", unsafe.Offsetof(p.LoopFilterDisableIdc), 896},
		{"SEncParamExt.bEnableDenoise", unsafe.Offsetof(p.EnableDenoise), 908},
		{"SEncParamExt.iIdrBitrateRatio", unsafe.Offsetof(p.IdrBitrateRatio), 916},
		{"SEncParamExt.bPsnrV", unsafe.Offsetof(p.PsnrV), 922},
		{"SSpatialLayerConfig.sSliceArgument", unsafe.Offsetof(l.SliceArgument), 32},
		{"SSpatialLayerConfig.bVideoSignalTypePresent", unsafe.Offsetof(l.VideoSignalTypePresent), 184},
		{"SSpatialLayerConfig.eAspectRatio", unsafe.Offsetof(l.AspectRatio), 192},
		{"SSpatialLayerConfig.sAspectRatioExtHeight", unsafe.Offsetof(l.AspectRatioExtHeight), 198},
		{"SSourcePicture.pData", unsafe.Offsetof(s.Data), 24},
		{"SSourcePicture.iPicWidth", unsafe.Offsetof(s.PicWidth), 56},
		{"SSourcePicture.uiTimeStamp", unsafe.Offsetof(s.TimeStamp), 64},
		{"SLayerBSInfo.eFrameType", unsafe.Offsetof(b.FrameType), 4},
		{"SLayerBSInfo.iSubSeqId", unsafe.Offsetof(b.SubSeqID), 12},
		{"SLayerBSInfo.pNalLengthInByte", unsafe.Offsetof(b.NalLengthInByte), 24},
		{"SLayerBSInfo.pBsBuf", unsafe.Offsetof(b.BsBuf), 32},
		{"SLayerBSInfo.rPsnr", unsafe.Offsetof(b.Psnr), 40},
		{"SFrameBSInfo.sLayerInfo", unsafe.Offsetof(f.LayerInfo), 8},
		{"SFrameBSInfo.eFrameType", unsafe.Offsetof(f.FrameType), 7176},
		{"SFrameBSInfo.iFrameSizeInBytes", unsafe.Offsetof(f.FrameSizeInBytes), 7180},
		{"SFrameBSInfo.uiTimeStamp", unsafe.Offsetof(f.TimeStamp), 7184},
	}
	for _, c := range cases {
		if c.got != c.want {
			t.Errorf("%s = %d, want %d", c.name, c.got, c.want)
		}
	}
}
