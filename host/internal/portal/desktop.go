package portal

import (
	"errors"
	"slices"
	"time"

	"portal.vuiki.com/host/internal/desktop"
	portalv1 "portal.vuiki.com/host/internal/proto/portal/v1"
)

// driverState 记录当前 Driver。Driver 以 resumeToken 标识：续连后 controllerId 会变，输入权保留。
type driverState struct {
	token string
	// gen 在 Driver 变化或重新连上时递增，作废断线后的延迟释放。
	gen int
	// locked：Host 收回并锁定了输入权，申请只能由 Host 分配。
	locked bool
	// requests 是等待中的申请（controllerId，按到达顺序），Driver 变化时清空。
	requests []string
}

// defaultResumeGrace 是断开后 resumeToken 仍可续连的时间：协议给 Controller 60 秒，再留出 Beacon 发现断开的余量。
const defaultResumeGrace = 75 * time.Second

// defaultDriverGrace 是 Driver 断开后保留输入权的时间，期间凭 resumeToken 续连仍是 Driver。
const defaultDriverGrace = 10 * time.Second

func (p *Portal) desktopEnabled() bool {
	return p.hasCapability(portalv1.Capability_CAPABILITY_DESKTOP) && p.desktop != nil
}

// isDriver 报告 c 是否为当前 Driver。
func (p *Portal) isDriver(c *controller) bool {
	return p.driver.token != "" && string(c.resumeToken) == p.driver.token
}

// driverController 返回在线的 Driver；Driver 断线或没有 Driver 时返回 nil。
func (p *Portal) driverController() *controller {
	if p.driver.token == "" {
		return nil
	}
	for _, id := range p.order {
		if c := p.controllers[id]; c.phase == phaseAdmitted && p.isDriver(c) {
			return c
		}
	}
	return nil
}

// setDriver 把输入权交给 c（nil 表示没有 Driver），并通知所有 Controller。
func (p *Portal) setDriver(c *controller) {
	token := ""
	if c != nil {
		token = string(c.resumeToken)
	}
	if token == p.driver.token {
		return
	}
	p.driver.token = token
	p.driver.gen++
	p.driver.requests = nil
	p.syncInput()
	p.broadcastDriver()
	p.publish(nil)
}

// isRequesting 报告 c 是否在等待输入权。
func (p *Portal) isRequesting(c *controller) bool { return slices.Contains(p.driver.requests, c.id) }

func (p *Portal) driverMessage(c *controller) *portalv1.ControlHostMessage {
	m := &portalv1.DriverChanged{
		HasDriver: p.driver.token != "", You: p.isDriver(c), HostLocked: p.driver.locked,
		InputUnavailable: p.inputStatus() != InputReady,
	}
	if e, ok := p.resume[p.driver.token]; ok {
		m.DriverDisplayName = e.displayName
	}
	return controlEvent(&portalv1.ControlEvent{Event: &portalv1.ControlEvent_DriverChanged{DriverChanged: m}})
}

// syncLead 让码率跟随 Driver 的带宽估计（Driver 或它的视频轨变化后调用，见 syncInput）。
func (p *Portal) syncLead() {
	if !p.desktopEnabled() {
		return
	}
	var lead desktop.Writer
	if d := p.driverController(); d != nil && d.peer != nil && d.peer.Video() != nil {
		lead = d.peer.Video()
	}
	p.desktop.SetLead(lead)
	p.syncAudioLead()
}

func qualityFromProto(q portalv1.Quality) (desktop.Quality, bool) {
	switch q {
	case portalv1.Quality_QUALITY_UNSPECIFIED, portalv1.Quality_QUALITY_AUTO:
		return desktop.QualityAuto, true
	case portalv1.Quality_QUALITY_CLEAR:
		return desktop.QualityClear, true
	case portalv1.Quality_QUALITY_NATIVE:
		return desktop.QualityNative, true
	case portalv1.Quality_QUALITY_SMOOTH:
		return desktop.QualitySmooth, true
	}
	return 0, false
}

