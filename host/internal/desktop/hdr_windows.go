//go:build windows

package desktop

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// HDR：显示器开了 HDR 时桌面是 scRGB（FP16，线性，1.0 = 80 尼特），旧的 DuplicateOutput 直接截断成 8 位，画面过曝。
// 这时改用 IDXGIOutput5::DuplicateOutput1 拿 FP16 画面，用一个全屏三角形的像素着色器除以“SDR 内容亮度”对应的白点、
// 编码成 sRGB，写进 BGRA 纹理；之后与 SDR 完全相同（视频处理器或 CPU 转 NV12）。高于 SDR 白点的高光被截断。
// 着色器在运行时用系统自带的 d3dcompiler_47.dll 编译。任何一步失败都回落到旧的 DuplicateOutput（过曝但能用）。
//
// 编 HEVC Main10（HDR，见 ADR-0010）时改用另一个像素着色器：FP16（或 SDR 桌面的 BGRA）转成 BT.2020 PQ，写进 10 位 RGB 纹理，
// 再由视频处理器转成 P010（见 hevc_windows.go）。SDR 白点按 BT.2408 放在 203 尼特，高光按同样的比例缩放。

const (
	dxgiFormatRGBA16F                    = 10
	d3d11BindShaderResource              = 0x8
	d3d11BindConstantBuffer              = 0x4
	d3dTopologyTriangleList              = 4
	d3dCompileOptimizationLevel3         = 1 << 15
	output5DuplicateOutput1              = 26
	devCreateBuffer                      = 3
	devCreateShaderResourceView          = 7
	devCreateRenderTargetView            = 9
	devCreateVertexShader                = 12
	devCreatePixelShader                 = 15
	ctxPSSetShaderResources              = 8
	ctxPSSetShader                       = 9
	ctxVSSetShader                       = 11
	ctxDraw                              = 13
	ctxPSSetConstantBuffers              = 16
	ctxIASetInputLayout                  = 17
	ctxIASetPrimitiveTopology            = 24
	ctxOMSetRenderTargets                = 33
	ctxRSSetViewports                    = 44
	ctxUpdateSubresource                 = 48
	blobGetBufferPointer                 = 3
	blobGetBufferSize                    = 4
	whiteRecheck                         = 2 * time.Second
	defaultSDRWhite              float32 = 2.5 // 查询失败时假定 SDR 白点是 200 尼特
	pqSDRWhite                   float32 = 203 // HDR 码流里 SDR 白点的亮度（尼特，BT.2408）
)

var (
	modD3DCompiler                  = windows.NewLazySystemDLL("d3dcompiler_47.dll")
	procD3DCompile                  = modD3DCompiler.NewProc("D3DCompile")
	procGetDisplayConfigBufferSizes = modUser32.NewProc("GetDisplayConfigBufferSizes")
	procQueryDisplayConfig          = modUser32.NewProc("QueryDisplayConfig")
	procDisplayConfigGetDeviceInfo  = modUser32.NewProc("DisplayConfigGetDeviceInfo")
	iidIDXGIOutput5                 = windows.GUID{Data1: 0x80a07424, Data2: 0xab52, Data3: 0x42eb, Data4: [8]byte{0x83, 0x3c, 0x0c, 0x42, 0xfd, 0x28, 0x2d, 0x98}}
	forceLegacyDuplication          bool // 诊断用：不用 DuplicateOutput1（HDR 下即旧的过曝画面）
)

const toneMapHLSL = `
Texture2D<float4> src : register(t0);
cbuffer params : register(b0) { float k; float srgbIn; float2 pad; };

float4 vs(uint id : SV_VertexID) : SV_Position {
	float2 p = float2((id << 1) & 2, id & 2);
	return float4(p * float2(2, -2) + float2(-1, 1), 0, 1);
}

float4 ps(float4 pos : SV_Position) : SV_Target {
	float3 c = saturate(src.Load(int3(pos.xy, 0)).rgb * k);
	float3 lo = c * 12.92;
	float3 hi = 1.055 * pow(c, 1.0 / 2.4) - 0.055;
	return float4(c <= 0.0031308 ? lo : hi, 1);
}

// pq：线性 BT.709（scRGB 或解码后的 sRGB）乘 k 得到尼特，转 BT.2020 原色，按 SMPTE ST 2084 编码。
float4 pq(float4 pos : SV_Position) : SV_Target {
	float3 c = src.Load(int3(pos.xy, 0)).rgb;
	if (srgbIn > 0) {
		c = saturate(c);
		c = c <= 0.04045 ? c / 12.92 : pow((c + 0.055) / 1.055, 2.4);
	}
	float3x3 to2020 = float3x3(0.6274, 0.3293, 0.0433, 0.0691, 0.9195, 0.0114, 0.0164, 0.0880, 0.8956);
	float3 y = saturate(max(mul(to2020, c), 0) * k / 10000);
	float3 p = pow(y, 0.1593017578125);
	return float4(pow((0.8359375 + 18.8515625 * p) / (1 + 18.6875 * p), 78.84375), 1);
}
`

