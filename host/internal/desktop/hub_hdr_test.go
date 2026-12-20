package desktop

import (
	"errors"
	"sync/atomic"
	"testing"
)

// hdrSource 在 auxSource 之上假装有 HEVC Main10 编码器；display 表示显示器是否开着 HDR，h265Fails 是 H265 打开失败的次数。
type hdrSource struct {
	auxSource
	display   atomic.Bool
	h265Fails atomic.Int32
}

func (s *hdrSource) HDR() bool                 { return true }
func (s *hdrSource) HDRDisplay(id string) bool { return s.display.Load() }

func (s *hdrSource) Open(id string, cfg StreamConfig, out func(Sample)) (Stream, error) {
	if cfg.Codec == CodecHEVC10 && s.h265Fails.Add(-1) >= 0 {
		s.opens.Add(1)
		return nil, errors.New("no HEVC encoder")
	}
	return s.auxSource.Open(id, cfg, out)
}

// 打开了 HDR、显示器是 HDR、所有观看者都能接收时用 H265；任一条件不满足时回到 SDR 的编码（这里有 AV1 时按 AV1 的规则）。
func TestHubHDRFollowsSettingsDisplayAndViewers(t *testing.T) {
	src := &hdrSource{}
	src.av1 = true
	src.display.Store(true)
	h := NewHub(src)
	defer h.Close()
	if !h.HDRSupported() {
		t.Fatal("HDRSource 应报告支持")
	}
	a, b := &countWriter{}, &countWriter{}
	h.SetCodecs(a, []Codec{CodecAV1, CodecHEVC10}, "")
	if err := h.Attach("1", a); err != nil {
		t.Fatal(err)
	}
	// 没开 HDR：按 AV1。
	receives(t, h, &src.flakySource, a, CodecAV1)
	h.SetSettings(StreamSettings{HDR: true})
	receives(t, h, &src.flakySource, a, CodecHEVC10)
	// 不能接收 HEVC 的观看者进入：整路回到 SDR（b 也不支持 AV1，所以是 H.264）。
	if err := h.Attach("1", b); err != nil {
		t.Fatal(err)
	}
	receives(t, h, &src.flakySource, b, CodecH264)
	h.Detach("1", b)
	receives(t, h, &src.flakySource, a, CodecHEVC10)
	// 观看者选了“仅 H.264”。
	h.SetCodecs(a, []Codec{CodecAV1}, "")
	receives(t, h, &src.flakySource, a, CodecAV1)
	h.SetCodecs(a, []Codec{CodecAV1, CodecHEVC10}, "")
	receives(t, h, &src.flakySource, a, CodecHEVC10)
	// 显示器关了 HDR：下次重新判断（这里由改设置触发）时回到 SDR。
	src.display.Store(false)
	h.SetSettings(StreamSettings{HDR: true, Chroma444: true})
	receives(t, h, &src.flakySource, a, CodecAV1)
}

// HDR 生效时不编色度辅助码流；回到 SDR 后照常编。
func TestHubHDROverridesChroma444(t *testing.T) {
	src := &hdrSource{}
	src.display.Store(true)
	h := NewHub(src)
	defer h.Close()
	w, aux := &countWriter{}, &countWriter{}
	h.SetCodecs(w, []Codec{CodecHEVC10}, "")
	h.SetSettings(StreamSettings{HDR: true, Chroma444: true})
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	h.SetAux(w, aux)
	receives(t, h, &src.flakySource, w, CodecHEVC10)
	if s := src.last.Load(); s.on.Load() {
		t.Fatal("HDR 时不应编辅助码流")
	}
	h.SetCodecs(w, nil, "")
	receives(t, h, &src.flakySource, w, CodecH264)
	eventually(t, "回到 SDR 后编辅助码流", func() bool { s := src.last.Load(); return s.codec == CodecH264 && s.on.Load() })
}

// HEVC 编码器打不开：改用 SDR 打开，通知一次，Host 之后不再报告支持 HDR。
func TestHubHDROpenFallback(t *testing.T) {
	src := &hdrSource{}
	src.display.Store(true)
	src.h265Fails.Store(1)
	h := NewHub(src)
	defer h.Close()
	var got atomic.Value
	h.OnFallback(func(c Codec, _ error) { got.Store(c) })
	w := &countWriter{}
	h.SetCodecs(w, []Codec{CodecHEVC10}, "")
	h.SetSettings(StreamSettings{HDR: true})
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	receives(t, h, &src.flakySource, w, CodecH264)
	eventually(t, "通知回落", func() bool { return got.Load() == CodecHEVC10 })
	if h.HDRSupported() {
		t.Fatal("HEVC 出错后不应再报告支持 HDR")
	}
}
