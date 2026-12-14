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
	mtEnter                 = 3 // ID3D10Multithread::Enter
	mtLeave                 = 4 // ID3D10Multithread::Leave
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

// protectDevice 打开设备的多线程保护：异步 MFT 会在自己的线程上使用设备。返回 ID3D10Multithread（可能为 0），
// 用来把连续多步的上下文操作（设置管线再绘制、视频处理再 Flush）包成一段（见 lockDevice）：
// 多线程保护只保证单次调用，MFT 可能插在中间改掉上下文状态。
func protectDevice(dev com) com {
	mt, err := dev.query(&iidID3D10Multithread)
	if err != nil {
		return 0
	}
	vcall(mt, mtSetProtected, 1)
	return mt
}

// lockDevice 进入设备的临界区，返回离开的函数。临界区里不能调用编码器（它可能等自己的线程用设备）。
func (c *capture) lockDevice() func() {
	if c.mt == 0 {
		return func() {}
	}
	vcall(c.mt, mtEnter)
	return func() { vcall(c.mt, mtLeave) }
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

// zcSlot 是池里的一张 NV12 纹理，连同视频处理器的输出视图和包着它的缓冲。每次提交都新建一个样本包住缓冲：
// 复用同一个样本时，编码器（驱动）写在样本上的属性会带到下一帧。
type zcSlot struct {
	tex, view, buf com
	// bufRefs 是空闲时缓冲的引用计数：编码器释放样本（样本持有缓冲）与缓冲之后回到这个值。
	bufRefs uintptr
}

func (s *zcSlot) free() bool { return refCount(s.buf) == s.bufRefs }

func (s *zcSlot) release() { releaseAll(&s.view, &s.buf, &s.tex) }

// sample 新建一个包着这张纹理缓冲的样本。
func (s *zcSlot) sample() (com, error) {
	var smp com
	r, _, _ := procMFCreateSample.Call(uintptr(unsafe.Pointer(&smp)))
	if err := check("MFCreateSample", r); err != nil {
		return 0, err
	}
	vcall(smp, 42, uintptr(s.buf))
	return smp, nil
}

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
	var smp com
	if smp, s.buf, err = textureSampleBuf(s.tex); err != nil {
		s.release()
		return nil, err
	}
	smp.release()
	s.bufRefs = refCount(s.buf)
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
	s, err := c.freeSlot()
	if err != nil {
		return err
	}
	smp, err := s.sample()
	if err != nil {
		return err
	}
	if err := c.convertGPU(s); err != nil {
		smp.release()
		return err
	}
	c.enc.EncodeSample(smp, key, captured) // 接管 smp 的引用
	return nil
}

// convertGPU 在设备临界区里把最新画面（HDR 时先色调映射）转进 s 的纹理。
func (c *capture) convertGPU(s *zcSlot) error {
	defer c.lockDevice()()
	if c.dirty && c.shaded() {
		c.toneMap(c.display)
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
	return nil
}
