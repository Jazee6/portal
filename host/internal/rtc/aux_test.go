package rtc

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// 色度辅助轨按主轨的锚点算时间戳：同一采集时刻在两条轨上的时间戳相同，网页可以直接比较先后。
func TestAuxTrackSharesClock(t *testing.T) {
	main, mw := clockTrack()
	aux := newAuxTrack(main)
	aw := &tsWriter{}
	aux.w, aux.pt = aw, map[string]uint8{strings.ToLower(webrtc.MimeTypeH264): 102}
	if aux.ID() == main.ID() {
		t.Fatal("两条轨的 ID 相同")
	}
	base := time.Now()
	// 主轨还没写出过带采集时刻的帧：没有锚点，辅助帧丢弃。
	if err := aux.WriteFrame(webrtc.MimeTypeH264, media.Sample{Data: nal, Timestamp: base}); err != nil || len(aw.ts) != 0 {
		t.Fatalf("没有锚点时写出了 %d 帧（err %v）", len(aw.ts), err)
	}
	if err := main.WriteFrame(webrtc.MimeTypeH264, media.Sample{Data: nal, Timestamp: base}); err != nil {
		t.Fatal(err)
	}
	for _, d := range []time.Duration{300 * time.Millisecond, 300 * time.Millisecond, 400 * time.Millisecond} {
		if err := aux.WriteFrame(webrtc.MimeTypeH264, media.Sample{Data: nal, Timestamp: base.Add(d)}); err != nil {
			t.Fatal(err)
		}
	}
	// 没有采集时刻的辅助帧无法对应到主轨，丢弃。
	if err := aux.WriteFrame(webrtc.MimeTypeH264, media.Sample{Data: nal, Duration: time.Second}); err != nil {
		t.Fatal(err)
	}
	if len(aw.ts) != 3 {
		t.Fatalf("辅助轨写出 %d 帧，应为 3", len(aw.ts))
	}
	want := []uint32{27000, 27001, 36000}
	for i, x := range want {
		if got := aw.ts[i] - mw.ts[0]; got != x {
			t.Errorf("第 %d 个辅助帧：相对主轨的时间戳 %d，应为 %d", i, got, x)
		}
	}
	// 之后的主轨帧按同一时钟，晚于辅助帧的采集时刻时时间戳也更大。
	if err := main.WriteFrame(webrtc.MimeTypeH264, media.Sample{Data: nal, Timestamp: base.Add(500 * time.Millisecond)}); err != nil {
		t.Fatal(err)
	}
	if d := int32(mw.ts[1] - aw.ts[2]); d != 9000 {
		t.Errorf("主轨新帧比最后一个辅助帧晚 %d，应为 9000", d)
	}
}

// AuxVideo 时 offer 带两个视频段：主轨与辅助轨各自到达对端的一条远端轨，SSRC 不同，按同一时钟打时间戳。
func TestAuxVideoNegotiated(t *testing.T) {
	hostSE, ctrlSE := vnetPair(t)
	ctrl := browser(t, ctrlSE, nil)
	type pkt struct {
		mid string
		p   *rtp.Packet
	}
	got := make(chan pkt, 256)
	var streamsMu sync.Mutex
	streams := map[string]string{} // 轨道 ID → 流 ID
	ctrl.OnTrack(func(tr *webrtc.TrackRemote, r *webrtc.RTPReceiver) {
		streamsMu.Lock()
		streams[tr.ID()] = tr.StreamID()
		streamsMu.Unlock()
		mid := ""
		for _, tc := range ctrl.GetTransceivers() {
			if tc.Receiver() == r {
				mid = tc.Mid()
			}
		}
		for {
			p, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			got <- pkt{mid, p}
		}
	})
	peer := startPair(t, ctrl, Options{Video: true, AuxVideo: true, settings: hostSE}, Handlers{})
	if peer.Aux() == nil {
		t.Fatal("AuxVideo 时应有辅助轨")
	}
	waitConnected(t, peer)
	if n := len(ctrl.GetTransceivers()); n != 2 {
		t.Fatalf("对端有 %d 个 transceiver，应为 2", n)
	}
	mids := map[string]*rtp.Packet{}
	timeout := time.After(3 * time.Second)
	for len(mids) < 2 {
		base := time.Now()
		if err := peer.Video().WriteFrame(webrtc.MimeTypeH264, media.Sample{Data: h264Frame, Timestamp: base}); err != nil {
			t.Fatal(err)
		}
		if err := peer.Aux().WriteFrame(webrtc.MimeTypeH264, media.Sample{Data: h264Frame, Timestamp: base.Add(time.Millisecond)}); err != nil {
			t.Fatal(err)
		}
		select {
		case p := <-got:
			mids[p.mid] = p.p
		case <-time.After(100 * time.Millisecond):
		case <-timeout:
			t.Fatalf("只收到 %d 条轨的包", len(mids))
		}
	}
	first := ctrl.GetTransceivers()[0].Mid()
	if mids[first] == nil {
		t.Fatalf("第一个视频段（mid %s）没有收到包", first)
	}
	var ssrcs []uint32
	for _, p := range mids {
		ssrcs = append(ssrcs, p.SSRC)
	}
	if ssrcs[0] == ssrcs[1] {
		t.Error("两条轨的 SSRC 相同")
	}
	// 辅助轨在自己的流里：浏览器不会把它放进交给 <video> 的 MediaStream。
	streamsMu.Lock()
	defer streamsMu.Unlock()
	if s, a := streams["desktop"], streams["desktop-aux"]; s == "" || a == "" || s == a {
		t.Errorf("两条轨的流 ID：主轨 %q、辅助轨 %q，应不同", s, a)
	}
}

// 没有 AuxVideo 时只有一个视频段。
func TestNoAuxVideoByDefault(t *testing.T) {
	hostSE, ctrlSE := vnetPair(t)
	ctrl := browser(t, ctrlSE, nil)
	peer := startPair(t, ctrl, Options{Video: true, settings: hostSE}, Handlers{})
	waitConnected(t, peer)
	if peer.Aux() != nil {
		t.Fatal("默认不应有辅助轨")
	}
	if n := len(ctrl.GetTransceivers()); n != 1 {
		t.Fatalf("对端有 %d 个 transceiver，应为 1", n)
	}
}