type bufferDesc struct {
	ByteWidth, Usage, BindFlags, CPUAccessFlags, MiscFlags, StructureByteStride uint32
}

type subresourceData struct {
	SysMem                  unsafe.Pointer // Go 的内存：用指针类型，GC 才知道它被引用
	SysMemPitch, SlicePitch uint32
}

type viewport struct{ X, Y, W, H, MinDepth, MaxDepth float32 }

// DISPLAYCONFIG_* 结构（wingdi.h）。
type dcHeader struct {
	Type, Size  uint32
	AdapterLow  uint32
	AdapterHigh int32
	ID          uint32
}

type dcSourceName struct {
	Header dcHeader
	Name   [32]uint16
}

type dcWhiteLevel struct {
	Header dcHeader
	Level  uint32
}

type dcPathInfo struct {
	SrcAdapterLow                           uint32
	SrcAdapterHigh                          int32
	SrcID, SrcMode, SrcFlags                uint32
	TgtAdapterLow                           uint32
	TgtAdapterHigh                          int32
	TgtID, TgtMode, Tech, Rotation, Scaling uint32
	RefreshNum, RefreshDen, ScanLine        uint32
	TargetAvailable                         int32
	TgtFlags, Flags                         uint32
}

type dcModeInfo [64]byte

// sdrWhiteLevel 返回显示器“SDR 内容亮度”对应的 scRGB 值（1.0 = 80 尼特）。
func sdrWhiteLevel(display string) (float32, error) {
	const qdcOnlyActivePaths = 2
	const errInsufficientBuffer = 122
	for range 3 {
		var np, nm uint32
		if r, _, _ := procGetDisplayConfigBufferSizes.Call(qdcOnlyActivePaths, uintptr(unsafe.Pointer(&np)), uintptr(unsafe.Pointer(&nm))); r != 0 {
			return 0, fmt.Errorf("GetDisplayConfigBufferSizes: %w", syscall.Errno(r))
		}
		if np == 0 || nm == 0 {
			return 0, errors.New("no active display path")
		}
		paths, modes := make([]dcPathInfo, np), make([]dcModeInfo, nm)
		r, _, _ := procQueryDisplayConfig.Call(qdcOnlyActivePaths, uintptr(unsafe.Pointer(&np)), uintptr(unsafe.Pointer(&paths[0])),
			uintptr(unsafe.Pointer(&nm)), uintptr(unsafe.Pointer(&modes[0])), 0)
		if r == errInsufficientBuffer {
			continue
		}
		if r != 0 {
			return 0, fmt.Errorf("QueryDisplayConfig: %w", syscall.Errno(r))
		}
		for _, p := range paths[:np] {
			sn := dcSourceName{Header: dcHeader{Type: 1, Size: uint32(unsafe.Sizeof(dcSourceName{})), AdapterLow: p.SrcAdapterLow, AdapterHigh: p.SrcAdapterHigh, ID: p.SrcID}}
			if r, _, _ := procDisplayConfigGetDeviceInfo.Call(uintptr(unsafe.Pointer(&sn))); r != 0 || windows.UTF16ToString(sn.Name[:]) != display {
				continue
			}
			wl := dcWhiteLevel{Header: dcHeader{Type: 11, Size: uint32(unsafe.Sizeof(dcWhiteLevel{})), AdapterLow: p.TgtAdapterLow, AdapterHigh: p.TgtAdapterHigh, ID: p.TgtID}}
			if r, _, _ := procDisplayConfigGetDeviceInfo.Call(uintptr(unsafe.Pointer(&wl))); r != 0 {
				return 0, fmt.Errorf("GET_SDR_WHITE_LEVEL: %w", syscall.Errno(r))
			}
			return max(float32(wl.Level)/1000, 1), nil
		}
		return 0, fmt.Errorf("display %q has no active path", display)
	}
	return 0, errors.New("QueryDisplayConfig: display config kept changing")
}

var toneMap struct {
	once       sync.Once
	vs, ps, pq []byte
	err        error
}