// settingsFromProto 把编码侧单项换成 desktop 的设置；未指定按均衡处理，未知取值返回 false。
func settingsFromProto(s *portalv1.StreamSettings) (desktop.StreamSettings, bool) {
	var out desktop.StreamSettings
	switch s.GetFrameRateCap() {
	case portalv1.FrameRateCap_FRAME_RATE_CAP_UNSPECIFIED, portalv1.FrameRateCap_FRAME_RATE_CAP_STANDARD:
	case portalv1.FrameRateCap_FRAME_RATE_CAP_HIGH:
		out.HighFrameRate = true
	default:
		return out, false
	}
	switch s.GetEncodeBuffer() {
	case portalv1.EncodeBuffer_ENCODE_BUFFER_UNSPECIFIED, portalv1.EncodeBuffer_ENCODE_BUFFER_DEFAULT:
	case portalv1.EncodeBuffer_ENCODE_BUFFER_ONE_FRAME:
		out.Buffer = desktop.BufferOneFrame
	case portalv1.EncodeBuffer_ENCODE_BUFFER_HALF_SECOND:
		out.Buffer = desktop.BufferHalfSecond
	default:
		return out, false
	}
	switch s.GetBitRateCap() {
	case portalv1.BitRateCap_BIT_RATE_CAP_UNSPECIFIED, portalv1.BitRateCap_BIT_RATE_CAP_STANDARD:
	case portalv1.BitRateCap_BIT_RATE_CAP_DOUBLE:
		out.HighBitRate = true
	default:
		return out, false
	}
	switch s.GetDegradation() {
	case portalv1.Degradation_DEGRADATION_UNSPECIFIED, portalv1.Degradation_DEGRADATION_STANDARD:
	case portalv1.Degradation_DEGRADATION_KEEP_RESOLUTION:
		out.KeepResolution = true
	default:
		return out, false
	}
	out.Chroma444, out.HDR = s.GetChroma444(), s.GetHdr()
	return out, true
}

// hdrActive 返回 c 正在看的显示器是否真的在用 HDR 编码；没有打开 HDR 或没有在看时为 nil。
func (p *Portal) hdrActive(c *controller) *bool {
	if c.watching == "" || !p.desktop.Settings().HDR {
		return nil
	}
	on := p.desktop.Codec(c.watching) == desktop.CodecHEVC10
	return &on
}

// sendSettings 把编码侧单项发给 c。
func (p *Portal) sendSettings(c *controller) {
	m := p.settingsMessage()
	c.hdrActive = p.hdrActive(c)
	m.GetEvent().GetStreamSettingsChanged().HdrActive = c.hdrActive
	_ = c.peer.SendControl(m)
}

// broadcastSettings 把编码侧单项发给所有已接纳的 Controller；onlyHDR 为真时只发给 HDR 是否生效有变化的。
// 观看者进出、上报编码、改设置都可能改变一个显示器的编码（见 Hub.wantCodec），影响同一显示器的其他观看者。
func (p *Portal) broadcastSettings(onlyHDR bool) {
	for _, id := range p.order {
		c := p.controllers[id]
		if c.phase != phaseAdmitted || c.peer == nil {
			continue
		}
		if now := p.hdrActive(c); onlyHDR && (now == nil) == (c.hdrActive == nil) && (now == nil || *now == *c.hdrActive) {
			continue
		}
		p.sendSettings(c)
	}
}

