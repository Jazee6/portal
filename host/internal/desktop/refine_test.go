package desktop

import (
	"testing"
	"time"
)

func TestRefinerStartsAfterStill(t *testing.T) {
	t0 := time.Unix(1000, 0)
	r := newRefiner("1", 8_000_000, 60, false, nil)
	if _, ok := r.due(t0); ok {
		t.Fatal("没有编码过画面时不应补清")
	}
	r.changed(t0)
	at, ok := r.due(t0)
	if !ok || !at.Equal(t0.Add(refineAfter)) {
		t.Fatalf("due = %v %v，应为静止 %v 后", at, ok, refineAfter)
	}
	// 静止期间又有变化：重新计时。
	t1 := t0.Add(150 * time.Millisecond)
	r.changed(t1)
	if at, _ := r.due(t1); !at.Equal(t1.Add(refineAfter)) {
		t.Fatalf("变化后应重新计时：%v", at)
	}
}

func TestRefinerOffForLowDelay(t *testing.T) {
	t0 := time.Unix(1000, 0)
	r := newRefiner("1", 8_000_000, 60, true, nil)
	r.changed(t0)
	if _, ok := r.due(t0.Add(time.Second)); ok {
		t.Fatal("一帧缓冲时不应补清")
	}
}

func TestRefinerPacesByDrain(t *testing.T) {
	t0 := time.Unix(1000, 0)
	r := newRefiner("1", 8_000_000, 60, false, nil)
	r.changed(t0)
	now := t0.Add(refineAfter)
	r.refined(now)
	// 等输出期间不补下一帧。
	if at, _ := r.due(now); !at.Equal(now.Add(refineWait)) {
		t.Fatalf("等输出时 due = %v", at)
	}
	// 100 KB 在 8 Mbps 下要 100 ms 才发完。
	out := now.Add(5 * time.Millisecond)
	r.output(out, 100_000)
	if at, _ := r.due(out); !at.Equal(out.Add(100 * time.Millisecond)) {
		t.Fatalf("应等到排空：due = %v，期望 %v", at.Sub(out), 100*time.Millisecond)
	}
	// 码率降低后，同样大小的帧要更久才发完。
	r.setRate(4_000_000, 60)
	now = out.Add(100 * time.Millisecond)
	r.refined(now)
	r.output(now, 50_000)
	if at, _ := r.due(now); !at.Equal(now.Add(100 * time.Millisecond)) {
		t.Fatalf("4 Mbps 下 50 KB 应排空 100 ms：%v", at.Sub(now))
	}
	r.setRate(8_000_000, 60)
	out = now.Add(100 * time.Millisecond)
	// 小帧：按帧间隔。
	now = out.Add(100 * time.Millisecond)
	r.refined(now)
	r.output(now.Add(time.Millisecond), 100)
	if at, _ := r.due(now); !at.Equal(now.Add(time.Second / 60)) {
		t.Fatalf("小帧后应按帧间隔：%v", at.Sub(now))
	}
}

// step 补一帧：到时提交，输出 n 字节（n < 0 表示一直没有输出），返回之后的时间。
func refineStep(t *testing.T, r *refiner, now time.Time, n int) (time.Time, bool) {
	t.Helper()
	at, ok := r.due(now)
	if !ok {
		return now, false
	}
	now = later(now, at)
	r.refined(now)
	if n >= 0 {
		now = now.Add(time.Millisecond)
		r.output(now, n)
	}
	return now, true
}

func TestRefinerSettles(t *testing.T) {
	t0 := time.Unix(1000, 0)
	r := newRefiner("1", 8_000_000, 60, false, nil)
	r.changed(t0)
	now := t0
	small := 8_000_000 / 60 / 8 / refineSmall / 2
	// 开头的小帧不算收敛（至少 refineMin 帧），中间的大帧打断连续计数。
	sizes := []int{small, small, small, 200_000, small, small}
	for i, n := range sizes {
		var ok bool
		if now, ok = refineStep(t, r, now, n); !ok {
			t.Fatalf("第 %d 帧前就停了", i+1)
		}
	}
	if _, ok := r.due(now); !ok {
		t.Fatal("大帧之后只有两帧小帧，不应停")
	}
	now, _ = refineStep(t, r, now, small)
	if _, ok := r.due(now); ok {
		t.Fatal("连续三帧小帧后应停止")
	}
	if r.n != len(sizes)+1 {
		t.Fatalf("补了 %d 帧", r.n)
	}
}

