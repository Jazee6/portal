package rtc

import (
	"testing"
	"time"
)

// Do 按顺序执行，前一个没做完时不阻塞调用方。
func TestPeerDo(t *testing.T) {
	p := &Peer{}
	block, done := make(chan struct{}), make(chan int, 3)
	p.Do(func() { <-block; done <- 1 })
	p.Do(func() { done <- 2 })
	p.Do(func() { done <- 3 })
	select {
	case n := <-done:
		t.Fatalf("第 %d 个没有等前面的", n)
	case <-time.After(20 * time.Millisecond):
	}
	close(block)
	for want := 1; want <= 3; want++ {
		select {
		case n := <-done:
			if n != want {
				t.Fatalf("执行顺序：得到 %d，应为 %d", n, want)
			}
		case <-time.After(time.Second):
			t.Fatal("没有执行完")
		}
	}
}
