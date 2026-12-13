//go:build darwin || windows

package desktop

import (
	"errors"
	"testing"
	"time"

	"portal.vuiki.com/host/internal/openh264"
)

func TestSoftSize(t *testing.T) {
	for _, c := range []struct{ w, h, ww, wh int }{
		{1920, 1080, 1920, 1080},
		{1280, 801, 1280, 800},
		{2560, 1440, 1920, 1080},
		{3840, 2160, 1920, 1080},
		{2560, 1600, 1820, 1138},
	} {
		w, h := softSize(c.w, c.h)
		if w != c.ww || h != c.wh || w*h > softMaxPixels {
			t.Errorf("softSize(%d, %d) = %d×%d, want %d×%d", c.w, c.h, w, h, c.ww, c.wh)
		}
	}
}

// 加载结果的通知：回调注册得晚（Windows 在 NewSource 里就开始加载）时补发，同样的结果只通知一次。
func TestSoftNotify(t *testing.T) {
	reset := func() {
		softMu.Lock()
		softLib, softErr, softNotify, softNoted = nil, nil, nil, map[bool]bool{}
		softMu.Unlock()
	}
	reset()
	t.Cleanup(reset)
	got := make(chan error, 4)
	wait := func() (error, bool) {
		select {
		case err := <-got:
			return err, true
		case <-time.After(time.Second):
			return nil, false
		}
	}

	// 先失败、后注册：补发失败。
	fail := errors.New("offline")
	softDone(nil, fail)
	OnOpenH264(func(err error) { got <- err })
	if err, ok := wait(); !ok || err != fail {
		t.Fatalf("late registration after failure: %v %v", err, ok)
	}
	// 同样的失败不重复通知。
	softDone(nil, fail)
	if _, ok := wait(); ok {
		t.Fatal("failure notified twice")
	}
	// 之后成功：通知成功。
	lib := &openh264.Lib{}
	softDone(lib, nil)
	if err, ok := wait(); !ok || err != nil {
		t.Fatalf("success: %v %v", err, ok)
	}

	// 先成功、后注册：补发成功。
	reset()
	softDone(lib, nil)
	OnOpenH264(func(err error) { got <- err })
	if err, ok := wait(); !ok || err != nil {
		t.Fatalf("late registration after success: %v %v", err, ok)
	}
	OnOpenH264(func(err error) { got <- err })
	if _, ok := wait(); ok {
		t.Fatal("success notified twice")
	}
}
