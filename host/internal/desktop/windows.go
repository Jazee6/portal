//go:build windows

package desktop

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows：DXGI Desktop Duplication 采集 → D3D11 视频处理器缩放并转成 NV12（失败时回落到 CPU 转换）→ 硬件 MFT 接受
// DXGI 设备管理器时直接送纹理（零拷贝，见 zerocopy_windows.go），否则回读系统内存 → Media Foundation H.264 / AV1。Desktop Duplication 的画面里没有光标，光标的形状与位置单独推送，由浏览器绘制（见 ADR-0009）。
// HDR 显示器的 FP16 画面先在 GPU 上色调映射成 SDR（见 hdr_windows.go）。所有 D3D 调用都在同一个锁定的系统线程上。已知限制：旋转的显示器未处理；UAC / 锁屏的安全桌面采集不到（期间画面停住）。

const (
	d3dDriverTypeUnknown       = 0
	d3d11CreateDeviceBGRA      = 0x20
	d3d11CreateDeviceVideo     = 0x800
	d3d11SDKVersion            = 7
	dxgiFormatBGRA             = 87
	dxgiFormatNV12             = 103
	d3d11UsageDefault          = 0
	d3d11UsageStaging          = 3
	d3d11BindRenderTarget      = 0x20
	d3d11CPUAccessRead         = 0x20000
	d3d11MapRead               = 1
	vpViewDimensionTexture2D   = 1
	vpColorSpaceYCbCr709Studio = 0x4 | 1<<4 // YCbCr_Matrix = BT.709，Nominal_Range = 16–235
	acquireIdle                = 100 * time.Millisecond
	openTimeout                = 15 * time.Second
)

// 方法序号（见 mingw-w64 头文件）。
const (
	factoryEnumAdapters1 = 12
	adapterEnumOutputs   = 7
	outputGetDesc        = 7
	output1Duplicate     = 22
	dupGetDesc           = 7
	dupAcquireNextFrame  = 8
	dupGetDirtyRects     = 9
	dupGetMoveRects      = 10
	dupGetPointerShape   = 11
	dupReleaseFrame      = 14
	devCreateTexture2D   = 5
	ctxMap               = 14
	ctxUnmap             = 15
	ctxCopyResource      = 47
	vdevCreateVP         = 4
	vdevCreateInputView  = 8
	vdevCreateOutputView = 9
	vdevCreateEnumerator = 10
	vctxSetOutputTarget  = 13
	vctxSetOutputCS      = 15
	vctxSetStreamFormat  = 27
	vctxSetStreamCS      = 28
	vctxSetStreamSource  = 30
	vctxSetStreamDest    = 31
	vctxSetStreamAuto    = 37
	vctxBlt              = 53
)

type dxgiOutputDesc struct {
	DeviceName [32]uint16
	Desktop    rect
	Attached   int32
	Rotation   uint32
	Monitor    uintptr
}

type outduplDesc struct {
	Width, Height, RefreshNum, RefreshDen, Format, ScanlineOrdering, Scaling uint32
	Rotation                                                                 uint32
	InSystemMemory                                                           int32
}

type outduplFrameInfo struct {
	LastPresentTime        int64
	LastMouseUpdateTime    int64
	AccumulatedFrames      uint32
	RectsCoalesced         int32
	ProtectedContentMasked int32
	PointerX, PointerY     int32
	PointerVisible         int32
	TotalMetadataSize      uint32
	PointerShapeSize       uint32
}

type pointerShapeInfo struct {
	Type, Width, Height, Pitch uint32
	HotX, HotY                 int32
}

type texture2DDesc struct {
	Width, Height, MipLevels, ArraySize, Format, SampleCount, SampleQuality, Usage, BindFlags, CPUAccessFlags, MiscFlags uint32
}

type mappedSubresource struct {
	Data                 uintptr
	RowPitch, DepthPitch uint32
}

type vpContentDesc struct {
	InputFrameFormat          uint32
	InRateNum, InRateDen      uint32
	InputWidth, InputHeight   uint32
	OutRateNum, OutRateDen    uint32
	OutputWidth, OutputHeight uint32
	Usage                     uint32
}

type vpViewDesc struct{ A, B, C, D uint32 }

type vpStream struct {
	Enable                                          int32
	OutputIndex, InputFrameOrField, Past, Future    uint32
	_                                               uint32
	PastSurfaces                                    uintptr
	Input                                           com
	FutureSurfaces, PastRight, InputRight, FutRight uintptr
}

// ===== Source =====

type winSource struct{}

var (
	av1Once  sync.Once
	av1Avail bool
)

// AV1 报告本机是否有硬件 AV1 编码器（第一次调用时探测）。
func (winSource) AV1() bool {
	av1Once.Do(func() { av1Avail = loadMF() == nil && probeEncoder(CodecAV1) })
	return av1Avail
}

var (
	sdrHEVCOnce  sync.Once
	sdrHEVCAvail bool
)

// HEVC 报告本机是否有接受 NV12 的硬件 HEVC 编码器（SDR 的 HEVC Main，见 ADR-0012；第一次调用时探测）。
func (winSource) HEVC() bool {
	sdrHEVCOnce.Do(func() { sdrHEVCAvail = loadMF() == nil && probeEncoder(CodecHEVC) })
	return sdrHEVCAvail
}

var (
	softOnce sync.Once
	softWin  bool
)

