package desktop

import (
	"sync/atomic"
	"testing"
	"time"
)

// auxSource 在 flakySource 之上支持色度辅助码流，打开的 Stream 记下 SetAux。
type auxSource struct {
	flakySource
	last atomic.Pointer[auxStream]
}

type auxStream struct {
	*flakyStream
	on atomic.Bool
}

func (s *auxStream) SetAux(on bool) { s.on.Store(on) }

func (a *auxSource) Aux() bool { return true }

func (a *auxSource) Open(id string, cfg StreamConfig, out func(Sample)) (Stream, error) {
	s, err := a.flakySource.Open(id, cfg, out)
	if err != nil {
		return nil, err
	}
	as := &auxStream{flakyStream: s.(*flakyStream)}
	a.last.Store(as)
	return as, nil
}

func TestHubAuxFollowsSettingsAndViewers(t *testing.T) {
	src := &auxSource{}
	h := NewHub(src)
	defer h.Close()
	if !h.AuxSupported() {
		t.Fatal("AuxSource 应报告支持")
	}
	a, b := &countWriter{}, &countWriter{}
	auxA, auxB := &countWriter{}, &countWriter{}
	if err := h.Attach("1", a); err != nil {
		t.Fatal(err)
	}
	if err := h.Attach("1", b); err != nil {
		t.Fatal(err)
	}
	eventually(t, "打开采集", func() bool { return src.last.Load() != nil })
	s := src.last.Load()
	// 有观看者打开了辅助轨，但没开 4:4:4：不编。
	h.SetAux(a, auxA)
	if s.on.Load() {
		t.Fatal("没开 4:4:4 时不应编辅助码流")
	}
	h.SetSettings(StreamSettings{Chroma444: true})
	eventually(t, "按新设置重新打开", func() bool { return src.last.Load() != s })
	s = src.last.Load()
	eventually(t, "打开辅助码流", s.on.Load)
	// 辅助帧只写给打开了辅助轨的观看者，不写进主视频轨。
	s.out(Sample{Data: []byte{1}, Keyframe: true})
	flush(t, h)
	na, nb := a.count(), b.count()
	at := time.Now()
	s.out(Sample{Data: []byte{2}, Aux: true, Captured: at})
	flush(t, h)
	if auxA.count() != 1 || auxB.count() != 0 {
		t.Fatalf("辅助帧：A 的辅助轨 %d 帧、B 的 %d 帧", auxA.count(), auxB.count())
	}
	if !auxA.at.Equal(at) {
		t.Fatalf("辅助帧应带编码它的时刻：%v", auxA.at)
	}
	if a.count() != na || b.count() != nb {
		t.Fatal("辅助帧不应写进主视频轨")
	}
	// 唯一打开辅助轨的观看者离开：关掉。
	h.Detach("1", a)
	if s.on.Load() {
		t.Fatal("没有观看者要辅助码流时应关掉")
	}
	// 还在的观看者打开：再打开。
	h.SetAux(b, auxB)
	if !s.on.Load() {
		t.Fatal("观看者打开辅助轨后应打开")
	}
	h.SetAux(b, nil)
	if s.on.Load() {
		t.Fatal("观看者关闭辅助轨后应关掉")
	}
}

// 平台不支持时（如 macOS）SetAux 不起作用。
func TestHubAuxUnsupported(t *testing.T) {
	src := &flakySource{}
	h := NewHub(src)
	defer h.Close()
	if h.AuxSupported() {
		t.Fatal("没有实现 AuxSource 时不应支持")
	}
	h.SetSettings(StreamSettings{Chroma444: true})
	w, aux := &countWriter{}, &countWriter{}
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	h.SetAux(w, aux)
	eventually(t, "打开采集", func() bool { return src.last.Load() != nil })
}
