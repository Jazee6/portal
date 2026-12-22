package desktop

import (
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/gcc"
	"github.com/pion/interceptor/pkg/twcc"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4/pkg/media"
)

// 码率控制的闭环测试：真实的 Hub、rateState 与 GCC，编码器和链路是模型，时间由 synctest 推进。
// 链路是一个 FIFO：按带宽排队，排队超过 linkQueue 就丢包，另有固定的单程延迟；反馈每 50 ms 一次。
// 只验证控制逻辑收敛到哪里，数值不代表真实的编码器与网络。

const (
	linkQueue    = 300 * time.Millisecond
	linkDelay    = 10 * time.Millisecond
	linkFeedback = 50 * time.Millisecond
	simPacket    = 1200
	simTWCC      = 5
)

// simContent 返回一帧画面变化的字节数（0 表示画面没变），at 是模拟开始后的时间。
type simContent func(at time.Duration, bitRate, fps int) int

// simMotion：画面一直大幅变化，编码器用掉目标码率的 percent%。
func simMotion(percent int) simContent {
	return func(_ time.Duration, bitRate, fps int) int { return bitRate / fps / 8 * percent / 100 }
}

// simLight：持续的轻度变化，约 bps，与目标码率无关。
func simLight(bps int) simContent {
	return func(_ time.Duration, _, fps int) int { return bps / fps / 8 }
}

// simStatic：画面静止，只有任务栏网速之类的小块重画（约 36 kbps）。
func simStatic(at time.Duration, _, fps int) int {
	if at%(110*time.Millisecond) < time.Second/time.Duration(fps) {
		return 500
	}
	return 0
}

// loopSim 是一次模拟：同时是 Hub 的 Source 与 Driver 的视频轨。
type loopSim struct {
	t     *testing.T
	hub   *Hub
	start time.Time
	bwe   *gcc.SendSideBWE
	rtp   interceptor.RTPWriter

	mu        sync.Mutex
	content   simContent
	bandwidth int
	busyUntil time.Time
	seq       uint16
	arrivals  []simArrival
	sent      int
	lost      int
}

type simArrival struct {
	seq uint16
	at  time.Time
}

func (s *loopSim) Displays() ([]Display, error) {
	return []Display{{ID: "1", Width: 2560, Height: 1600}}, nil
}

func (s *loopSim) Open(_ string, cfg StreamConfig, out func(Sample)) (Stream, error) {
	st := &simStream{sim: s, out: out, rate: 8_000_000, fps: max(cfg.FPS, 1), stop: make(chan struct{})}
	go st.run()
	return st, nil
}

type simStream struct {
	sim *loopSim
	out func(Sample)

	mu        sync.Mutex
	rate, fps int
	key       bool
	stop      chan struct{}
	once      sync.Once
}

func (st *simStream) Keyframe() {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.key = true
}

func (st *simStream) SetRate(bitRate, fps int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.rate, st.fps = bitRate, fps
}

func (st *simStream) Close() { st.once.Do(func() { close(st.stop) }) }

func (st *simStream) run() {
	for {
		st.mu.Lock()
		rate, fps, key := st.rate, st.fps, st.key
		st.key = false
		st.mu.Unlock()
		select {
		case <-st.stop:
			return
		case <-time.After(time.Second / time.Duration(fps)):
		}
		st.sim.mu.Lock()
		n := st.sim.content(time.Since(st.sim.start), rate, fps)
		st.sim.mu.Unlock()
		switch {
		case key:
			st.out(Sample{Data: make([]byte, max(rate/8/4, 10_000)), Keyframe: true})
		case n > 0:
			st.out(Sample{Data: make([]byte, n)})
		}
	}
}

// WriteFrame 把一帧拆成 RTP 包交给 GCC，再由它写进链路。
func (s *loopSim) WriteFrame(_ string, smp media.Sample) error {
	for n := len(smp.Data); n > 0; n -= simPacket {
		s.mu.Lock()
		s.seq++
		seq := s.seq
		s.mu.Unlock()
		h := &rtp.Header{Version: 2, SSRC: 1, SequenceNumber: seq}
		ext, _ := (&rtp.TransportCCExtension{TransportSequence: seq}).Marshal()
		if err := h.SetExtension(simTWCC, ext); err != nil {
			return err
		}
		if _, err := s.rtp.Write(h, make([]byte, min(n, simPacket)), nil); err != nil {
			return err
		}
	}
	return nil
}

func (s *loopSim) link(h *rtp.Header, payload []byte, _ interceptor.Attributes) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.sent++
	begin := now
	if s.busyUntil.After(now) {
		begin = s.busyUntil
	}
	if begin.Sub(now) > linkQueue {
		s.lost++
		return len(payload), nil
	}
	size := len(payload) + 40
	s.busyUntil = begin.Add(time.Duration(float64(size*8) / float64(s.bandwidth) * float64(time.Second)))
	s.arrivals = append(s.arrivals, simArrival{h.SequenceNumber, s.busyUntil.Add(linkDelay)})
	return len(payload), nil
}

// feedback 每 linkFeedback 把已到达的包报给 GCC。
func (s *loopSim) feedback(stop <-chan struct{}) {
	rec := twcc.NewRecorder(2)
	for {
		select {
		case <-stop:
			return
		case <-time.After(linkFeedback):
		}
		s.mu.Lock()
		now, n := time.Now(), 0
		for ; n < len(s.arrivals) && !s.arrivals[n].at.After(now); n++ {
			rec.Record(1, s.arrivals[n].seq, s.arrivals[n].at.Sub(s.start).Microseconds())
		}
		s.arrivals = s.arrivals[n:]
		s.mu.Unlock()
		if n == 0 {
			continue
		}
		pkts := rec.BuildFeedbackPacket()
		time.Sleep(linkDelay)
		if err := s.bwe.WriteRTCP(pkts, nil); err != nil {
			s.t.Error(err)
			return
		}
	}
}