func (p *Portal) settingsMessage() *portalv1.ControlHostMessage {
	s := p.desktop.Settings()
	m := &portalv1.StreamSettings{FrameRateCap: portalv1.FrameRateCap_FRAME_RATE_CAP_STANDARD, EncodeBuffer: portalv1.EncodeBuffer_ENCODE_BUFFER_DEFAULT,
		BitRateCap: portalv1.BitRateCap_BIT_RATE_CAP_STANDARD, Degradation: portalv1.Degradation_DEGRADATION_STANDARD}
	if s.HighFrameRate {
		m.FrameRateCap = portalv1.FrameRateCap_FRAME_RATE_CAP_HIGH
	}
	switch s.Buffer {
	case desktop.BufferOneFrame:
		m.EncodeBuffer = portalv1.EncodeBuffer_ENCODE_BUFFER_ONE_FRAME
	case desktop.BufferHalfSecond:
		m.EncodeBuffer = portalv1.EncodeBuffer_ENCODE_BUFFER_HALF_SECOND
	}
	if s.HighBitRate {
		m.BitRateCap = portalv1.BitRateCap_BIT_RATE_CAP_DOUBLE
	}
	if s.KeepResolution {
		m.Degradation = portalv1.Degradation_DEGRADATION_KEEP_RESOLUTION
	}
	m.Chroma444, m.Hdr = s.Chroma444, s.HDR
	m.AudioBitRate = portalv1.AudioBitRate_AUDIO_BIT_RATE_96K
	if p.audio != nil {
		m.AudioBitRate = audioCeilingToProto(p.audio.Ceiling())
	}
	return controlEvent(&portalv1.ControlEvent{Event: &portalv1.ControlEvent_StreamSettingsChanged{StreamSettingsChanged: &portalv1.StreamSettingsChanged{
		Settings: m, WebcodecsReceive: true, HighQuality: true, Chroma444: p.desktop.AuxSupported(),
		Hdr: p.desktop.HDRSupported(), Audio: p.audioEnabled(),
	}}})
}

func (p *Portal) qualityMessage() *portalv1.ControlHostMessage {
	q := portalv1.Quality_QUALITY_AUTO
	switch p.desktop.Quality() {
	case desktop.QualityClear:
		q = portalv1.Quality_QUALITY_CLEAR
	case desktop.QualityNative:
		q = portalv1.Quality_QUALITY_NATIVE
	case desktop.QualitySmooth:
		q = portalv1.Quality_QUALITY_SMOOTH
	}
	return controlEvent(&portalv1.ControlEvent{Event: &portalv1.ControlEvent_QualityChanged{QualityChanged: &portalv1.QualityChanged{Quality: q}}})
}

// broadcastControl 把同一条消息发给所有已接纳的 Controller。
func (p *Portal) broadcastControl(m *portalv1.ControlHostMessage) {
	for _, id := range p.order {
		if c := p.controllers[id]; c.phase == phaseAdmitted && c.peer != nil {
			_ = c.peer.SendControl(m)
		}
	}
}

func (p *Portal) broadcastDriver() {
	for _, id := range p.order {
		if c := p.controllers[id]; c.phase == phaseAdmitted && c.peer != nil {
			_ = c.peer.SendControl(p.driverMessage(c))
		}
	}
}

// onAdmittedDriver 在接纳后调用：续连的 Driver 取消延迟释放；没有 Driver 时第一个 Full 自动成为 Driver。
func (p *Portal) onAdmittedDriver(c *controller) {
	if !p.desktopEnabled() {
		return
	}
	switch {
	case p.isDriver(c):
		p.driver.gen++
		p.syncInput()
	case p.driver.token == "" && !p.driver.locked && c.access == portalv1.AccessLevel_ACCESS_LEVEL_FULL:
		p.setDriver(c)
	}
}

// onRemovedDriver 在 Controller 移除后调用：Driver 被踢出时立即释放，断线时保留 driverGrace。
func (p *Portal) onRemovedDriver(c *controller) {
	p.driver.requests = slices.DeleteFunc(p.driver.requests, func(id string) bool { return id == c.id })
	if !p.isDriver(c) {
		return
	}
	if _, ok := p.resume[p.driver.token]; !ok {
		p.setDriver(nil)
		return
	}
	gen := p.driver.gen
	p.after(p.cfg.DriverGrace, func() {
		if p.driver.gen == gen && p.driverController() == nil {
			p.setDriver(nil)
		}
	})
}

