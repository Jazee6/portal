package portal

import (
	"portal.vuiki.com/host/internal/audio"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// AudioStatus 是 System Audio 的状态。
type AudioStatus int

const (
	// AudioDisabled：Desktop 没有开放、--no-audio，或本机不支持。
	AudioDisabled AudioStatus = iota
	// AudioIdle：没有人在收听（没有观看 Desktop，或都静音了）。
	AudioIdle
	// AudioActive：正在采集并转发。
	AudioActive
)

func (p *Portal) audioEnabled() bool { return p.audio != nil && p.desktopEnabled() }

func (p *Portal) audioStatus() AudioStatus {
	switch {
	case !p.audioEnabled():
		return AudioDisabled
	case p.audio.Status().Active:
		return AudioActive
	}
	return AudioIdle
}

// onAudioStatus 在 Hub 的状态变化时调用（事件循环外）。
func (p *Portal) onAudioStatus(s audio.Status) {
	p.post(func() {
		if s.Err != nil {
			p.publish(&Notice{Kind: NoticeAudioError, Err: s.Err})
			return
		}
		p.publish(nil)
	})
}

// syncAudio 让 c 在观看 Desktop 且没有静音时收听 System Audio。
func (p *Portal) syncAudio(c *controller) {
	if !p.audioEnabled() || c.peer == nil || c.peer.Audio() == nil {
		return
	}
	p.audio.SetListening(c.peer.Audio(), c.watching != "" && !c.audioMuted)
}

// onBandwidth 处理 c 的带宽估计：视频的预算先扣掉 c 正在收的音频；Driver 的估计同时决定音频码率。
func (p *Portal) onBandwidth(c *controller, bps int) {
	c.bandwidth = bps
	video := bps
	if p.audioEnabled() {
		if p.isDriver(c) {
			p.audio.SetEstimate(bps)
		}
		if a := c.peer.Audio(); a != nil && p.audio.Listening(a) {
			video = max(bps-p.audio.Rate(), bps/2)
		}
	}
	p.desktop.SetEstimate(c.peer.Video(), video)
}

// syncAudioLead 让音频码率跟随当前 Driver 的带宽估计；没有 Driver 时按上限。
func (p *Portal) syncAudioLead() {
	if !p.audioEnabled() {
		return
	}
	bps := 0
	if d := p.driverController(); d != nil {
		bps = d.bandwidth
	}
	p.audio.SetEstimate(bps)
}

func audioCeilingFromProto(r portalv1.AudioBitRate) (int, bool) {
	switch r {
	case portalv1.AudioBitRate_AUDIO_BIT_RATE_64K:
		return 64_000, true
	case portalv1.AudioBitRate_AUDIO_BIT_RATE_96K:
		return 96_000, true
	case portalv1.AudioBitRate_AUDIO_BIT_RATE_160K:
		return 160_000, true
	}
	return 0, false
}

func audioCeilingToProto(bps int) portalv1.AudioBitRate {
	switch {
	case bps <= 64_000:
		return portalv1.AudioBitRate_AUDIO_BIT_RATE_64K
	case bps >= 160_000:
		return portalv1.AudioBitRate_AUDIO_BIT_RATE_160K
	}
	return portalv1.AudioBitRate_AUDIO_BIT_RATE_96K
}
