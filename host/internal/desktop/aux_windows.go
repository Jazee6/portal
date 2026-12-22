//go:build windows

package desktop

import (
	"errors"
	"fmt"
	"time"
	"unsafe"
)

// 4:4:4 色度辅助码流的 Windows 实现（布局见 auxstream.go）：画面静止、主码流补完后，从最新的 BGRA 画面（GPU 路径为 copyTex，
// HDR 时已经色调映射过；CPU 路径为暂存纹理）回读一次，在 CPU 上换算出辅助帧，交给第二个编码器（同一种编码、系统内存输入），
// 之后按补清的规则重新编码同一辅助帧若干次。每次静止通常只回读、换算一次，所以不走零拷贝。

// auxSnapshotHook 在每次换算出辅助帧后调用（诊断用，见 TestWinAux）。
var auxSnapshotHook func(aux []byte, w, h int)

// Aux 报告支持色度辅助码流（OpenH264 不编辅助码流）。
func (winSource) Aux() bool { return !useSoft() }

// SetAux 只记下要求，由采集循环在下一轮生效。
func (s *winStream) SetAux(on bool) { s.wantAux.Store(on) }

// syncAux 按要求开关补清的辅助阶段；关掉时一并关闭辅助编码器。
func (s *winStream) syncAux(c *capture) {
	if err := c.auxBroken(time.Now()); err != nil && !s.auxFailed.Swap(true) {
		s.setErr(fmt.Errorf("desktop: chroma auxiliary stream disabled: %w", err))
	}
	on := s.wantAux.Load() && c.auxOK && !s.auxFailed.Load()
	s.refine.setAux(time.Now(), on)
	if !on {
		c.closeAux()
	}
}

// auxStuck 是辅助编码器多久没取走一帧后认为它卡住了。
const auxStuck = 2 * time.Second

// auxBroken 返回辅助编码器不能再用的原因：它异步工作，停止或持续出错时提交并不报错。
func (c *capture) auxBroken(now time.Time) error {
	if c.auxEnc == nil {
		c.auxBusy = time.Time{}
		return nil
	}
	if err := c.auxEnc.failing(); err != nil {
		return err
	}
	switch {
	case !c.auxEnc.Busy():
		c.auxBusy = time.Time{}
	case c.auxBusy.IsZero():
		c.auxBusy = now
	case now.Sub(c.auxBusy) > auxStuck:
		return errors.New("encoder stopped taking frames")
	}
	return nil
}

// refineAux 编一帧色度辅助帧（补清的辅助阶段）。出错时这一路之后不再编辅助码流。
func (s *winStream) refineAux(c *capture, key bool, now time.Time) {
	if err := c.emitAux(key, now); err != nil {
		s.auxFailed.Store(true)
		s.setErr(fmt.Errorf("desktop: chroma auxiliary stream disabled: %w", err))
		s.refine.retry(now, now)
		s.syncAux(c)
		return
	}
	s.mu.Lock()
	s.diag.AuxFrames++
	s.mu.Unlock()
}

// emitAux 编一帧辅助帧：关键帧或画面有过小块变化时先回读最新画面重新换算。辅助编码器在第一次用到时打开。
func (c *capture) emitAux(key bool, at time.Time) error {
	if c.auxEnc == nil {
		aw, ah := c.ow, auxHeight(c.oh)
		enc, err := newEncoder(c.codec, aw, ah, rateConfig{bitRate: c.enc.bitRate, fps: c.fps, buffer: c.buffer}, encoderPrefer, c.auxOut, nil, 0)
		if err != nil {
			return err
		}
		enc.SetRate(c.enc.bitRate, c.enc.curFPS)
		c.auxEnc, c.auxBuf = enc, make([]byte, aw*ah*3/2)
		key = true
	}
	if key || c.auxStale {
		if err := c.readAux(); err != nil {
			return err
		}
		c.auxStale = false
		if auxSnapshotHook != nil {
			auxSnapshotHook(c.auxBuf, c.ow, c.oh)
		}
	}
	c.auxEnc.EncodeAt(c.auxBuf, key, at)
	return nil
}

// readAux 回读最新的 BGRA 画面，换算出辅助帧写进 c.auxBuf。
func (c *capture) readAux() error {
	src := c.staging
	if c.gpu {
		// GPU 路径的 staging 是 NV12（或没有），另建一张 BGRA 暂存纹理。
		if c.auxStaging == 0 {
			t, err := c.texture(c.w, c.h, dxgiFormatBGRA, d3d11UsageStaging, 0, d3d11CPUAccessRead)
			if err != nil {
				return err
			}
			c.auxStaging = t
		}
		vcall(c.ctx, ctxCopyResource, uintptr(c.auxStaging), uintptr(c.copyTex))
		src = c.auxStaging
	}
	var m mappedSubresource
	if err := check("Map", vcall(c.ctx, ctxMap, uintptr(src), 0, d3d11MapRead, 0, uintptr(unsafe.Pointer(&m)))); err != nil {
		return err
	}
	defer vcall(c.ctx, ctxUnmap, uintptr(src), 0)
	pitch := int(m.RowPitch)
	bgraToAux(c.auxBuf, c.ow, c.oh, unsafe.Slice((*byte)(cPtr(m.Data)), pitch*c.h), c.w, c.h, pitch)
	return nil
}

// closeAux 关闭辅助编码器并释放暂存纹理。
func (c *capture) closeAux() {
	if c.auxEnc != nil {
		c.auxEnc.Close()
		c.auxEnc = nil
	}
	c.auxBuf = nil
	releaseAll(&c.auxStaging)
}
