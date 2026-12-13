//go:build windows

package desktop

import (
	"errors"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// GPU 零拷贝：硬件 MFT 绑定 DXGI 设备管理器（与采集共用一个 D3D11 设备），视频处理器把画面直接转成 NV12 纹理，
// 纹理包成样本送进编码器，不再回读系统内存。编码器不接受设备管理器（软件 MFT、属于另一块显卡的 MFT）时走系统内存路径；
// 运行中持续出错时关掉零拷贝、重建管线。PORTAL_ZEROCOPY=0 关闭零拷贝（对比用）。

var (
	procMFCreateDXGIDeviceManager = modMFPlat.NewProc("MFCreateDXGIDeviceManager")
	procMFCreateDXGISurfaceBuffer = modMFPlat.NewProc("MFCreateDXGISurfaceBuffer")

	iidID3D10Multithread = windows.GUID{Data1: 0x9b7e4e00, Data2: 0x342c, Data3: 0x4106, Data4: [8]byte{0xa1, 0x9f, 0x4f, 0x27, 0x04, 0xf6, 0x89, 0xf0}}
)

const (
	mftMessageSetD3DManager = 2 // MFT_MESSAGE_SET_D3D_MANAGER
	dxgiMgrResetDevice      = 7 // IMFDXGIDeviceManager::ResetDevice
	mtSetProtected          = 5 // ID3D10Multithread::SetMultithreadProtected
	bufSetCurrentLength     = 6 // IMFMediaBuffer::SetCurrentLength
	bufGetMaxLength         = 7 // IMFMediaBuffer::GetMaxLength
	ctxFlush                = 111
	// zeroCopySlots 是纹理池的上限：编码器还拿着的纹理不能覆盖，全部被占用时这一帧延后。
	zeroCopySlots = 6
	// zeroCopyFailAfter 是零拷贝路径上编码器连续出错多少次后改走系统内存。
	zeroCopyFailAfter = 5
	// zeroCopyStuck：纹理全部被编码器占用超过这么久，也改走系统内存。
	zeroCopyStuck = time.Second
)

// errSlotsBusy 表示纹理池里的纹理都还在编码器手里。
var errSlotsBusy = errors.New("desktop: all zero-copy textures in use")

// protectDevice 打开设备的多线程保护：异步 MFT 会在自己的线程上使用设备。
func protectDevice(dev com) {
	if mt, err := dev.query(&iidID3D10Multithread); err == nil {
		vcall(mt, mtSetProtected, 1)
		mt.release()
	}
}

// newDeviceManager 创建绑定 dev 的 DXGI 设备管理器。
func newDeviceManager(dev com) (com, error) {
	var token uint32
	var mgr com
	r, _, _ := procMFCreateDXGIDeviceManager.Call(uintptr(unsafe.Pointer(&token)), uintptr(unsafe.Pointer(&mgr)))
	if err := check("MFCreateDXGIDeviceManager", r); err != nil {
		return 0, err
	}
	if err := check("ResetDevice", vcall(mgr, dxgiMgrResetDevice, uintptr(dev), uintptr(token))); err != nil {
		mgr.release()
		return 0, err
	}
	return mgr, nil
}

// textureSampleBuf 把一张 GPU 纹理包成 IMFSample（不复制像素），同时返回其中的缓冲（调用方各持有一个引用）。
func textureSampleBuf(tex com) (s, buf com, err error) {
	r, _, _ := procMFCreateDXGISurfaceBuffer.Call(uintptr(unsafe.Pointer(&iidID3D11Texture2D)), uintptr(tex), 0, 0, uintptr(unsafe.Pointer(&buf)))
	if err := check("MFCreateDXGISurfaceBuffer", r); err != nil {
		return 0, 0, err
	}
	var n uint32
	if check("GetMaxLength", vcall(buf, bufGetMaxLength, uintptr(unsafe.Pointer(&n)))) == nil {
		vcall(buf, bufSetCurrentLength, uintptr(n))
	}
	r, _, _ = procMFCreateSample.Call(uintptr(unsafe.Pointer(&s)))
	if err := check("MFCreateSample", r); err != nil {
		buf.release()
		return 0, 0, err
	}
	vcall(s, 42, uintptr(buf))
	return s, buf, nil
}

// textureSample 把一张 GPU 纹理包成 IMFSample。
func textureSample(tex com) (com, error) {
	s, buf, err := textureSampleBuf(tex)
	buf.release()
	return s, err
}

// refCount 返回对象当前的引用计数（AddRef 再 Release 的返回值）。
func refCount(c com) uintptr {
	vcall(c, 1)
	return vcall(c, 2)
}

// zcSlot 是池里的一张 NV12 纹理，连同视频处理器的输出视图和包着它的样本。
type zcSlot struct {
	tex, view, sample, buf com
	// sampleRefs、bufRefs 是空闲时的引用计数：编码器释放样本与缓冲之后回到这个值。
	sampleRefs, bufRefs uintptr
}

func (s *zcSlot) free() bool {
	return refCount(s.sample) == s.sampleRefs && refCount(s.buf) == s.bufRefs
}

func (s *zcSlot) release() { releaseAll(&s.view, &s.sample, &s.buf, &s.tex) }

// freeSlot 返回一张编码器没在用的纹理，需要时新建（最多 zeroCopySlots 张）。
func (c *capture) freeSlot() (*zcSlot, error) {
	for _, s := range c.zc {
		if s.free() {
			return s, nil
		}
	}
	if len(c.zc) >= zeroCopySlots {
		return nil, errSlotsBusy
	}
	s := &zcSlot{}
	var err error
	if s.tex, err = c.texture(c.ow, c.oh, c.outFormat(), d3d11UsageDefault, d3d11BindRenderTarget|d3d11BindShaderResource, 0); err != nil {
		if s.tex, err = c.texture(c.ow, c.oh, c.outFormat(), d3d11UsageDefault, d3d11BindRenderTarget, 0); err != nil {
			return nil, err
		}
	}
	desc := vpViewDesc{A: vpViewDimensionTexture2D}
	if err = check("CreateVideoProcessorOutputView", vcall(c.vdev, vdevCreateOutputView, uintptr(s.tex), uintptr(c.venum), uintptr(unsafe.Pointer(&desc)), uintptr(unsafe.Pointer(&s.view)))); err != nil {
		s.release()
		return nil, err
	}
	if s.sample, s.buf, err = textureSampleBuf(s.tex); err != nil {
		s.release()
		return nil, err
	}
	s.sampleRefs, s.bufRefs = refCount(s.sample), refCount(s.buf)
	c.zc = append(c.zc, s)
	return s, nil
}

func (c *capture) teardownZeroCopy() {
	for _, s := range c.zc {
		s.release()
	}
	c.zc = nil
	releaseAll(&c.mgr)
}

// emitGPU 把最新画面经视频处理器转进一张空闲纹理，直接送进编码器。画面静止时（关键帧请求）同样从 copyTex 重新转换。
func (c *capture) emitGPU(key bool, captured time.Time) error {
	if c.dirty && c.shaded() {
		c.toneMap(c.display)
	}
	s, err := c.freeSlot()
	if err != nil {
		return err
	}
	st := vpStream{Enable: 1, Input: c.inView}
	if err := check("VideoProcessorBlt", vcall(c.vctx, vctxBlt, uintptr(c.vp), uintptr(s.view), 0, 1, uintptr(unsafe.Pointer(&st)))); err != nil {
		return err
	}
	vcall(c.ctx, ctxFlush)
	c.dirty = false
	if snapshotHook != nil {
		// 诊断：回读送进编码器的这一帧。
		vcall(c.ctx, ctxCopyResource, uintptr(c.staging), uintptr(s.tex))
		if c.readStaging() == nil {
			snapshotHook(c.clean, c.ow, c.oh)
		}
	}
	vcall(s.sample, 1) // 编码器的引用，提交后由它释放
	c.enc.EncodeSample(s.sample, key, captured)
	return nil
}