// ToggleDriverLock 收回输入权并锁定（申请只能由 Host 用 GrantDriver 分配）；已锁定时解除锁定。
func (p *Portal) ToggleDriverLock() {
	p.post(func() {
		if !p.desktopEnabled() {
			return
		}
		p.driver.locked = !p.driver.locked
		if p.driver.locked && p.driver.token != "" {
			p.setDriver(nil) // 已广播含 host_locked 的状态
			return
		}
		p.broadcastDriver()
		p.publish(nil)
	})
}

// GrantDriver 由 Host 把输入权交给某个 Full Controller，同时解除锁定。
func (p *Portal) GrantDriver(id string) {
	p.post(func() {
		c, ok := p.controllers[id]
		if !p.desktopEnabled() || !ok || c.phase != phaseAdmitted || c.access != portalv1.AccessLevel_ACCESS_LEVEL_FULL {
			return
		}
		p.driver.locked = false
		if p.isDriver(c) {
			p.broadcastDriver()
			p.publish(nil)
			return
		}
		p.setDriver(c)
	})
}

func (p *Portal) handleDesktop(c *controller, id uint32, req any) *portalv1.ControlHostMessage {
	ack := controlResponse(&portalv1.ControlResponse{Id: id, Result: &portalv1.ControlResponse_Ack{Ack: &portalv1.Ack{}}})
	full := c.access == portalv1.AccessLevel_ACCESS_LEVEL_FULL
	switch r := req.(type) {
	case *portalv1.ControlRequest_ListDisplays:
		list, err := p.displayList()
		if err != nil {
			return controlError(id, portalv1.ErrorCode_ERROR_CODE_INTERNAL, err.Error())
		}
		return controlResponse(&portalv1.ControlResponse{Id: id, Result: &portalv1.ControlResponse_Displays{Displays: list}})
	case *portalv1.ControlRequest_WatchDisplay:
		if r.WatchDisplay.GetDisplayId() != "" && (c.peer == nil || c.peer.Video() == nil) {
			// 浏览器不支持 H.264，视频段在协商时被拒绝。
			return controlError(id, portalv1.ErrorCode_ERROR_CODE_CAPABILITY_DISABLED, "video not negotiated")
		}
		if err := p.watch(c, r.WatchDisplay.GetDisplayId()); err != nil {
			return controlError(id, portalv1.ErrorCode_ERROR_CODE_NOT_FOUND, err.Error())
		}
		return ack
	case *portalv1.ControlRequest_RequestDriver:
		if !full {
			return controlError(id, portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "")
		}
		switch {
		case p.isDriver(c):
		case p.driver.token == "" && !p.driver.locked:
			p.setDriver(c)
		default:
			// 同时提交给 Host 终端与当前 Driver，任一方都能交出。
			if !p.isRequesting(c) {
				p.driver.requests = append(p.driver.requests, c.id)
				p.publish(&Notice{Kind: NoticeDriverRequested, Controller: c.view()})
			}
			if d := p.driverController(); d != nil && d.peer != nil {
				_ = d.peer.SendControl(controlEvent(&portalv1.ControlEvent{Event: &portalv1.ControlEvent_DriverRequested{DriverRequested: &portalv1.DriverRequested{
					ControllerId: c.id, DisplayName: c.displayName,
				}}}))
			}
		}
		return ack
	case *portalv1.ControlRequest_ReleaseDriver:
		if !p.isDriver(c) {
			return controlError(id, portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "")
		}
		to := r.ReleaseDriver.GetToControllerId()
		if to == "" {
			p.setDriver(nil)
			return ack
		}
		t, ok := p.controllers[to]
		if !ok || t.phase != phaseAdmitted || t.access != portalv1.AccessLevel_ACCESS_LEVEL_FULL {
			return controlError(id, portalv1.ErrorCode_ERROR_CODE_NOT_FOUND, "")
		}
		p.setDriver(t)
		return ack
	case *portalv1.ControlRequest_SetVideoCodecs:
		c.codecs = r.SetVideoCodecs.GetCodecs()
		c.preferred = r.SetVideoCodecs.GetPreferred()
		p.syncCodecs(c)
		return ack
	case *portalv1.ControlRequest_GetVideoTiming:
		return controlResponse(&portalv1.ControlResponse{Id: id, Result: &portalv1.ControlResponse_VideoTiming{VideoTiming: p.videoTiming(c)}})
	case *portalv1.ControlRequest_SetQuality:
		if !p.isDriver(c) {
			return controlError(id, portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "")
		}
		q, ok := qualityFromProto(r.SetQuality.GetQuality())
		if !ok {
			return controlError(id, portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "unknown quality")
		}
		if q != p.desktop.Quality() {
			p.desktop.SetQuality(q)
			p.broadcastControl(p.qualityMessage())
		}
		return ack
	case *portalv1.ControlRequest_SetStreamSettings:
		if !p.isDriver(c) {
			return controlError(id, portalv1.ErrorCode_ERROR_CODE_PERMISSION_DENIED, "")
		}
		s, ok := settingsFromProto(r.SetStreamSettings.GetSettings())
		if !ok {
			return controlError(id, portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "unknown stream settings")
		}
		// 音频码率上限单独比较：改它不重新开始画面的采集。未指定（旧版网页）表示不修改。
		ceiling, audioSet := audioCeilingFromProto(r.SetStreamSettings.GetSettings().GetAudioBitRate())
		if !audioSet && r.SetStreamSettings.GetSettings().GetAudioBitRate() != portalv1.AudioBitRate_AUDIO_BIT_RATE_UNSPECIFIED {
			return controlError(id, portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "unknown audio bit rate")
		}
		changed := false
		if s != p.desktop.Settings() {
			p.desktop.SetSettings(s)
			changed = true
		}
		if audioSet && p.audio != nil && ceiling != p.audio.Ceiling() {
			p.audio.SetCeiling(ceiling)
			changed = true
		}
		if changed {
			p.broadcastSettings(false)
		}
		return ack
	case *portalv1.ControlRequest_SetReceiveOptions:
		// 只对当前 P2P 连接有效：续连后是新的视频轨，网页重新发送。
		if c.peer != nil && c.peer.Video() != nil {
			c.peer.Video().SetLowDelay(r.SetReceiveOptions.GetLowLatencyJitterBuffer())
		}
		c.webcodecs = r.SetReceiveOptions.GetWebcodecs()
		p.syncAux(c)
		c.audioMuted = r.SetReceiveOptions.GetAudioMuted()
		p.syncAudio(c)
		return ack
	case *portalv1.ControlRequest_RequestKeyframe:
		if c.watching != "" {
			p.desktop.Keyframe(c.watching)
		}
		return ack
	}
	return controlError(id, portalv1.ErrorCode_ERROR_CODE_INVALID_ARGUMENT, "unknown request")
}

