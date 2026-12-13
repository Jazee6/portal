package desktop

import (
	"testing"
	"time"
)

// settleMain 把主码流补到收敛（小帧），返回之后的时间。
func settleMain(t *testing.T, r *refiner, now time.Time) time.Time {
	t.Helper()
	for range refineMax {
		at, ok := r.due(now)
		if !ok {
			return now
		}
		now = later(now, at)
		if aux, _ := r.refined(now); aux {
			return now
		}
		now = now.Add(time.Millisecond)
		r.output(now, 100)
	}
	t.Fatal("主码流补清没有停下")
	return now
}

func TestRefinerAuxAfterMain(t *testing.T) {
	t0 := time.Unix(1000, 0)
	r := newRefiner("1", 8_000_000, 60, false, nil)
	r.setAux(t0, true)
	r.changed(t0)
	// 主码流阶段的帧不是辅助帧。
	now := t0.Add(refineAfter)
	if aux, key := r.refined(now); aux || key {
		t.Fatal("主码流阶段不应出辅助帧")
	}
	r.output(now, 100)
	for i := 1; ; i++ {
		at, ok := r.due(now)
		if !ok {
			t.Fatal("主码流补完后应进入辅助阶段")
		}
		now = later(now, at)
		aux, key := r.refined(now)
		if aux {
			if !key {
				t.Fatal("辅助阶段的第一帧应为关键帧")
			}
			if i < refineMin {
				t.Fatalf("主码流只补了 %d 帧就进入辅助阶段", i)
			}
			break
		}
		now = now.Add(time.Millisecond)
		r.output(now, 100)
	}
	// 辅助关键帧很大：之后按码率排空。
	now = now.Add(time.Millisecond)
	r.output(now, 200_000)
	at, ok := r.due(now)
	if !ok || at.Sub(now) != 200*time.Millisecond {
		t.Fatalf("辅助关键帧后应等 200 ms 排空：%v %v", at.Sub(now), ok)
	}
	now = at
	if aux, key := r.refined(now); !aux || key {
		t.Fatalf("辅助阶段的后续帧：aux=%v key=%v", aux, key)
	}
	r.output(now, 100)
	// 辅助阶段同样收敛后停下，不再回到主码流。
	for range refineMax {
		at, ok := r.due(now)
		if !ok {
			break
		}
		now = later(now, at)
		if aux, _ := r.refined(now); !aux {
			t.Fatal("辅助阶段结束前又出了主码流的补清帧")
		}
		r.output(now, 100)
	}
	if _, ok := r.due(now); ok {
		t.Fatal("辅助阶段应停下")
	}
	// 画面变化：重新从主码流开始。
	r.changed(now)
	now = now.Add(refineAfter)
	if aux, _ := r.refined(now); aux {
		t.Fatal("画面变化后应从主码流开始")
	}
}

func TestRefinerAuxToggle(t *testing.T) {
	t0 := time.Unix(1000, 0)
	r := newRefiner("1", 8_000_000, 60, false, nil)
	r.changed(t0)
	now := settleMain(t, r, t0.Add(refineAfter))
	if _, ok := r.due(now); ok {
		t.Fatal("没开辅助时主码流补完就停下")
	}
	// 静止中打开：直接开始辅助阶段，从关键帧开始。
	r.setAux(now, true)
	at, ok := r.due(now)
	if !ok {
		t.Fatal("打开辅助后应开始辅助阶段")
	}
	now = later(now, at)
	if aux, key := r.refined(now); !aux || !key {
		t.Fatalf("aux=%v key=%v，应为辅助关键帧", aux, key)
	}
	// 关键帧没能提交：下一次仍要关键帧。
	r.retry(now, now.Add(time.Millisecond))
	now = now.Add(time.Millisecond)
	if aux, key := r.refined(now); !aux || !key {
		t.Fatalf("重试时 aux=%v key=%v，应仍为辅助关键帧", aux, key)
	}
	r.output(now, 1000)
	// 关闭：辅助阶段停下。
	r.setAux(now, false)
	if _, ok := r.due(now); ok {
		t.Fatal("关闭辅助后应停下")
	}
	// 再打开：这次静止的主码流已补完，重新从辅助关键帧开始。
	r.setAux(now, true)
	if aux, key := r.refined(now); !aux || !key {
		t.Fatalf("再次打开：aux=%v key=%v", aux, key)
	}
}

func TestRefinerAuxOffForLowDelay(t *testing.T) {
	t0 := time.Unix(1000, 0)
	r := newRefiner("1", 8_000_000, 60, true, nil)
	r.setAux(t0, true)
	r.changed(t0)
	if _, ok := r.due(t0.Add(time.Second)); ok {
		t.Fatal("一帧缓冲时不补清，也不补辅助帧")
	}
}
