package rtc

import (
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// stuckRTP 的写入在 block 关闭之前不返回。
type stuckRTP struct {
	entered chan struct{}
	block   chan struct{}
}

func (s *stuckRTP) WriteRTP(*rtp.Header, []byte) (int, error) {
	s.entered <- struct{}{}
	<-s.block
	return 0, nil
}

func (s *stuckRTP) Write([]byte) (int, error) { return 0, nil }

// 写入卡住（ICE restart 期间 TURN 拥塞）时，SetLowDelay、Clock、Unbind 不能跟着等：它们在 Portal 的 goroutine 上调用。
func TestTracksNotBlockedByWrite(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(w *stuckRTP) (write, others func())
	}{
		{"视频", func(w *stuckRTP) (func(), func()) {
			v := newVideoTrack()
			v.w, v.pt = w, map[string]uint8{"video/h264": 106}
			return func() { _ = v.WriteFrame(webrtc.MimeTypeH264, media.Sample{Data: h264Frame, Timestamp: time.Now()}) },
				func() { v.SetLowDelay(true); v.Clock(); _ = v.Unbind(nil) }
		}},
		{"音频", func(w *stuckRTP) (func(), func()) {
			a := newAudioTrack()
			a.w = w
			return func() { _ = a.WritePacket(960, []byte{0xfc, 1, 2, 3}) }, func() { _ = a.Unbind(nil) }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &stuckRTP{entered: make(chan struct{}, 16), block: make(chan struct{})}
			defer close(w.block)
			write, others := tc.start(w)
			go write()
			<-w.entered
			done := make(chan struct{})
			go func() {
				others()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("等了正在卡住的写入")
			}
		})
	}
}