// toneMapShaders 编译（一次）色调映射着色器，返回顶点着色器、SDR 与 PQ 两个像素着色器。
func toneMapShaders() (vs, ps, pq []byte, err error) {
	toneMap.once.Do(func() {
		if toneMap.err = modD3DCompiler.Load(); toneMap.err != nil {
			return
		}
		if toneMap.vs, toneMap.err = compileShader(toneMapHLSL, "vs", "vs_4_0"); toneMap.err != nil {
			return
		}
		if toneMap.ps, toneMap.err = compileShader(toneMapHLSL, "ps", "ps_4_0"); toneMap.err != nil {
			return
		}
		toneMap.pq, toneMap.err = compileShader(toneMapHLSL, "pq", "ps_4_0")
	})
	return toneMap.vs, toneMap.ps, toneMap.pq, toneMap.err
}

func compileShader(src, entry, target string) ([]byte, error) {
	s := []byte(src)
	e, t := append([]byte(entry), 0), append([]byte(target), 0)
	var code, msgs com
	r, _, _ := procD3DCompile.Call(uintptr(unsafe.Pointer(&s[0])), uintptr(len(s)), 0, 0, 0, uintptr(unsafe.Pointer(&e[0])),
		uintptr(unsafe.Pointer(&t[0])), d3dCompileOptimizationLevel3, 0, uintptr(unsafe.Pointer(&code)), uintptr(unsafe.Pointer(&msgs)))
	defer releaseAll(&code, &msgs)
	if err := check("D3DCompile "+entry, r); err != nil {
		if msgs != 0 {
			return nil, fmt.Errorf("%w: %s", err, blobBytes(msgs))
		}
		return nil, err
	}
	return blobBytes(code), nil
}

func blobBytes(b com) []byte {
	p, n := vcall(b, blobGetBufferPointer), vcall(b, blobGetBufferSize)
	if p == 0 || n == 0 {
		return nil
	}
	return slices.Clone(unsafe.Slice((*byte)(cPtr(p)), n))
}

// hdrState 是 HDR 色调映射用到的 D3D 对象。
type hdrState struct {
	srcTex, srv, rtv, vs, ps, cbuf com
	white                          float32
	whiteAt                        time.Time
}

func (h *hdrState) release() {
	releaseAll(&h.srv, &h.rtv, &h.vs, &h.ps, &h.cbuf, &h.srcTex)
}

// duplicate 建立 Desktop Duplication。允许 HDR 时用 DuplicateOutput1 并接受 FP16，桌面是 SDR 时系统仍给 BGRA。
// dup1 报告是否用上了 DuplicateOutput1：旧的 DuplicateOutput 在 HDR 桌面上 GetDesc 仍报 FP16，
// 实际给的却是 8 位 BGRA，按 FP16 拷贝会静默失败、画面全黑，所以只有 dup1 为真时才能信 GetDesc 的格式。
func (c *capture) duplicate(output com, allowHDR bool) (dup1 bool, err error) {
	if allowHDR && !forceLegacyDuplication {
		if output5, err := output.query(&iidIDXGIOutput5); err == nil {
			formats := [2]uint32{dxgiFormatRGBA16F, dxgiFormatBGRA}
			r := vcall(output5, output5DuplicateOutput1, uintptr(c.dev), 0, uintptr(len(formats)), uintptr(unsafe.Pointer(&formats[0])), uintptr(unsafe.Pointer(&c.dup)))
			output5.release()
			if check("DuplicateOutput1", r) == nil {
				return true, nil
			}
			c.dup = 0
		}
	}
	output1, err := output.query(&iidIDXGIOutput1)
	if err != nil {
		return false, err
	}
	defer output1.release()
	return false, check("DuplicateOutput", vcall(output1, output1Duplicate, uintptr(c.dev), uintptr(unsafe.Pointer(&c.dup))))
}

