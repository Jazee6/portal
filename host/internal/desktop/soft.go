//go:build darwin || windows

package desktop

import (
	"context"
	"errors"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"portal.vuiki.com/host/internal/openh264"
)

// OpenH264 软件编码：没有可用的硬件编码器时（Windows 上没有 H.264 MFT，包括没有 Media Foundation 的 N 版；
// macOS 上 VideoToolbox 打不开 H.264），H.264 改由 OpenH264 编码（见 openh264 包）。只编 H.264：AV1 与 HDR 都要求硬件。

const (
	// 软件编码的尺寸与帧率上限：M4 上 1080p 一帧约 7 ms，较慢的 CPU 要慢几倍，按 1080p30 封顶。
	softMaxPixels = 1920 * 1080
	softMaxFPS    = 30
	// softLoadWait 是打开采集时等库加载（第一次要下载）的最长时间，超时这次打开失败，Hub 稍后重试。
	softLoadWait = 10 * time.Second
)

var (
	// softOff：用户用 --no-openh264 停用了 OpenH264（许可要求用户能控制是否使用）。
	softOff atomic.Bool
	// softForced：PORTAL_OPENH264=1 时有硬件编码器也用 OpenH264（测试用）。
	softForced = os.Getenv("PORTAL_OPENH264") == "1"

	softMu sync.Mutex
	// softNotify 在第一次加载成功（err 为 nil）或加载失败时调用；softNoted 记下已经通知过的结果，同样的结果不重复通知。
	// softErr 是最近一次加载失败的原因（成功后清空）：回调注册得晚时（Windows 在 NewSource 里就开始加载）补发。
	softNotify func(err error)
	softNoted  = map[bool]bool{}
	softErr    error
	// softLoading 是正在进行的加载（下载可能要数秒，不随某次打开超时而中断）。
	softLoading chan struct{}
	softLib     *openh264.Lib
)

// SetOpenH264 设置是否允许使用 OpenH264（默认允许），要在 NewSource 之前调用。
func SetOpenH264(on bool) { softOff.Store(!on) }

// OnOpenH264 设置 OpenH264 第一次加载成功（err 为 nil）或加载失败时的回调，在新的 goroutine 上调用。
func OnOpenH264(f func(err error)) {
	softMu.Lock()
	defer softMu.Unlock()
	softNotify = f
	switch {
	case softLib != nil:
		softNoteLocked(nil)
	case softErr != nil:
		softNoteLocked(softErr)
	}
}

// softNoteLocked 通知一次加载结果（同样的结果只通知一次）；还没有回调时不记，等注册时补发。调用时持有 softMu。
func softNoteLocked(err error) {
	if softNotify == nil || softNoted[err == nil] {
		return
	}
	softNoted[err == nil] = true
	go softNotify(err)
}

// softDone 记下一次加载的结果。
func softDone(lib *openh264.Lib, err error) {
	softMu.Lock()
	defer softMu.Unlock()
	softLoading = nil
	if err == nil {
		softLib, softErr = lib, nil
	} else {
		softErr = err
	}
	softNoteLocked(err)
}

// softAllowed 报告本机能否用 OpenH264：没有被停用，且 Cisco 提供了这个平台的二进制。
func softAllowed() bool { return !softOff.Load() && openh264.Available() }

// prefetchSoft 在后台加载 OpenH264（第一次要下载），让第一次打开采集不用等下载。
func prefetchSoft() {
	if softAllowed() {
		go func() { _, _ = loadSoft(context.Background()) }()
	}
}

// loadSoft 加载 OpenH264，ctx 只决定等多久：加载本身在后台继续，下次调用接着等。
func loadSoft(ctx context.Context) (*openh264.Lib, error) {
	softMu.Lock()
	if softLib != nil {
		softMu.Unlock()
		return softLib, nil
	}
	if softLoading == nil {
		done := make(chan struct{})
		softLoading = done
		go func() {
			lib, err := openh264.Load(context.Background())
			softDone(lib, err)
			close(done)
		}()
	}
	done := softLoading
	softMu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	softMu.Lock()
	defer softMu.Unlock()
	if softLib == nil {
		return nil, errors.New("desktop: OpenH264 is not available")
	}
	return softLib, nil
}

// softSize 把编码尺寸缩到 softMaxPixels 以内（保持宽高比，取偶数）。
func softSize(w, h int) (int, int) {
	if w*h <= softMaxPixels {
		return w &^ 1, h &^ 1
	}
	s := math.Sqrt(float64(softMaxPixels) / float64(w*h))
	return int(float64(w)*s) &^ 1, int(float64(h)*s) &^ 1
}

// softEncoder 是一路 OpenH264 编码。各方法不能并发调用。
type softEncoder struct {
	enc  *openh264.Encoder
	w, h int
	// u、v 是 NV12 色度平面拆出来的 I420 平面。
	u, v  []byte
	start time.Time
	// rate、fps 是编码器当前的码率与帧率。
	rate, fps int
}

func newSoftEncoder(w, h, bitRate, fps int) (*softEncoder, error) {
	ctx, cancel := context.WithTimeout(context.Background(), softLoadWait)
	defer cancel()
	lib, err := loadSoft(ctx)
	if err != nil {
		return nil, err
	}
	fps = min(max(fps, 1), softMaxFPS)
	enc, err := lib.NewEncoder(openh264.Config{Width: w, Height: h, BitRate: bitRate, FPS: fps})
	if err != nil {
		return nil, err
	}
	return &softEncoder{enc: enc, w: w, h: h, u: make([]byte, w*h/4), v: make([]byte, w*h/4), start: time.Now(), rate: bitRate, fps: fps}, nil
}

// encodeNV12 编码一帧 NV12（y、uv 两个平面，各自的行距），key 时编成关键帧。编码器为守住码率丢掉这一帧时 ok 为假。
// 返回的 Sample 只填了 Data、Keyframe、Encoded。
func (e *softEncoder) encodeNV12(y []byte, yStride int, uv []byte, uvStride int, key bool, captured time.Time) (smp Sample, ok bool, err error) {
	cw, ch := e.w/2, e.h/2
	if len(uv) < uvStride*(ch-1)+e.w {
		return Sample{}, false, errors.New("desktop: NV12 chroma plane too small")
	}
	for r := range ch {
		row := uv[r*uvStride : r*uvStride+e.w]
		u, v := e.u[r*cw:(r+1)*cw], e.v[r*cw:(r+1)*cw]
		for c := range cw {
			u[c], v[c] = row[2*c], row[2*c+1]
		}
	}
	if key {
		e.enc.ForceKeyframe()
	}
	if captured.IsZero() {
		captured = time.Now()
	}
	f, err := e.enc.Encode(y, e.u, e.v, yStride, cw, captured.Sub(e.start).Milliseconds())
	if err != nil {
		return Sample{}, false, err
	}
	if f.Skipped || len(f.Data) == 0 {
		return Sample{}, false, nil
	}
	return Sample{Data: f.Data, Keyframe: f.Keyframe, Encoded: time.Now()}, true, nil
}

// setRate 修改码率与帧率（帧率不超过 softMaxFPS），没有变化时不调用编码器。
func (e *softEncoder) setRate(bitRate, fps int) {
	fps = min(max(fps, 1), softMaxFPS)
	if bitRate == e.rate && fps == e.fps {
		return
	}
	if e.enc.SetRate(bitRate, fps) == nil {
		e.rate, e.fps = bitRate, fps
	}
}

func (e *softEncoder) close() { e.enc.Close() }
