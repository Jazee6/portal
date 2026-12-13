//go:build darwin || windows

package desktop

import "testing"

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
