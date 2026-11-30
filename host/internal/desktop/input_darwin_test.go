//go:build darwin

package desktop

import "testing"

func TestDisplayBounds(t *testing.T) {
	if err := loadInput(); err != nil {
		t.Fatal(err)
	}
	r := cgDisplayBounds(cgMainDisplayID())
	if r.Size.W == 0 && r.Size.H == 0 {
		t.Skip("没有显示器")
	}
	if r.Origin != (cgPoint{}) || r.Size.W <= 0 || r.Size.H <= 0 {
		t.Fatalf("主显示器 bounds：%+v", r)
	}
}

func TestDisplayPoint(t *testing.T) {
	r := cgRect{Origin: cgPoint{X: -1440, Y: 100}}
	r.Size.W, r.Size.H = 1440, 900
	cases := []struct {
		x, y float64
		want cgPoint
	}{
		{0, 0, cgPoint{-1440, 100}},
		{0.5, 0.5, cgPoint{-720, 550}},
		{1, 1, cgPoint{-1, 999}},
		{-3, 7, cgPoint{-1440, 999}},
	}
	for _, c := range cases {
		if got, ok := displayPoint(r, c.x, c.y); !ok || got != c.want {
			t.Errorf("displayPoint(%v, %v) = %+v, 期望 %+v", c.x, c.y, got, c.want)
		}
	}
	if _, ok := displayPoint(cgRect{}, 0.5, 0.5); ok {
		t.Error("空 bounds 应返回 false")
	}
}