func TestRefinerBacksOffOnDrop(t *testing.T) {
	t0 := time.Unix(1000, 0)
	r := newRefiner("1", 2_000_000, 60, false, nil)
	r.changed(t0)
	now := t0
	// 编码器一直丢帧：每次退避，不算收敛，直到 refineMax 次。
	for i := range refineMax {
		var ok bool
		before := now
		if now, ok = refineStep(t, r, now, 0); !ok {
			t.Fatalf("第 %d 次就停了", i+1)
		}
		if at, ok := r.due(now); ok && i > 0 && at.Sub(before) < refineBackoff {
			t.Fatalf("丢帧后应退避 %v：%v", refineBackoff, at.Sub(before))
		}
	}
	if _, ok := r.due(now); ok {
		t.Fatal("超过 refineMax 次后应停止")
	}
}

func TestRefinerNoOutputCountsAsDrop(t *testing.T) {
	t0 := time.Unix(1000, 0)
	r := newRefiner("1", 8_000_000, 60, false, nil)
	r.changed(t0)
	now, _ := refineStep(t, r, t0, -1)
	// 一直等不到输出：超时后按丢帧处理，退避后再试。
	late := now.Add(refineWait)
	at, ok := r.due(late)
	if !ok || !at.Equal(late.Add(refineBackoff)) {
		t.Fatalf("超时后 due = %v %v", at.Sub(late), ok)
	}
	if r.waiting {
		t.Fatal("超时后不应再等输出")
	}
}

func TestRefinerChangeCancels(t *testing.T) {
	t0 := time.Unix(1000, 0)
	r := newRefiner("1", 8_000_000, 60, false, nil)
	r.changed(t0)
	now, _ := refineStep(t, r, t0, 10_000)
	now, _ = refineStep(t, r, now, 10_000)
	r.changed(now)
	if r.n != 0 || r.waiting {
		t.Fatalf("变化后应从头开始：n=%d waiting=%v", r.n, r.waiting)
	}
	// 变化帧的输出只计入排空时间。
	r.output(now.Add(time.Millisecond), 10)
	if at, _ := r.due(now); !at.Equal(now.Add(refineAfter)) {
		t.Fatalf("due = %v", at.Sub(now))
	}
}

func TestRefinerSyncOutputAndRetry(t *testing.T) {
	t0 := time.Unix(1000, 0)
	r := newRefiner("1", 8_000_000, 60, false, nil)
	r.changed(t0)
	now := t0.Add(refineAfter)
	// 同步编码器在提交的调用里就输出：refined 在提交之前调用，输出照样算到补清帧上。
	r.refined(now)
	r.output(now, 100)
	if r.waiting || r.small != 1 {
		t.Fatalf("waiting=%v small=%d", r.waiting, r.small)
	}
	// 提交失败：撤回，到时再试。
	now = now.Add(time.Second / 60)
	r.refined(now)
	r.retry(now, now.Add(5*time.Millisecond))
	if r.n != 1 || r.waiting {
		t.Fatalf("撤回后 n=%d waiting=%v", r.n, r.waiting)
	}
	if at, _ := r.due(now); !at.Equal(now.Add(5 * time.Millisecond)) {
		t.Fatalf("due = %v", at.Sub(now))
	}
}

func TestRefinerWake(t *testing.T) {
	old := refineAfter
	refineAfter = 10 * time.Millisecond
	defer func() { refineAfter = old }()
	woke := make(chan struct{}, 1)
	r := newRefiner("1", 8_000_000, 60, false, func() { woke <- struct{}{} })
	defer r.close()
	r.changed(time.Now())
	select {
	case <-woke:
	case <-time.After(time.Second):
		t.Fatal("没有按时唤醒")
	}
}

// 画面持续变化、编码器超出码率时排空欠债有上限：静止后补清不会被推迟几十秒。
func TestRefinerDrainCapped(t *testing.T) {
	r := newRefiner("1", 1_000_000, 60, false, nil)
	now := time.Now()
	for i := range 600 {
		r.output(now.Add(time.Duration(i)*time.Second/60), 1_000_000/8/60*2) // 两倍码率
	}
	end := now.Add(10 * time.Second)
	if r.drain.After(end.Add(refineMaxDrain)) {
		t.Fatalf("排空时间推迟到 %v 之后", r.drain.Sub(end))
	}
}