// setupHDR 准备源纹理与着色器，输出写进 c.copyTex（必须已创建）。SDR 码流：源是 FP16，输出 BGRA；
// HDR 码流（c.pq）：源是 FP16，桌面不是 HDR 时是 BGRA，输出 10 位 RGB。
func (c *capture) setupHDR(display string) error {
	vsCode, psCode, pqCode, err := toneMapShaders()
	if err != nil {
		return err
	}
	if c.pq {
		psCode = pqCode
	}
	h := &c.hdr
	srcFormat := uint32(dxgiFormatRGBA16F)
	if !c.hdrOn {
		srcFormat = dxgiFormatBGRA
	}
	if h.srcTex, err = c.texture(c.w, c.h, srcFormat, d3d11UsageDefault, d3d11BindShaderResource, 0); err != nil {
		return err
	}
	if err := check("CreateShaderResourceView", vcall(c.dev, devCreateShaderResourceView, uintptr(h.srcTex), 0, uintptr(unsafe.Pointer(&h.srv)))); err != nil {
		return err
	}
	if err := check("CreateRenderTargetView", vcall(c.dev, devCreateRenderTargetView, uintptr(c.copyTex), 0, uintptr(unsafe.Pointer(&h.rtv)))); err != nil {
		return err
	}
	if err := check("CreateVertexShader", vcall(c.dev, devCreateVertexShader, uintptr(unsafe.Pointer(&vsCode[0])), uintptr(len(vsCode)), 0, uintptr(unsafe.Pointer(&h.vs)))); err != nil {
		return err
	}
	if err := check("CreatePixelShader", vcall(c.dev, devCreatePixelShader, uintptr(unsafe.Pointer(&psCode[0])), uintptr(len(psCode)), 0, uintptr(unsafe.Pointer(&h.ps)))); err != nil {
		return err
	}
	h.white, h.whiteAt = defaultSDRWhite, time.Now()
	if !c.hdrOn {
		h.white = 1 // BGRA：1.0 就是 SDR 白
	} else if w, err := sdrWhiteLevel(display); err == nil {
		h.white = w
	} else {
		c.hdrNote = err.Error()
	}
	params := c.shaderParams()
	bd := bufferDesc{ByteWidth: uint32(unsafe.Sizeof(params)), Usage: d3d11UsageDefault, BindFlags: d3d11BindConstantBuffer}
	init := subresourceData{SysMem: unsafe.Pointer(&params)}
	err = check("CreateBuffer", vcall(c.dev, devCreateBuffer, uintptr(unsafe.Pointer(&bd)), uintptr(unsafe.Pointer(&init)), uintptr(unsafe.Pointer(&h.cbuf))))
	runtime.KeepAlive(&params)
	return err
}

// shaderParams 是着色器的常量：SDR 码流把 SDR 白点映射到 1.0；HDR 码流把它映射到 pqSDRWhite 尼特。
func (c *capture) shaderParams() [4]float32 {
	if !c.pq {
		return [4]float32{1 / c.hdr.white}
	}
	srgb := float32(0)
	if !c.hdrOn {
		srgb = 1
	}
	return [4]float32{pqSDRWhite / c.hdr.white, srgb}
}

// shaded 报告画面是否先经过着色器（HDR 桌面，或者编 HDR 码流）。
func (c *capture) shaded() bool { return c.hdrOn || c.pq }

// toneMap 把源画面经着色器写进 c.copyTex。HDR 桌面上每隔几秒重查 SDR 白点（用户可能拖了“SDR 内容亮度”）。
func (c *capture) toneMap(display string) {
	h := &c.hdr
	if c.hdrOn && time.Since(h.whiteAt) > whiteRecheck {
		h.whiteAt = time.Now()
		if w, err := sdrWhiteLevel(display); err == nil && w != h.white {
			h.white = w
			params := c.shaderParams()
			vcall(c.ctx, ctxUpdateSubresource, uintptr(h.cbuf), 0, 0, uintptr(unsafe.Pointer(&params)), 0, 0)
		}
	}
	vp := viewport{W: float32(c.w), H: float32(c.h), MaxDepth: 1}
	vcall(c.ctx, ctxIASetInputLayout, 0)
	vcall(c.ctx, ctxIASetPrimitiveTopology, d3dTopologyTriangleList)
	vcall(c.ctx, ctxVSSetShader, uintptr(h.vs), 0, 0)
	vcall(c.ctx, ctxPSSetShader, uintptr(h.ps), 0, 0)
	vcall(c.ctx, ctxPSSetShaderResources, 0, 1, uintptr(unsafe.Pointer(&h.srv)))
	vcall(c.ctx, ctxPSSetConstantBuffers, 0, 1, uintptr(unsafe.Pointer(&h.cbuf)))
	vcall(c.ctx, ctxOMSetRenderTargets, 1, uintptr(unsafe.Pointer(&h.rtv)), 0)
	vcall(c.ctx, ctxRSSetViewports, 1, uintptr(unsafe.Pointer(&vp)))
	vcall(c.ctx, ctxDraw, 3, 0)
	// 解除绑定，下一帧 CopyResource 写源纹理、视频处理器读 copyTex 时不冲突。
	var none com
	vcall(c.ctx, ctxOMSetRenderTargets, 0, 0, 0)
	vcall(c.ctx, ctxPSSetShaderResources, 0, 1, uintptr(unsafe.Pointer(&none)))
}
