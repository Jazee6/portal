package rtc

import (
	"sync"
	"testing"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

type recordWriter struct {
	mu   sync.Mutex
	seqs []uint16
	at   []time.Time
}

func (w *recordWriter) Write(h *rtp.Header, _ []byte, _ interceptor.Attributes) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seqs = append(w.seqs, h.SequenceNumber)
	w.at = append(w.at, time.Now())
	return 0, nil
}

func (w *recordWriter) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.seqs)
}

// 突发额度以内直接写出；超出的部分按速率写出，顺序不变；Close 丢掉排队的包。
func TestBurstPacer(t *testing.T) {
	// 估计 8 Mbps、1 倍：1 MB/s，突发额度取下限 19200 字节（16 个 1200 字节的包）。
	p := newBurstPacer(1, 8_000_000)
	defer func() { _ = p.Close() }()
	rec := &recordWriter{}
	w := p.BindLocalStream(&interceptor.StreamInfo{}, rec)
	payload := make([]byte, 1200-12)
	start := time.Now()
	for i := range 100 {
		if _, err := w.Write(&rtp.Header{Version: 2, SequenceNumber: uint16(i)}, payload, nil); err != nil {
			t.Fatal(err)
		}
	}
	if n := rec.count(); n != 16 {
		t.Fatalf("突发额度内应直接写出 16 个包，写出 %d 个", n)
	}
	deadline := time.Now().Add(2 * time.Second)
	for rec.count() < 100 {
		if time.Now().After(deadline) {
			t.Fatalf("只写出 %d 个包", rec.count())
		}
		time.Sleep(5 * time.Millisecond)
	}
	// 剩下 84 个包约 100 KB，按 1 MB/s 约 100 ms。
	if d := rec.at[99].Sub(start); d < 80*time.Millisecond || d > 500*time.Millisecond {
		t.Errorf("用了 %v 写完", d)
	}
	for i, s := range rec.seqs {
		if s != uint16(i) {
			t.Fatalf("第 %d 个写出的是 %d", i, s)
		}
	}
	// 令牌用完后再来的包排队；音频不排队。
	for i := range 40 {
		_, _ = w.Write(&rtp.Header{Version: 2, SequenceNumber: uint16(200 + i)}, payload, nil)
	}
	if p.queued() == 0 {
		t.Fatal("令牌用完后应排队")
	}
	audio := &recordWriter{}
	aw := p.BindLocalStream(&interceptor.StreamInfo{MimeType: "audio/opus"}, audio)
	_, _ = aw.Write(&rtp.Header{Version: 2}, make([]byte, 100), nil)
	if audio.count() != 1 {
		t.Error("音频应直接写出")
	}
	_ = p.Close()
	if p.queued() != 0 {
		t.Error("Close 后不应还有排队的包")
	}
}

// 打开实验开关后，大帧经 pacer 摊开，Controller 收到的序号连续。
// 带宽估计为 0 时不空转（速率有下限），排队不超过 pacerMaxDelay 对应的量。
func TestBurstPacerZeroRateAndQueueLimit(t *testing.T) {
	p := newBurstPacer(1, 0)
	defer func() { _ = p.Close() }()
	if p.rate <= 0 {
		t.Fatalf("rate = %v", p.rate)
	}
	rec := &recordWriter{}
	w := p.BindLocalStream(&interceptor.StreamInfo{}, rec)
	payload := make([]byte, 1200-12)
	for i := range 1000 {
		_, _ = w.Write(&rtp.Header{Version: 2, SequenceNumber: uint16(i)}, payload, nil)
	}
	limit := int(max(p.rate*pacerMaxDelay.Seconds(), 4*p.burst))
	p.mu.Lock()
	queued := p.queueBytes
	p.mu.Unlock()
	if queued > limit {
		t.Fatalf("排队 %d 字节，上限 %d", queued, limit)
	}
	// 顺序不变。
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for i, s := range rec.seqs {
		if s != uint16(i) {
			t.Fatalf("第 %d 个写出的是 %d", i, s)
		}
	}
}

func TestPacingEndToEnd(t *testing.T) {
	defer func(f float64) { pacingFactor = f }(pacingFactor)
	pacingFactor = 1
	hostSE, ctrlSE := vnetPair(t)
	ctrl := browser(t, ctrlSE, nil)
	got := make(chan uint16, 1024)
	ctrl.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			p, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			got <- p.SequenceNumber
		}
	})
	peer := startPair(t, ctrl, Options{Video: true, StartBitRate: 1_000_000, settings: hostSE}, Handlers{})
	waitConnected(t, peer)
	if peer.pacer == nil {
		t.Fatal("应启用 pacer")
	}
	// 约 60 KB 的 IDR 帧，拆成约 50 个包；1 Mbps 时突发额度只有 16 个包。
	frame := append([]byte{0, 0, 0, 1, 0x65}, make([]byte, 60_000)...)
	var seqs []uint16
	for range 3 {
		seqs = seqs[:0]
		if err := peer.Video().WriteFrame(webrtc.MimeTypeH264, media.Sample{Data: frame, Duration: time.Second / 30}); err != nil {
			t.Fatal(err)
		}
		if peer.pacer.queued() == 0 {
			t.Fatal("大帧应有一部分排队")
		}
		timeout := time.After(3 * time.Second)
	collect:
		for {
			select {
			case s := <-got:
				seqs = append(seqs, s)
			case <-timeout:
				break collect
			case <-time.After(1500 * time.Millisecond):
				break collect
			}
		}
		if len(seqs) >= 50 {
			break
		}
	}
	if len(seqs) < 50 {
		t.Fatalf("只收到 %d 个包", len(seqs))
	}
	for i := 1; i < len(seqs); i++ {
		if seqs[i] != seqs[i-1]+1 {
			t.Fatalf("序号不连续：%d 之后是 %d", seqs[i-1], seqs[i])
		}
	}
}

// pacing 速率按带宽估计与编码码率中较大的算：估计塌到 0.5 Mbps、Host 仍按 16 Mbps 编码时按 16 Mbps 算。
func TestBurstPacerFloor(t *testing.T) {
	p := newBurstPacer(2, 8_000_000)
	defer func() { _ = p.Close() }()
	rate := func() float64 {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.rate
	}
	p.SetRate(500_000)
	if r := rate(); r != 500_000*2/8 {
		t.Fatalf("没有下限时 rate = %v", r)
	}
	p.SetFloor(16_000_000)
	if r := rate(); r != 16_000_000*2/8 {
		t.Fatalf("有下限时 rate = %v，应按编码码率算", r)
	}
	p.SetRate(50_000_000)
	if r := rate(); r != 50_000_000*2/8 {
		t.Fatalf("估计高于编码码率时 rate = %v，应按估计算", r)
	}
	p.SetFloor(0)
	p.SetRate(0)
	if r := rate(); r != pacerMinRate*2/8 {
		t.Fatalf("都为 0 时 rate = %v，应取下限", r)
	}
}
