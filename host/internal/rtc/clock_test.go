package rtc

import (
	"strings"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

type tsWriter struct{ ts []uint32 }

func (w *tsWriter) WriteRTP(h *rtp.Header, _ []byte) (int, error) {
	if h.Marker {
		w.ts = append(w.ts, h.Timestamp)
	}
	return 0, nil
}

func (w *tsWriter) Write(b []byte) (int, error) { return len(b), nil }

func clockTrack() (*VideoTrack, *tsWriter) {
	w := &tsWriter{}
	v := newVideoTrack()
	v.w, v.pt = w, map[string]uint8{strings.ToLower(webrtc.MimeTypeH264): 102}
	return v, w
}

var nal = []byte{0, 0, 0, 1, 0x65, 1, 2, 3}

func TestVideoTrackCaptureClock(t *testing.T) {
	v, w := clockTrack()
	if _, _, ok := v.Clock(); ok {
		t.Fatal("还没写出时不应有映射")
	}
	base := time.Now()
	for _, d := range []time.Duration{0, 16667 * time.Microsecond, 50 * time.Millisecond, 50 * time.Millisecond, 10 * time.Hour, 10*time.Hour + 16667*time.Microsecond} {
		if err := v.WriteFrame(webrtc.MimeTypeH264, media.Sample{Data: nal, Timestamp: base.Add(d)}); err != nil {
			t.Fatal(err)
		}
	}
	ts0 := w.ts[0]
	want := []uint32{0, 1500, 4500, 4501, 4501 + 90000, 4501 + 90000 + 1500}
	for i, x := range want {
		if got := w.ts[i] - ts0; got != x {
			t.Errorf("第 %d 帧：时间戳增量 %d，应为 %d", i, got, x)
		}
	}
	ts, at, ok := v.Clock()
	if !ok || ts != w.ts[5] || !at.Equal(base.Add(10*time.Hour+16667*time.Microsecond)) {
		t.Fatalf("Clock = %d %v %v", ts, at, ok)
	}
	// 退回 Duration：接着上一帧递增，映射作废。
	if err := v.WriteFrame(webrtc.MimeTypeH264, media.Sample{Data: nal, Duration: time.Second / 30}); err != nil {
		t.Fatal(err)
	}
	if d := w.ts[6] - w.ts[5]; d != 1 {
		t.Errorf("退回 Duration 后的增量 %d", d)
	}
	if _, _, ok := v.Clock(); ok {
		t.Error("没有采集时刻的帧之后不应有映射")
	}
	// 再回到采集时刻：重新取锚点，严格递增。
	if err := v.WriteFrame(webrtc.MimeTypeH264, media.Sample{Data: nal, Timestamp: base}); err != nil {
		t.Fatal(err)
	}
	if int32(w.ts[7]-w.ts[6]) <= 0 {
		t.Errorf("重新取锚点后时间戳没有递增：%d → %d", w.ts[6], w.ts[7])
	}
}