// videoTiming 汇总 c 的视频时钟映射与 Host 内各段耗时（延迟测量）。
func (p *Portal) videoTiming(c *controller) *portalv1.VideoTiming {
	t := &portalv1.VideoTiming{HostTimeUs: unixMicro(time.Now())}
	if c.peer == nil || c.peer.Video() == nil {
		return t
	}
	v := c.peer.Video()
	if ts, at, ok := v.Clock(); ok {
		t.HasClock, t.RtpTimestamp, t.CapturedUs = true, ts, unixMicro(at)
	}
	if tm, ok := p.desktop.Timing(v); ok {
		t.Queue, t.Encode, t.Send = durationStats(tm.Queue), durationStats(tm.Encode), durationStats(tm.Send)
	}
	return t
}

// clockBase：延迟测量的时刻都按单调时钟相对它换算成 Unix 微秒，系统时间中途被调整也不会让两者错开。
var clockBase = time.Now()

func unixMicro(t time.Time) int64 {
	return clockBase.UnixMicro() + t.Sub(clockBase).Microseconds()
}

func durationStats(p desktop.Percentiles) *portalv1.DurationStats {
	return &portalv1.DurationStats{P50Us: uint32(p.P50.Microseconds()), P95Us: uint32(p.P95.Microseconds()), Frames: uint32(p.N)}
}