// useSoft 报告 H.264 是否改用 OpenH264（见 soft.go）：PORTAL_OPENH264=1，或者没有 Media Foundation（N 版）、
// 列不出任何 H.264 MFT（连微软的软件编码器都没有）。第一次调用时探测。
func useSoft() bool {
	softOnce.Do(func() {
		if !softAllowed() {
			return
		}
		if softForced || loadMF() != nil {
			softWin = true
			return
		}
		defer comThread()()
		list := enumEncoders(CodecH264)
		for _, info := range list {
			info.act.release()
		}
		softWin = len(list) == 0
	})
	return softWin
}

// NewSource 返回本机的 Desktop 实现。没有 D3D11 时返回 ErrUnsupported；没有 Media Foundation（Windows N 版本）时
// 只能用 OpenH264，停用了它（--no-openh264）也返回 ErrUnsupported。
func NewSource() (Source, error) {
	if err := loadD3D(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	if err := loadMF(); err != nil && !softAllowed() {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	dpiAware()
	ds, err := (winSource{}).Displays()
	if err != nil || len(ds) == 0 {
		return nil, fmt.Errorf("%w: no display (%v)", ErrUnsupported, err)
	}
	if useSoft() {
		prefetchSoft()
	}
	return winSource{}, nil
}

// eachOutput 遍历所有显示器输出；fn 返回 true 时停止，并把 adapter 与 output 的引用交给 fn 的调用方（不释放）。
func eachOutput(fn func(adapter, output com, d *dxgiOutputDesc) bool) error {
	defer comThread()()
	var factory com
	r, _, _ := procCreateDXGIFactory1.Call(uintptr(unsafe.Pointer(&iidIDXGIFactory1)), uintptr(unsafe.Pointer(&factory)))
	if err := check("CreateDXGIFactory1", r); err != nil {
		return err
	}
	defer factory.release()
	for i := uintptr(0); ; i++ {
		var adapter com
		if vcall(factory, factoryEnumAdapters1, i, uintptr(unsafe.Pointer(&adapter))) != sOK {
			return nil
		}
		for j := uintptr(0); ; j++ {
			var output com
			if vcall(adapter, adapterEnumOutputs, j, uintptr(unsafe.Pointer(&output))) != sOK {
				break
			}
			var d dxgiOutputDesc
			vcall(output, outputGetDesc, uintptr(unsafe.Pointer(&d)))
			if d.Attached != 0 && fn(adapter, output, &d) {
				return nil
			}
			output.release()
		}
		adapter.release()
	}
}

func (winSource) Displays() ([]Display, error) {
	var out []Display
	err := eachOutput(func(_, _ com, d *dxgiOutputDesc) bool {
		out = append(out, Display{
			ID:      windows.UTF16ToString(d.DeviceName[:]),
			Name:    fmt.Sprintf("Display %d", len(out)+1),
			Width:   int(d.Desktop.Right - d.Desktop.Left),
			Height:  int(d.Desktop.Bottom - d.Desktop.Top),
			Primary: d.Desktop.Left == 0 && d.Desktop.Top == 0,
		})
		return false
	})
	return out, err
}

// findOutput 找到显示器所属的 adapter 与 output（已持有引用）。
func findOutput(id string) (adapter, output com, err error) {
	err = eachOutput(func(a, o com, d *dxgiOutputDesc) bool {
		if windows.UTF16ToString(d.DeviceName[:]) == id {
			adapter, output = a, o
			return true
		}
		return false
	})
	if err == nil && output == 0 {
		err = fmt.Errorf("desktop: display %q not found", id)
	}
	return adapter, output, err
}

// ===== Stream =====

// 诊断用的开关：encoderPrefer 只用名字包含它的编码器；forceCPUConvert 不用 GPU 视频处理器；
// snapshotHook 收到每一帧送进编码器的 NV12；hevcScenario 让 HEVC 也设 ScenarioInfo = DisplayRemoting（对比用）。
var (
	encoderPrefer   string
	forceCPUConvert bool
	hevcScenario    bool
	snapshotHook    func(nv12 []byte, w, h int)
	// zeroCopyOff 关闭 GPU 零拷贝（PORTAL_ZEROCOPY=0，对比 CPU 占用用）。
	zeroCopyOff = os.Getenv("PORTAL_ZEROCOPY") == "0"
)

type winStream struct {
	display string
	cfg     StreamConfig
	out     func(Sample)
	key     atomic.Bool
	// wantRate、wantFPS 是 SetRate 要求的码率与帧率，由采集循环取用。
	wantRate atomic.Int64
	wantFPS  atomic.Int32
	// noZeroCopy：零拷贝路径持续出错过，这一路之后只走系统内存。
	noZeroCopy atomic.Bool
	// wantAux 是 SetAux 的要求；auxFailed：辅助编码器打不开或编码出错过，这一路之后不再编辅助码流。
	wantAux   atomic.Bool
	auxFailed atomic.Bool
	// refine 安排静止补清（见 refine.go），由采集循环按 due 轮询。
	refine *refiner
	start  chan struct{}
	quit   chan struct{}
	done   chan struct{}
	once   sync.Once

	mu   sync.Mutex
	diag captureDiag
}

// captureDiag 是诊断计数。
type captureDiag struct {
	Size, Output      string
	GPU               bool
	Encoder           string
	Acquired, Emitted int
	Rebuilds          int
	BitRate, FPS      int // 当前的码率与帧率上限
	LastErr           string
	Format            uint32  // Desktop Duplication 的像素格式：87 = BGRA，10 = FP16（HDR）
	HDR               bool    // 是否走了 HDR 色调映射
	White             float32 // SDR 白点（scRGB，1.0 = 80 尼特）
	HDRNote           string  // HDR 相关的回落原因
	ZeroCopy          bool    // 纹理直接送进编码器
	ZeroCopyNote      string  // 没有用零拷贝的原因
	SlotsBusy         int     // 纹理都在编码器手里、延后出帧的次数
	Refined           int     // 静止补清帧数
	AuxFrames         int     // 色度辅助帧数
	Convert, Total    durations
}

type durations []time.Duration

func (d *durations) add(v time.Duration) {
	if len(*d) < 4096 {
		*d = append(*d, v)
	}
}

func (winSource) Open(displayID string, cfg StreamConfig, out func(Sample)) (Stream, error) {
	cfg.FPS = cmp.Or(cfg.FPS, maxFPS)
	s := &winStream{display: displayID, cfg: cfg, out: out, start: make(chan struct{}), quit: make(chan struct{}), done: make(chan struct{}),
		refine: newRefiner(displayID, 0, cfg.FPS, cfg.Buffer == BufferOneFrame, nil)}
	s.wantFPS.Store(int32(cfg.FPS))
	ready := make(chan error, 1)
	go s.run(ready)
	select {
	case err := <-ready:
		if err != nil {
			<-s.done
			return nil, err
		}
	case <-time.After(openTimeout):
		s.Close()
		return nil, captureError(errors.New("open timed out"))
	}
	close(s.start)
	return s, nil
}

func (s *winStream) Keyframe() { s.key.Store(true) }

// SetRate 只记下要求，由采集循环在下一轮生效。帧率不超过打开时的上限。
func (s *winStream) SetRate(bitRate, fps int) {
	s.wantRate.Store(int64(bitRate))
	s.wantFPS.Store(int32(min(fps, s.cfg.FPS)))
}

func (s *winStream) Close() {
	s.once.Do(func() { close(s.quit) })
	<-s.done
}

func (s *winStream) setErr(err error) {
	s.mu.Lock()
	s.diag.LastErr = err.Error()
	s.mu.Unlock()
	if rateLog != nil {
		rateLog.Printf("capture error: %v", err)
	}
}

// capture 是采集线程上的全部状态。
type capture struct {
	dev, ctx, dup             com
	mt                        com // ID3D10Multithread（见 lockDevice），可能为 0
	vdev, vctx, venum, vp     com
	inView, outView           com
	copyTex, nv12Tex, staging com
	w, h, ow, oh              int
	bitRate                   int
	// fps 是帧率上限（StreamConfig.FPS）。
	fps              int
	gpu              bool
	enc              *mfEncoder
	clean            []byte
	haveImage, dirty bool
	// capturedAt 是最新画面的采集时刻（AcquireNextFrame 拿到变化的时刻）。
	capturedAt time.Time
	// cur 是最近一次推送的光标；curX、curY 是光标图像左上角在源画面中的位置。
	cur        Cursor
	curX, curY int
	shapeBuf   []byte
	// rectBuf 存放取画面时读出的移动、脏矩形；minor：最近取到的画面只有小块变化（见 minorChange）。
	rectBuf   []byte
	minor     bool
	cursorOut func(Cursor)
	display   string
	format    uint32
	hdrOn     bool // 画面是 FP16，经 hdr 色调映射到 copyTex
	pq        bool // 编 HEVC Main10：经 hdr 转成 BT.2020 PQ，视频处理器输出 P010（见 hevc_windows.go）
	hdr       hdrState
	hdrNote   string
	// zeroCopy：编码器绑定了设备管理器 mgr，纹理池 zc 里的纹理直接送进编码器。
	mgr          com
	zc           []*zcSlot
	zeroCopy     bool
	zeroCopyNote string
	// 色度辅助码流（见 aux_windows.go）：auxOK 表示编码尺寸放得下辅助帧；auxEnc 在第一次用到时打开（系统内存输入），
	// auxBuf 是辅助帧，auxStaging 是 GPU 路径回读 BGRA 用的暂存纹理。codec、buffer 是打开辅助编码器用的设置。
	auxOK      bool
	auxEnc     *mfEncoder
	auxBuf     []byte
	auxStaging com
	// auxStale：取过色度之后主码流又编了新画面。auxBusy 是辅助编码器从何时起一直没取走上一帧。
	auxStale bool
	auxBusy  time.Time
	auxOut   func(Sample)
	codec    Codec
	buffer   EncodeBuffer
}

func (s *winStream) run(ready chan<- error) {
	defer close(s.done)
	defer comThread()()
	c := &capture{}
	defer c.teardown()
	if err := c.setup(s.display, s.cfg, s.emit, s.cursor, s.zeroCopy()); err != nil {
		ready <- err
		return
	}
	s.noteSetup(c)
	ready <- nil
	select {
	case <-s.start:
	case <-s.quit:
		return
	}
	var lastEmit time.Time
	// busySince 是纹理池开始全部被占用的时刻，零表示没有。
	var busySince time.Time
	// emitErrs 是连续出帧失败（不含纹理池占满）的次数。
	emitErrs := 0
	// major：待出的画面里有大面积变化（见 minorChange）；只有小块变化时补清不重新计时。
	pending, key, major := false, true, false
	rate, encFPS := c.enc.bitRate, c.fps
	s.refine.setRate(rate, encFPS)
	for {
		select {
		case <-s.quit:
			return
		default:
		}
		// 不超过这一路的上限（已按显示器刷新率截过）。
		fps := min(int(max(s.wantFPS.Load(), 1)), c.fps)
		frameGap := time.Second / time.Duration(fps)
		s.syncAux(c)
		if r := cmp.Or(int(s.wantRate.Load()), rate); r != rate || fps != encFPS {
			c.enc.SetRate(r, fps)
			if c.auxEnc != nil {
				c.auxEnc.SetRate(r, fps)
			}
			rate, encFPS = r, fps
			s.refine.setRate(rate, fps)
			s.mu.Lock()
			s.diag.BitRate, s.diag.FPS = rate, fps
			s.mu.Unlock()
		}
		wait := acquireIdle
		if (pending || key) && c.haveImage {
			wait = max(frameGap-time.Since(lastEmit), 0)
		} else if at, ok := s.refine.due(time.Now()); ok && c.haveImage {
			// AcquireNextFrame 不会被编码输出唤醒：等补清帧输出时短间隔轮询。
			wait = min(wait, max(time.Until(at), 0))
			if s.refine.awaiting() {
				wait = min(wait, refinePoll)
			}
		}
		changed, err := c.acquire(wait)
		if err != nil {
			s.setErr(err)
			if !s.rebuild(c) {
				return
			}
			key = true
			rate, encFPS = c.enc.bitRate, c.fps // 新的编码器按档位码率与上限创建
			s.refine.setRate(rate, encFPS)
			continue
		}
		if changed {
			pending = true
			major = major || !c.minor
			c.capturedAt = time.Now()
			s.mu.Lock()
			s.diag.Acquired++
			s.mu.Unlock()
		}
		if s.key.Swap(false) {
			key = true
		}
		if (pending || key) && c.haveImage && time.Since(lastEmit) >= frameGap {
			t0 := time.Now()
			// 画面静止时只为关键帧重新编码：这一帧代表现在的画面。
			captured := time.Now()
			if pending {
				captured = c.capturedAt
			}
			conv, err := c.emit(key, captured)
			lastEmit = time.Now()
			s.mu.Lock()
			switch {
			case errors.Is(err, errSlotsBusy):
				// 纹理都还在编码器手里：下一轮再出这一帧。
				s.diag.SlotsBusy++
				if busySince.IsZero() {
					busySince = lastEmit
				}
			case err != nil:
				// 转换或提交失败：保留这一帧与关键帧请求，下一轮再试；连续失败时重建（见 unhealthy）。
				s.diag.LastErr = err.Error()
				emitErrs++
				busySince = time.Time{}
			default:
				emitErrs = 0
				// 只有小块变化（任务栏上每 110 ms 重画一次的网速监视、闪烁的文字光标，见 minorChange）时不通知补清：
				// 正在等待或进行的补清照常（补清帧重新编码最近一帧，已含这块变化），已经补完的不重新补。
				// 2026-12-19 Windows 真机：每次都按 changed 重新计时就永远等不到 refineAfter 的静止，补清一次也不触发；
				// 补完后的小块变化再重新补，又会每秒补两轮、静止时网卡实发从约 0.5 Mbps 涨到 3.5 Mbps。
				if key || major {
					s.refine.changed(lastEmit)
				}
				// 辅助阶段里主码流又出了一帧（小块变化）：下一帧辅助帧用最新画面重新取色度，否则新的亮度会配上旧的色度。
				c.auxStale = true
				pending, key, major, busySince = false, false, false, time.Time{}
				s.diag.Emitted++
				if conv > 0 {
					s.diag.Convert.add(conv)
				}
				s.diag.Total.add(lastEmit.Sub(t0))
			}
			s.mu.Unlock()
		} else if !pending && !key && c.haveImage {
			s.refineStep(c, frameGap)
		}
		// 静止补清时也要检查：那时只有补清帧在编码。
		if why := s.unhealthy(c, busySince, emitErrs); why != nil {
			if c.zeroCopy {
				s.noZeroCopy.Store(true) // 改走系统内存
			}
			s.setErr(why)
			busySince, emitErrs = time.Time{}, 0
			if !s.rebuild(c) {
				return
			}
			key = true
			rate, encFPS = c.enc.bitRate, c.fps
			s.refine.setRate(rate, encFPS)
		}
	}
}

// emitFailAfter 是连续出帧失败多少次后重建采集。
const emitFailAfter = 3

// unhealthy 返回需要重建采集的原因（nil 表示不需要）：零拷贝编码持续出错或纹理一直被占用、出帧连续失败、编码器停止工作。
// 零拷贝时由调用方改走系统内存。
func (s *winStream) unhealthy(c *capture, busySince time.Time, emitErrs int) error {
	switch {
	case c.zeroCopy && c.enc.GPUFailed():
		return fmt.Errorf("desktop: zero-copy encoding failed, using system memory: %v", c.enc.lastError())
	case c.zeroCopy && !busySince.IsZero() && time.Since(busySince) > zeroCopyStuck:
		// 编码器一直拿着所有纹理（排队太深，或者不释放样本）：画面会一直停住。
		return fmt.Errorf("desktop: zero-copy textures held by the encoder for %v, using system memory", zeroCopyStuck)
	case emitErrs >= emitFailAfter:
		return fmt.Errorf("desktop: %d frames in a row failed, rebuilding", emitErrs)
	case !c.zeroCopy && c.enc.Dead():
		return fmt.Errorf("desktop: encoder stopped, rebuilding: %v", c.enc.lastError())
	}
	return nil
}

// refinePoll 是等补清帧输出时的轮询间隔。
const refinePoll = 4 * time.Millisecond

// refineStep 到时就把最近一帧再编码一次（静止补清）。编码器还没取走上一帧、或者纹理都被占用时稍后再试。
func (s *winStream) refineStep(c *capture, frameGap time.Duration) {
	now := time.Now()
	if at, ok := s.refine.due(now); !ok || at.After(now) {
		return
	}
	// 辅助编码器卡住时只耽误辅助阶段，不挡主码流补清。
	if c.enc.Busy() || (s.refine.inAux() && c.auxEnc != nil && c.auxEnc.Busy()) {
		s.refine.delay(now, now.Add(frameGap))
		return
	}
	if aux, key := s.refine.refined(now); aux {
		s.refineAux(c, key, now)
		return
	}
	if _, err := c.emit(false, now); err != nil {
		if !errors.Is(err, errSlotsBusy) {
			s.setErr(err)
		}
		s.refine.retry(now, now.Add(frameGap))
		return
	}
	s.mu.Lock()
	s.diag.Refined++
	s.mu.Unlock()
}

func (s *winStream) emit(smp Sample) {
	smp.Refine = s.refine.output(time.Now(), len(smp.Data))
	select {
	case <-s.start:
		s.out(smp)
	default:
	}
}

// zeroCopy 报告这一路是否尝试零拷贝。
func (s *winStream) zeroCopy() bool { return !zeroCopyOff && !s.noZeroCopy.Load() }

// cursor 推送光标变化；Open 返回之前（start 关闭之前）不推送。
func (s *winStream) cursor(c Cursor) {
	if s.cfg.Cursor == nil {
		return
	}
	select {
	case <-s.start:
		s.cfg.Cursor(c)
	default:
	}
}

func (s *winStream) noteSetup(c *capture) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.diag.Size = fmt.Sprintf("%dx%d", c.w, c.h)
	s.diag.Output = fmt.Sprintf("%dx%d", c.ow, c.oh)
	s.diag.GPU = c.gpu
	s.diag.Encoder = c.enc.info.Name
	s.diag.BitRate, s.diag.FPS = c.enc.bitRate, int(s.wantFPS.Load())
	s.diag.Format, s.diag.HDR, s.diag.White, s.diag.HDRNote = c.format, c.hdrOn, c.hdr.white, c.hdrNote
	s.diag.ZeroCopy, s.diag.ZeroCopyNote = c.zeroCopy, c.zeroCopyNote
	if rateLog != nil {
		rateLog.Printf("capture setup: size=%s output=%s encoder=%q gpu=%v zeroCopy=%v note=%q hdr=%v", s.diag.Size, s.diag.Output, s.diag.Encoder, c.gpu, c.zeroCopy, c.zeroCopyNote, c.hdrOn)
	}
}

// rebuild 在采集失效（分辨率变化、桌面切换、安全桌面）后按退避重建整条管线，直到成功或关闭。
// AV1 编码器重建时打不开，就通知 Hub（之后由 Hub 关掉这一路、改用 H.264 打开）。
func (s *winStream) rebuild(c *capture) bool {
	delay := 100 * time.Millisecond
	failed := false
	for {
		c.teardown()
		*c = capture{}
		select {
		case <-s.quit:
			return false
		case <-time.After(delay):
		}
		err := c.setup(s.display, s.cfg, s.emit, s.cursor, s.zeroCopy())
		s.mu.Lock()
		s.diag.Rebuilds++
		s.mu.Unlock()
		if err == nil {
			s.noteSetup(c)
			return true
		}
		s.setErr(err)
		if cmp.Or(s.cfg.Codec, CodecH264) != CodecH264 && (errors.Is(err, errNoEncoder) || errors.Is(err, errHDRConvert)) && !failed && s.cfg.Fail != nil {
			failed = true
			s.cfg.Fail(err)
		}
		delay = min(delay*2, 2*time.Second)
	}
}

func (c *capture) setup(display string, cfg StreamConfig, out func(Sample), cursor func(Cursor), zeroCopy bool) error {
	adapter, output, err := findOutput(display)
	if err != nil {
		return captureError(err)
	}
	defer adapter.release()
	defer output.release()
	dpiAware() // DuplicateOutput1 要求按显示器感知 DPI（V2）
	c.display = display
	c.cursorOut = cursor
	// 设备必须建在显示器所属的 adapter 上（双显卡笔记本上用错 adapter 会 DXGI_ERROR_UNSUPPORTED）。
	for _, flags := range []uintptr{d3d11CreateDeviceBGRA | d3d11CreateDeviceVideo, d3d11CreateDeviceBGRA} {
		var level uint32
		r, _, _ := procD3D11CreateDevice.Call(uintptr(adapter), d3dDriverTypeUnknown, 0, flags, 0, 0, d3d11SDKVersion,
			uintptr(unsafe.Pointer(&c.dev)), uintptr(unsafe.Pointer(&level)), uintptr(unsafe.Pointer(&c.ctx)))
		if err = check("D3D11CreateDevice", r); err == nil {
			break
		}
	}
	if err != nil {
		return captureError(err)
	}
	c.mt = protectDevice(c.dev)
	// 锁屏或 UAC 的安全桌面上会拒绝访问（E_ACCESSDENIED）。
	dup1, err := c.duplicate(output, true)
	if err != nil {
		return captureError(err)
	}
	var dd outduplDesc
	vcall(c.dup, dupGetDesc, uintptr(unsafe.Pointer(&dd)))
	c.w, c.h = int(dd.Width), int(dd.Height)
	c.ow, c.oh, c.bitRate = encodeSize(cfg.Quality, cfg.HighBitRate, c.w, c.h)
	c.fps = cmp.Or(cfg.FPS, maxFPS)
	if dd.RefreshDen > 0 {
		c.fps = refreshCap(c.fps, float64(dd.RefreshNum)/float64(dd.RefreshDen))
	}
	if c.ow == 0 || c.oh == 0 {
		return fmt.Errorf("desktop: bad display size %dx%d", c.w, c.h)
	}
	soft := cmp.Or(cfg.Codec, CodecH264) == CodecH264 && useSoft()
	if soft {
		// OpenH264：按软件编码的尺寸与帧率上限，视频处理器照样在 GPU 上缩放、转 NV12。
		c.ow, c.oh = softSize(c.ow, c.oh)
		c.fps = min(c.fps, softMaxFPS)
	}
	c.format = dd.Format
	c.hdrOn = dup1 && dd.Format == dxgiFormatRGBA16F
	c.pq = cfg.Codec == CodecHEVC10
	if c.pq {
		// HDR 码流只走视频处理器；不支持时由 Hub 改用 H.264。
		if err := c.setupPQ(display); err != nil {
			return err
		}
	} else if err := c.setupGPU(); err != nil || forceCPUConvert {
		c.teardownGPU()
		if c.staging, err = c.texture(c.w, c.h, dxgiFormatBGRA, d3d11UsageStaging, 0, d3d11CPUAccessRead); err != nil {
			return err
		}
		if c.hdrOn {
			// CPU 路径下色调映射也在 GPU 上做，再整幅回读 BGRA（FP16 直接拷进 BGRA 暂存纹理会静默失败）。
			if c.copyTex, err = c.texture(c.w, c.h, dxgiFormatBGRA, d3d11UsageDefault, d3d11BindRenderTarget, 0); err != nil {
				return err
			}
		}
	} else {
		c.gpu = true
	}
	if c.hdrOn && !c.pq {
		if err := c.setupHDR(display); err != nil {
			// 退回旧的 DuplicateOutput：HDR 下过曝，但能用。
			c.hdrNote = err.Error()
			c.hdr.release()
			c.hdrOn = false
			releaseAll(&c.dup)
			if _, err := c.duplicate(output, false); err != nil {
				return captureError(err)
			}
			vcall(c.dup, dupGetDesc, uintptr(unsafe.Pointer(&dd)))
			c.format = dd.Format
			if int(dd.Width) != c.w || int(dd.Height) != c.h {
				return captureError(errors.New("display size changed during setup"))
			}
		}
	}
	c.clean = make([]byte, c.ow*c.oh*3/2*c.sampleBytes())
	codec := cmp.Or(cfg.Codec, CodecH264)
	// CBR 下的填充数据在这里就去掉（见 dropFiller）：补清按输出字节估算的欠债（refiner.output）和
	// Hub 统计的发送码率都应只算真正上线的字节。AMD 静止时填充能占码流的大半，欠债一直还不完，补清就不会开始。
	emit := out
	out = func(smp Sample) {
		smp.Data = dropFiller(codec, smp.Data)
		emit(smp)
	}
	c.codec, c.buffer, c.auxOK = codec, cfg.Buffer, auxFits(c.ow, c.oh)
	c.auxOut = func(smp Sample) {
		smp.Aux = true
		out(smp)
	}
	switch {
	case soft:
		c.zeroCopyNote = "OpenH264"
	case !zeroCopy:
		c.zeroCopyNote = "off"
	case !c.gpu:
		c.zeroCopyNote = "no video processor"
	default:
		if c.mgr, err = newDeviceManager(c.dev); err != nil {
			c.zeroCopyNote = err.Error()
		}
	}
	c.enc, err = newEncoder(codec, c.ow, c.oh, rateConfig{bitRate: c.bitRate, fps: c.fps, buffer: cfg.Buffer}, encoderPrefer, out, cfg.Fail, c.mgr)
	if err != nil {
		return err
	}
	c.zeroCopy = c.enc.gpu
	if !c.zeroCopy {
		releaseAll(&c.mgr)
		if c.enc.gpuNote != "" {
			c.zeroCopyNote = c.enc.gpuNote
		} else if c.zeroCopyNote == "" {
			c.zeroCopyNote = "no hardware encoder"
		}
	}
	return nil
}

func (c *capture) texture(w, h int, format, usage, bind, cpu uint32) (com, error) {
	d := texture2DDesc{Width: uint32(w), Height: uint32(h), MipLevels: 1, ArraySize: 1, Format: format, SampleCount: 1, Usage: usage, BindFlags: bind, CPUAccessFlags: cpu}
	var t com
	return t, check("CreateTexture2D", vcall(c.dev, devCreateTexture2D, uintptr(unsafe.Pointer(&d)), 0, uintptr(unsafe.Pointer(&t))))
}

// setupGPU 用 D3D11 视频处理器在 GPU 上缩放并转成 NV12，只回读缩放后的 NV12。
func (c *capture) setupGPU() error {
	var err error
	if c.vdev, err = c.dev.query(&iidID3D11VideoDevice); err != nil {
		return err
	}
	if c.vctx, err = c.ctx.query(&iidID3D11VideoContext); err != nil {
		return err
	}
	cd := vpContentDesc{InRateNum: uint32(c.fps), InRateDen: 1, InputWidth: uint32(c.w), InputHeight: uint32(c.h),
		OutRateNum: uint32(c.fps), OutRateDen: 1, OutputWidth: uint32(c.ow), OutputHeight: uint32(c.oh)}
	if err := check("CreateVideoProcessorEnumerator", vcall(c.vdev, vdevCreateEnumerator, uintptr(unsafe.Pointer(&cd)), uintptr(unsafe.Pointer(&c.venum)))); err != nil {
		return err
	}
	if err := check("CreateVideoProcessor", vcall(c.vdev, vdevCreateVP, uintptr(c.venum), 0, uintptr(unsafe.Pointer(&c.vp)))); err != nil {
		return err
	}
	inFormat, outFormat := uint32(dxgiFormatBGRA), c.outFormat()
	if c.pq {
		inFormat = dxgiFormatR10G10B10A2
		if err := checkVPFormats(c.venum, inFormat, outFormat); err != nil {
			return err
		}
	}
	if c.copyTex, err = c.texture(c.w, c.h, inFormat, d3d11UsageDefault, d3d11BindRenderTarget, 0); err != nil {
		return err
	}
	if c.nv12Tex, err = c.texture(c.ow, c.oh, outFormat, d3d11UsageDefault, d3d11BindRenderTarget, 0); err != nil {
		return err
	}
	if c.staging, err = c.texture(c.ow, c.oh, outFormat, d3d11UsageStaging, 0, d3d11CPUAccessRead); err != nil {
		return err
	}
	in := vpViewDesc{B: vpViewDimensionTexture2D}
	if err := check("CreateVideoProcessorInputView", vcall(c.vdev, vdevCreateInputView, uintptr(c.copyTex), uintptr(c.venum), uintptr(unsafe.Pointer(&in)), uintptr(unsafe.Pointer(&c.inView)))); err != nil {
		return err
	}
	outDesc := vpViewDesc{A: vpViewDimensionTexture2D}
	if err := check("CreateVideoProcessorOutputView", vcall(c.vdev, vdevCreateOutputView, uintptr(c.nv12Tex), uintptr(c.venum), uintptr(unsafe.Pointer(&outDesc)), uintptr(unsafe.Pointer(&c.outView)))); err != nil {
		return err
	}
	src := rect{0, 0, int32(c.w), int32(c.h)}
	dst := rect{0, 0, int32(c.ow), int32(c.oh)}
	outCS, inCS := uint32(vpColorSpaceYCbCr709Studio), uint32(0)
	vcall(c.vctx, vctxSetOutputTarget, uintptr(c.vp), 1, uintptr(unsafe.Pointer(&dst)))
	vcall(c.vctx, vctxSetOutputCS, uintptr(c.vp), uintptr(unsafe.Pointer(&outCS)))
	vcall(c.vctx, vctxSetStreamFormat, uintptr(c.vp), 0, 0)
	vcall(c.vctx, vctxSetStreamCS, uintptr(c.vp), 0, uintptr(unsafe.Pointer(&inCS)))
	vcall(c.vctx, vctxSetStreamSource, uintptr(c.vp), 0, 1, uintptr(unsafe.Pointer(&src)))
	vcall(c.vctx, vctxSetStreamDest, uintptr(c.vp), 0, 1, uintptr(unsafe.Pointer(&dst)))
	vcall(c.vctx, vctxSetStreamAuto, uintptr(c.vp), 0, 0)
	if c.pq {
		return c.setPQColorSpaces()
	}
	return nil
}

func (c *capture) teardownGPU() {
	releaseAll(&c.inView, &c.outView, &c.vp, &c.venum, &c.vctx, &c.vdev, &c.copyTex, &c.nv12Tex, &c.staging)
	c.gpu = false
}

func (c *capture) teardown() {
	if c.enc != nil {
		c.enc.Close()
		c.enc = nil
	}
	c.closeAux()
	// 编码器关闭之后才释放它可能还拿着的纹理和设备管理器。
	c.teardownZeroCopy()
	c.hdr.release()
	c.teardownGPU()
	releaseAll(&c.dup, &c.mt, &c.ctx, &c.dev)
}

// acquire 等待新画面或光标变化（最多 wait），返回画面是否有变化；光标变化只推送，不出帧。错误表示需要重建（如 DXGI_ERROR_ACCESS_LOST）。
func (c *capture) acquire(wait time.Duration) (bool, error) {
	var fi outduplFrameInfo
	var res com
	r := vcall(c.dup, dupAcquireNextFrame, uintptr(wait/time.Millisecond), uintptr(unsafe.Pointer(&fi)), uintptr(unsafe.Pointer(&res)))
	if uint32(r) == dxgiErrorWaitTimeout {
		return false, nil
	}
	if err := check("AcquireNextFrame", r); err != nil {
		return false, err
	}
	defer vcall(c.dup, dupReleaseFrame)
	defer res.release()
	changed := false
	if fi.LastPresentTime != 0 && res != 0 {
		tex, err := res.query(&iidID3D11Texture2D)
		if err != nil {
			return false, err
		}
		dst := c.copyTex
		switch {
		case c.shaded():
			dst = c.hdr.srcTex
		case !c.gpu:
			dst = c.staging
		}
		vcall(c.ctx, ctxCopyResource, uintptr(dst), uintptr(tex))
		tex.release()
		c.haveImage, c.dirty, changed = true, true, true
		c.minor = c.minorChange(fi.TotalMetadataSize)
	}
	moved := false
	if fi.LastMouseUpdateTime != 0 {
		c.cur.Visible = fi.PointerVisible != 0
		c.cur.Hidden = !c.cur.Visible && cursorHiddenOn(c.display)
		if c.cur.Visible {
			c.curX, c.curY = int(fi.PointerX), int(fi.PointerY)
		}
		moved = true
	}
	if fi.PointerShapeSize > 0 {
		if cap(c.shapeBuf) < int(fi.PointerShapeSize) {
			c.shapeBuf = make([]byte, fi.PointerShapeSize)
		}
		buf := c.shapeBuf[:fi.PointerShapeSize]
		var need uint32
		var si pointerShapeInfo
		if check("GetFramePointerShape", vcall(c.dup, dupGetPointerShape, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&need)), uintptr(unsafe.Pointer(&si)))) == nil {
			if img := parseCursor(int(si.Type), int(si.Width), int(si.Height), int(si.Pitch), buf); img != nil {
				c.cur.Shape = img.shape(int(si.HotX), int(si.HotY))
				moved = true
			}
		}
	}
	if moved && c.cursorOut != nil {
		// DXGI 给的是光标图像左上角的位置，推送的是热点位置。
		hx, hy := 0, 0
		if s := c.cur.Shape; s != nil {
			hx, hy = s.HotX, s.HotY
		}
		c.cur.X, c.cur.Y = float64(c.curX+hx)/float64(c.w), float64(c.curY+hy)/float64(c.h)
		c.cursorOut(c.cur)
	}
	return changed, nil
}

