package openh264

import "unsafe"

// OpenH264 2.7.0 的 C 接口（codec/api/wels/codec_api.h、codec_app_def.h、codec_def.h）。
// Go 结构体与 C 的布局一致（各平台都是自然对齐，没有用到 long），abi_test.go 用 clang 算出的大小与偏移核对。

const (
	// EUsageType
	screenContentRealTime = 1
	// RC_MODES
	rcBitrateMode = 1
	// ECOMPLEXITY_MODE
	lowComplexity = 0
	// EParameterSetStrategy
	constantID = 0
	// SliceModeEnum
	smSingleSlice = 0
	smFixedSlcNum = 1
	// EProfileIdc
	proBaseline = 66
	// EVideoFormatType
	videoFormatI420 = 23
	// EVideoFrameType
	frameTypeInvalid = 0
	frameTypeIDR     = 1
	frameTypeSkip    = 4
	// ENCODER_OPTION
	optionFrameRate  = 4
	optionBitrate    = 5
	optionMaxBitrate = 6
	optionTraceLevel = 25
	// LAYER_NUM
	spatialLayerAll = 4

	maxSpatialLayers = 4
	maxLayersOfFrame = 128
	maxSlices        = 35 // MAX_SLICES_NUM_TMP
)

// vtable 下标（ISVCEncoderVtbl）。
const (
	vInitialize = iota
	vInitializeExt
	vGetDefaultParams
	vUninitialize
	vEncodeFrame
	vEncodeParameterSets
	vForceIntraFrame
	vSetOption
	vGetOption
)

type sliceArgument struct {
	SliceMode           uint32
	SliceNum            uint32
	SliceMbNum          [maxSlices]uint32
	SliceSizeConstraint uint32
}

type spatialLayerConfig struct {
	VideoWidth, VideoHeight           int32
	FrameRate                         float32
	SpatialBitrate, MaxSpatialBitrate int32
	ProfileIdc, LevelIdc              int32
	DLayerQp                          int32
	SliceArgument                     sliceArgument
	VideoSignalTypePresent            bool
	VideoFormat                       uint8
	FullRange                         bool
	ColorDescriptionPresent           bool
	ColorPrimaries                    uint8
	TransferCharacteristics           uint8
	ColorMatrix                       uint8
	AspectRatioPresent                bool
	AspectRatio                       int32
	AspectRatioExtWidth               uint16
	AspectRatioExtHeight              uint16
}

type encParamExt struct {
	UsageType                 int32
	PicWidth, PicHeight       int32
	TargetBitrate             int32
	RCMode                    int32
	MaxFrameRate              float32
	TemporalLayerNum          int32
	SpatialLayerNum           int32
	SpatialLayers             [maxSpatialLayers]spatialLayerConfig
	ComplexityMode            int32
	IntraPeriod               uint32
	NumRefFrame               int32
	SpsPpsIDStrategy          int32
	PrefixNalAddingCtrl       bool
	EnableSSEI                bool
	SimulcastAVC              bool
	PaddingFlag               int32
	EntropyCodingModeFlag     int32
	EnableFrameSkip           bool
	MaxBitrate                int32
	MaxQp, MinQp              int32
	MaxNalSize                uint32
	EnableLongTermReference   bool
	LTRRefNum                 int32
	LtrMarkPeriod             uint32
	MultipleThreadIdc         uint16
	UseLoadBalancing          bool
	LoopFilterDisableIdc      int32
	LoopFilterAlphaC0Offset   int32
	LoopFilterBetaOffset      int32
	EnableDenoise             bool
	EnableBackgroundDetection bool
	EnableAdaptiveQuant       bool
	EnableFrameCroppingFlag   bool
	EnableSceneChangeDetect   bool
	IsLosslessLink            bool
	FixRCOverShoot            bool
	IdrBitrateRatio           int32
	PsnrY, PsnrU, PsnrV       bool
}

type sourcePicture struct {
	ColorFormat         int32
	Stride              [4]int32
	Data                [4]unsafe.Pointer
	PicWidth, PicHeight int32
	TimeStamp           int64
	PsnrY, PsnrU, PsnrV bool
}

type layerBSInfo struct {
	TemporalID, SpatialID, QualityID uint8
	FrameType                        int32
	LayerType                        uint8
	SubSeqID                         int32
	NalCount                         int32
	NalLengthInByte                  uintptr // int*，编码器的内存
	BsBuf                            uintptr // unsigned char*，编码器的内存
	Psnr                             [3]float32
}

type frameBSInfo struct {
	LayerNum         int32
	LayerInfo        [maxLayersOfFrame]layerBSInfo
	FrameType        int32
	FrameSizeInBytes int32
	TimeStamp        int64
}

type bitrateInfo struct {
	Layer   int32
	Bitrate int32
}

type codecVersion struct {
	Major, Minor, Revision, Reserved uint32
}
