package desktop

import "testing"

func TestHEVCKeyframe(t *testing.T) {
	vps := []byte{0, 0, 0, 1, 0x40, 0x01, 0x0c}
	idr := []byte{0, 0, 0, 1, 0x26, 0x01, 0xaf} // IDR_W_RADL（19）
	cra := []byte{0, 0, 1, 0x2a, 0x01, 0xaf}    // CRA（21）
	trail := []byte{0, 0, 0, 1, 0x02, 0x01, 0xd0}
	cases := []struct {
		name     string
		data     []byte
		key, vps bool
	}{
		{"VPS + IDR", append(append([]byte{}, vps...), idr...), true, true},
		{"IDR", idr, true, false},
		{"CRA", cra, true, false},
		{"TRAIL", trail, false, false},
		{"空", nil, false, false},
	}
	for _, c := range cases {
		if got := hevcKeyframe(c.data); got != c.key {
			t.Errorf("%s：hevcKeyframe = %v，应为 %v", c.name, got, c.key)
		}
		if got := hevcHasVPS(c.data); got != c.vps {
			t.Errorf("%s：hevcHasVPS = %v，应为 %v", c.name, got, c.vps)
		}
	}
}