// minorChangeFrac：脏矩形总面积不超过画面的 1/minorChangeFrac 时算小块变化（4K 下约 290×290）。
const minorChangeFrac = 100

// minorChange 报告刚取到的画面是否只有小块区域变化：没有移动矩形（滚动、拖动窗口），脏矩形总面积不超过 1/minorChangeFrac。
// 读不到元数据时按大面积变化处理。必须在 ReleaseFrame 之前调用。
func (c *capture) minorChange(meta uint32) bool {
	if meta == 0 {
		return false
	}
	if cap(c.rectBuf) < int(meta) {
		c.rectBuf = make([]byte, meta)
	}
	buf := c.rectBuf[:meta]
	var need uint32
	if check("GetFrameMoveRects", vcall(c.dup, dupGetMoveRects, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&need)))) != nil || need > 0 {
		return false
	}
	if check("GetFrameDirtyRects", vcall(c.dup, dupGetDirtyRects, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&need)))) != nil {
		return false
	}
	type rect struct{ L, T, R, B int32 }
	area := 0
	for _, d := range unsafe.Slice((*rect)(unsafe.Pointer(&buf[0])), need/uint32(unsafe.Sizeof(rect{}))) {
		area += max(int(min(d.R, int32(c.w))-max(d.L, 0)), 0) * max(int(min(d.B, int32(c.h))-max(d.T, 0)), 0)
	}
	return area > 0 && area*minorChangeFrac <= c.w*c.h
}

