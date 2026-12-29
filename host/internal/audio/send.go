package audio

import "sync"

// maxQueued 是排队等待写给一个收听者的 Opus 包数上限（0.5 秒）。平时队列是空的，见 desktop 包的 maxQueued。
const maxQueued = 25

// sender 把 Opus 包按顺序写给一个收听者，在自己的 goroutine 上：它写不动时，采集和其他收听者照常。
type sender struct {
	w Writer

	mu     sync.Mutex
	queue  []outPacket
	active bool
	closed bool
}

type outPacket struct {
	pos  uint64
	data []byte
}

// push 排队一个包，不阻塞；排满时丢掉最早的。data 之后不能再改。
func (s *sender) push(pos uint64, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if len(s.queue) >= maxQueued {
		s.queue = s.queue[1:]
	}
	s.queue = append(s.queue, outPacket{pos, data})
	if !s.active {
		s.active = true
		go s.run()
	}
}

func (s *sender) run() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(s.queue) > 0 {
		p := s.queue[0]
		s.queue = s.queue[1:]
		s.mu.Unlock()
		_ = s.w.WritePacket(p.pos, p.data)
		s.mu.Lock()
	}
	s.queue, s.active = nil, false
}

// close 丢掉还没写的包，之后不再写。
func (s *sender) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queue, s.closed = nil, true
}
