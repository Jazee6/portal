package desktop

import (
	"errors"
	"sync/atomic"
	"testing"
)

// Host 只有 HEVC 编码器（如 macOS）：所有观看者都能接收时用 HEVC；不支持的观看者进入时整路回到 H.264。
func TestHubHEVCFollowsViewers(t *testing.T) {
	src := &flakySource{hevc: true}
	h := NewHub(src)
	defer h.Close()
	a, b := &countWriter{}, &countWriter{}
	h.SetCodecs(a, []Codec{CodecAV1, CodecHEVC}, "")
	if err := h.Attach("1", a); err != nil {
		t.Fatal(err)
	}
	receives(t, h, src, a, CodecHEVC)
	// b 只支持 AV1（如 Firefox 有 AV1 硬件解码），Host 没有 AV1 编码器：H.264。
	h.SetCodecs(b, []Codec{CodecAV1}, "")
	if err := h.Attach("1", b); err != nil {
		t.Fatal(err)
	}
	receives(t, h, src, b, CodecH264)
	h.Detach("1", b)
	receives(t, h, src, a, CodecHEVC)
}

// 两种编码器都有时默认 AV1 优先；Driver（lead）选“HEVC 优先”且在看这个显示器时用 HEVC，其他观看者的偏好不起作用。
func TestHubCodecOrderFollowsLead(t *testing.T) {
	src := &flakySource{av1: true, hevc: true}
	h := NewHub(src)
	defer h.Close()
	lead, other := &countWriter{}, &countWriter{}
	both := []Codec{CodecAV1, CodecHEVC}
	h.SetCodecs(lead, both, "")
	h.SetCodecs(other, both, CodecHEVC)
	if err := h.Attach("1", other); err != nil {
		t.Fatal(err)
	}
	receives(t, h, src, other, CodecAV1)
	// lead 偏好 HEVC，但还没在看这个显示器：仍按默认。
	h.SetCodecs(lead, both, CodecHEVC)
	h.SetLead(lead)
	receives(t, h, src, other, CodecAV1)
	if err := h.Attach("1", lead); err != nil {
		t.Fatal(err)
	}
	receives(t, h, src, lead, CodecHEVC)
	// lead 改回自动。
	h.SetCodecs(lead, both, "")
	receives(t, h, src, lead, CodecAV1)
	h.SetCodecs(lead, both, CodecHEVC)
	receives(t, h, src, lead, CodecHEVC)
	// 换了 Driver：按新 lead（没有偏好）的顺序。
	h.SetLead(nil)
	receives(t, h, src, lead, CodecAV1)
	// 偏好 AV1 的 lead 在 Host 没有 AV1 可用时仍用 HEVC（偏好只调顺序）。
	h.SetLead(lead)
	h.SetCodecs(lead, []Codec{CodecHEVC}, CodecAV1)
	receives(t, h, src, lead, CodecHEVC)
}

// SDR 的 HEVC 编码器打不开：回落、通知一次、之后不再用；HDR 的 Main10 不受影响。
func TestHubHEVCOpenFallbackKeepsHDR(t *testing.T) {
	src := &hdrSource{}
	src.hevc = true
	src.hevcFails.Store(1)
	h := NewHub(src)
	defer h.Close()
	var got atomic.Value
	var n atomic.Int32
	h.OnFallback(func(c Codec, _ error) { got.Store(c); n.Add(1) })
	w := &countWriter{}
	h.SetCodecs(w, []Codec{CodecHEVC, CodecHEVC10}, "")
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	receives(t, h, &src.flakySource, w, CodecH264)
	eventually(t, "通知回落", func() bool { return got.Load() == CodecHEVC })
	if !h.HDRSupported() {
		t.Fatal("SDR 的 HEVC 出错不应停用 HDR")
	}
	src.display.Store(true)
	h.SetSettings(StreamSettings{HDR: true})
	receives(t, h, &src.flakySource, w, CodecHEVC10)
	h.SetSettings(StreamSettings{})
	receives(t, h, &src.flakySource, w, CodecH264)
	if n.Load() != 1 {
		t.Fatalf("应只通知一次，实际 %d", n.Load())
	}
}

// HEVC 编码器运行中出错：改用其他编码重开（这里有 AV1）。
func TestHubHEVCRuntimeFallback(t *testing.T) {
	src := &flakySource{av1: true, hevc: true}
	h := NewHub(src)
	defer h.Close()
	w := &countWriter{}
	h.SetCodecs(w, []Codec{CodecAV1, CodecHEVC}, CodecHEVC)
	h.SetLead(w)
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	receives(t, h, src, w, CodecHEVC)
	src.last.Load().fail(errors.New("device removed"))
	receives(t, h, src, w, CodecAV1)
}

// 4:4:4：主码流是 SDR 的 HEVC 时照常编色度辅助码流（辅助码流也是 HEVC）。
func TestHubHEVCKeepsChroma444(t *testing.T) {
	src := &auxSource{}
	src.hevc = true
	h := NewHub(src)
	defer h.Close()
	w, aux := &countWriter{}, &countWriter{}
	h.SetCodecs(w, []Codec{CodecHEVC}, "")
	h.SetSettings(StreamSettings{Chroma444: true})
	if err := h.Attach("1", w); err != nil {
		t.Fatal(err)
	}
	h.SetAux(w, aux)
	receives(t, h, &src.flakySource, w, CodecHEVC)
	eventually(t, "HEVC 时编辅助码流", func() bool { s := src.last.Load(); return s != nil && s.codec == CodecHEVC && s.on.Load() })
}