// emit 转换（如有新画面）并编码，返回转换耗时。零拷贝时每次都从 copyTex 转换一张纹理；纹理都被占用时返回 errSlotsBusy。
func (c *capture) emit(key bool, captured time.Time) (time.Duration, error) {
	if c.zeroCopy {
		t0 := time.Now()
		err := c.emitGPU(key, captured)
		return time.Since(t0), err
	}
	var conv time.Duration
	if c.dirty {
		t0 := time.Now()
		if err := c.convert(); err != nil {
			// 不拿上一帧（或打开后还全零的缓冲，即绿屏）去编码。
			return time.Since(t0), err
		}
		c.dirty = false
		conv = time.Since(t0)
	}
	if snapshotHook != nil {
		snapshotHook(c.clean, c.ow, c.oh)
	}
	c.enc.EncodeAt(c.clean, key, captured)
	return conv, nil
}

// convert 把最新画面转换为 NV12 写进 c.clean。
func (c *capture) convert() error {
	if c.shaded() {
		c.toneMap(c.display)
		if !c.gpu {
			vcall(c.ctx, ctxCopyResource, uintptr(c.staging), uintptr(c.copyTex))
		}
	}
	if c.gpu {
		st := vpStream{Enable: 1, Input: c.inView}
		if err := check("VideoProcessorBlt", vcall(c.vctx, vctxBlt, uintptr(c.vp), uintptr(c.outView), 0, 1, uintptr(unsafe.Pointer(&st)))); err != nil {
			return err
		}
		vcall(c.ctx, ctxCopyResource, uintptr(c.staging), uintptr(c.nv12Tex))
		return c.readStaging()
	}
	var m mappedSubresource
	if err := check("Map", vcall(c.ctx, ctxMap, uintptr(c.staging), 0, d3d11MapRead, 0, uintptr(unsafe.Pointer(&m)))); err != nil {
		return err
	}
	defer vcall(c.ctx, ctxUnmap, uintptr(c.staging), 0)
	pitch := int(m.RowPitch)
	bgraToNV12(c.clean, c.ow, c.oh, unsafe.Slice((*byte)(cPtr(m.Data)), pitch*c.h), c.w, c.h, pitch)
	return nil
}

// readStaging 把 NV12（HDR 码流是 P010）暂存纹理回读进 c.clean。
func (c *capture) readStaging() error {
	var m mappedSubresource
	if err := check("Map", vcall(c.ctx, ctxMap, uintptr(c.staging), 0, d3d11MapRead, 0, uintptr(unsafe.Pointer(&m)))); err != nil {
		return err
	}
	defer vcall(c.ctx, ctxUnmap, uintptr(c.staging), 0)
	pitch, row := int(m.RowPitch), c.ow*c.sampleBytes()
	// UV 平面紧跟在 Y 平面（RowPitch × 高度）之后。
	src := unsafe.Slice((*byte)(cPtr(m.Data)), pitch*c.oh*3/2)
	for y := range c.oh * 3 / 2 {
		copy(c.clean[y*row:(y+1)*row], src[y*pitch:])
	}
	return nil
}