// simState 是某一时刻的状态；sent、lost 是从上次 run 以来的包数。
type simState struct {
	est, target, fps int
	low, probing     bool
	sent, lost       int
}

// run 按 content 与链路带宽 bandwidth 跑 d，返回结束时的状态。
func (s *loopSim) run(name string, d time.Duration, bandwidth int, content simContent) simState {
	s.mu.Lock()
	s.content, s.bandwidth, s.sent, s.lost = content, bandwidth, 0, 0
	s.mu.Unlock()
	time.Sleep(d)
	s.hub.mu.Lock()
	r := &s.hub.streams["1"].rate
	out := simState{est: s.bwe.GetTargetBitrate(), target: r.target, fps: r.fps, low: r.low, probing: r.probing}
	s.hub.mu.Unlock()
	s.mu.Lock()
	out.sent, out.lost = s.sent, s.lost
	s.mu.Unlock()
	s.t.Logf("%-28s %+v", name, out)
	return out
}

// simulate 在假时钟下跑一次模拟，画质为自动档。
func simulate(t *testing.T, f func(s *loopSim)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		s := &loopSim{t: t, start: time.Now(), content: simStatic, bandwidth: 50_000_000}
		bwe, err := gcc.NewSendSideBWE(
			gcc.SendSideBWEInitialBitrate(4_000_000), gcc.SendSideBWEMinBitrate(100_000),
			gcc.SendSideBWEMaxBitrate(MaxBitRate), gcc.SendSideBWEPacer(gcc.NewNoOpPacer()),
		)
		if err != nil {
			t.Fatal(err)
		}
		s.bwe = bwe
		s.rtp = bwe.AddStream(&interceptor.StreamInfo{
			SSRC:                1,
			RTPHeaderExtensions: []interceptor.RTPHeaderExtension{{URI: rtpTransportCC, ID: simTWCC}},
		}, interceptor.RTPWriterFunc(s.link))
		s.hub = NewHub(s)
		s.hub.SetQuality(QualityAuto)
		// 与 rtc.Peer.watchBandwidth 相同：回调只做通知，由一个 goroutine 读最新值。
		changed, stop := make(chan struct{}, 1), make(chan struct{})
		bwe.OnTargetBitrateChange(func(int) {
			select {
			case changed <- struct{}{}:
			default:
			}
		})
		go func() {
			for {
				select {
				case <-stop:
					return
				case <-changed:
					s.hub.SetEstimate(s, bwe.GetTargetBitrate())
				}
			}
		}()
		if err := s.hub.Attach("1", s); err != nil {
			t.Fatal(err)
		}
		s.hub.SetLead(s)
		go s.feedback(stop)
		f(s)
		s.hub.Close()
		close(stop)
		time.Sleep(time.Second)
		if err := bwe.Close(); err != nil {
			t.Error(err)
		}
	})
}

const rtpTransportCC = "http://www.ietf.org/id/draft-holmer-rmcat-transport-wide-cc-extensions-01"

// 1 Mbps 的拥塞过后链路恢复到 50 Mbps：不管画面怎么动，码率和分辨率都要能回来（审计 H-5）。
func TestLoopRecovers(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content simContent
	}{
		{"静止", simStatic},
		{"打字", simLight(80_000)},
		{"轻度变化 150k", simLight(150_000)},
		{"轻度变化 400k", simLight(400_000)},
		{"编码器只出一半", simMotion(50)},
		{"编码器只出四成", simMotion(40)},
		{"大幅变化", simMotion(100)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			simulate(t, func(s *loopSim) {
				s.run("50 Mbps", 20*time.Second, 50_000_000, simMotion(100))
				if got := s.run("1 Mbps", 40*time.Second, 1_000_000, simMotion(100)); !got.low {
					t.Errorf("拥塞时没有降到流畅：%+v", got)
				}
				for range 4 {
					s.run("恢复 "+tc.name, 30*time.Second, 50_000_000, tc.content)
				}
				if got := s.run("恢复 "+tc.name, time.Second, 50_000_000, tc.content); got.low || got.target < autoUp || got.fps < maxFPS {
					t.Errorf("带宽恢复 2 分钟后仍在低位：%+v", got)
				}
			})
		})
	}
}

// 带宽一直不够的链路：上探不能带来大量丢包。
func TestLoopWeakLink(t *testing.T) {
	for _, bandwidth := range []int{1_000_000, 2_000_000, 3_000_000} {
		t.Run(fmt.Sprintf("%dkbps", bandwidth/1000), func(t *testing.T) {
			simulate(t, func(s *loopSim) {
				s.run("开始", 60*time.Second, bandwidth, simMotion(100))
				var sent, lost int
				for range 6 {
					s.run("静止", 40*time.Second, bandwidth, simStatic)
					got := s.run("变化", 30*time.Second, bandwidth, simMotion(100))
					sent, lost = sent+got.sent, lost+got.lost
				}
				t.Logf("静止与变化交替：丢包 %d / %d", lost, sent)
				if lost*100 > sent*5 {
					t.Errorf("动起来时丢包 %d / %d", lost, sent)
				}
				for _, c := range []struct {
					name    string
					content simContent
				}{{"轻度变化", simLight(300_000)}, {"编码器只出一半", simMotion(50)}} {
					if got := s.run(c.name, 240*time.Second, bandwidth, c.content); got.lost*100 > got.sent*5 {
						t.Errorf("%s时丢包 %d / %d", c.name, got.lost, got.sent)
					}
				}
			})
		})
	}
}
