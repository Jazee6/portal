package rtc

import (
	"errors"
	"time"

	"github.com/pion/webrtc/v4"
)

const (
	// sendHigh 以上 Send 阻塞等待，直到缓冲降到 sendLow 以下。
	sendHigh = 1 << 20
	sendLow  = 256 << 10
)

// ErrChannelClosed 表示 DataChannel 已关闭。
var ErrChannelClosed = errors.New("rtc: data channel closed")

// Sender 在 DataChannel 上发送字节流：缓冲过多时 Send 阻塞（背压），而不是无限堆积在内存里。
type Sender struct {
	dc  *webrtc.DataChannel
	low chan struct{}
}

// NewSender 包装 dc。
func NewSender(dc *webrtc.DataChannel) *Sender {
	s := &Sender{dc: dc, low: make(chan struct{}, 1)}
	dc.SetBufferedAmountLowThreshold(sendLow)
	dc.OnBufferedAmountLow(func() {
		select {
		case s.low <- struct{}{}:
		default:
		}
	})
	return s
}

// Send 发送一条消息，调用方负责把消息切到浏览器可接受的大小（见 shell.MaxChunk）。
func (s *Sender) Send(b []byte) error {
	for s.dc.BufferedAmount() > sendHigh {
		if s.dc.ReadyState() != webrtc.DataChannelStateOpen {
			return ErrChannelClosed
		}
		select {
		case <-s.low:
		case <-time.After(time.Second):
		}
	}
	if s.dc.ReadyState() != webrtc.DataChannelStateOpen {
		return ErrChannelClosed
	}
	return s.dc.Send(b)
}

// Close 关闭 DataChannel。
func (s *Sender) Close() error { return s.dc.Close() }