// syncCodecs 把 c 能接收的编码与偏好交给 Hub：Controller 上报了愿意接收，并且 answer 中协商出了这种编码（见 ADR-0012）。
func (p *Portal) syncCodecs(c *controller) {
	if c.peer == nil || c.peer.Video() == nil {
		return
	}
	var codecs []desktop.Codec
	for _, x := range []struct {
		proto      portalv1.VideoCodec
		codec      desktop.Codec
		negotiated bool
	}{
		{portalv1.VideoCodec_VIDEO_CODEC_AV1, desktop.CodecAV1, c.peer.AV1()},
		{portalv1.VideoCodec_VIDEO_CODEC_H265_MAIN, desktop.CodecHEVC, c.peer.H265Main()},
		{portalv1.VideoCodec_VIDEO_CODEC_H265_MAIN10, desktop.CodecHEVC10, c.peer.H265()},
	} {
		if x.negotiated && slices.Contains(c.codecs, x.proto) {
			codecs = append(codecs, x.codec)
		}
	}
	var prefer desktop.Codec
	switch c.preferred {
	case portalv1.VideoCodec_VIDEO_CODEC_AV1:
		prefer = desktop.CodecAV1
	case portalv1.VideoCodec_VIDEO_CODEC_H265_MAIN:
		prefer = desktop.CodecHEVC
	}
	p.desktop.SetCodecs(c.peer.Video(), codecs, prefer)
	p.broadcastSettings(true)
}

// syncAux 把 c 的色度辅助轨交给 Hub：走接收路径 B，并且协商出了辅助视频段时打开。
func (p *Portal) syncAux(c *controller) {
	if c.peer == nil || c.peer.Video() == nil {
		return
	}
	var aux desktop.Writer
	if a := c.peer.Aux(); a != nil && c.webcodecs {
		aux = a
	}
	p.desktop.SetAux(c.peer.Video(), aux)
}

func (p *Portal) displayList() (*portalv1.DisplayList, error) {
	ds, err := p.desktop.Displays()
	if err != nil {
		return nil, err
	}
	list := &portalv1.DisplayList{}
	for _, d := range ds {
		list.Displays = append(list.Displays, &portalv1.Display{
			Id: d.ID, Name: d.Name, Width: uint32(d.Width), Height: uint32(d.Height), Primary: d.Primary,
		})
	}
	return list, nil
}

// watch 把 c 的视频轨切到 displayID（空表示停止观看）。
func (p *Portal) watch(c *controller, displayID string) error {
	if c.watching == displayID || c.peer == nil {
		return nil
	}
	if displayID == "" {
		p.unwatch(c)
		return nil
	}
	w := c.peer.Video()
	if w == nil {
		return errors.New("no video")
	}
	if err := p.desktop.Attach(displayID, w); err != nil {
		return err
	}
	if c.watching != "" {
		p.desktop.Detach(c.watching, w)
	}
	c.watching = displayID
	p.syncInput()
	p.sendCursor(c)
	p.syncAudio(c)
	if c.bandwidth > 0 {
		// 停止观看时 Hub 忘掉了它的估计，GCC 又只在估计变化时回调：把已知的估计再交一次，不从档位码率重新灌。
		p.onBandwidth(c, c.bandwidth)
	}
	p.broadcastSettings(true)
	return nil
}

func (p *Portal) unwatch(c *controller) {
	if c.watching == "" {
		return
	}
	if c.peer != nil {
		p.desktop.Detach(c.watching, c.peer.Video())
	}
	c.watching = ""
	p.syncInput()
	p.syncAudio(c)
	p.broadcastSettings(true)
}
