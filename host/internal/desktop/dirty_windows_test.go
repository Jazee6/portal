//go:build windows

package desktop

import (
	"fmt"
	"hash/fnv"
	"testing"
	"time"
	"unsafe"
)

// 记录 10 秒内 DXGI 每次交来的画面：时间、累计帧数、脏矩形，并比较每个脏矩形里的像素和上次是否相同，
// 找出没人操作时谁在刷屏（见 minorChange）。只记录，不判失败；要在交互会话里跑（计划任务 /it）：
//
//	desktop.test.exe -test.v -test.run TestWinDirtyProbe
func TestWinDirtyProbe(t *testing.T) {
	src, err := NewSource()
	if err != nil {
		t.Fatal(err)
	}
	ds, _ := src.Displays()
	c := &capture{}
	defer c.teardown()
	if err := c.setup(ds[0].ID, StreamConfig{Quality: QualityClear, Codec: CodecH264}, func(Sample) {}, nil, false); err != nil {
		t.Fatal(err)
	}
	type rect struct{ L, T, R, B int32 }
	buf := make([]byte, 1<<16)
	// 整屏回读到暂存纹理，只对脏矩形里的像素算哈希：看重画是不是真的改了内容。
	bpp := 4
	if c.format == dxgiFormatRGBA16F {
		bpp = 8
	}
	stg, err := c.texture(c.w, c.h, c.format, d3d11UsageStaging, 0, d3d11CPUAccessRead)
	if err != nil {
		t.Fatal(err)
	}
	defer stg.release()
	last := map[rect]uint64{}
	same, diff := map[rect]int{}, map[rect]int{}
	hashRect := func(d rect) uint64 {
		var m mappedSubresource
		if check("Map", vcall(c.ctx, ctxMap, uintptr(stg), 0, d3d11MapRead, 0, uintptr(unsafe.Pointer(&m)))) != nil {
			return 0
		}
		defer vcall(c.ctx, ctxUnmap, uintptr(stg), 0)
		h := fnv.New64a()
		all := unsafe.Slice((*byte)(cPtr(m.Data)), int(m.RowPitch)*c.h)
		for y := int(d.T); y < int(d.B); y++ {
			off := y*int(m.RowPitch) + int(d.L)*bpp
			h.Write(all[off : off+int(d.R-d.L)*bpp])
		}
		return h.Sum64()
	}
	t0 := time.Now()
	frames, empty := 0, 0
	for time.Since(t0) < 10*time.Second {
		var fi outduplFrameInfo
		var res com
		r := vcall(c.dup, dupAcquireNextFrame, 100, uintptr(unsafe.Pointer(&fi)), uintptr(unsafe.Pointer(&res)))
		if uint32(r) == dxgiErrorWaitTimeout {
			continue
		}
		if err := check("AcquireNextFrame", r); err != nil {
			t.Fatal(err)
		}
		if fi.LastPresentTime != 0 {
			frames++
			var need uint32
			var rects []rect
			if fi.TotalMetadataSize > 0 && check("GetFrameDirtyRects", vcall(c.dup, dupGetDirtyRects, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&need)))) == nil {
				rects = unsafe.Slice((*rect)(unsafe.Pointer(&buf[0])), need/16)
			}
			tag := ""
			if res != 0 && len(rects) > 0 && len(rects) <= 4 {
				if tex, err := res.query(&iidID3D11Texture2D); err == nil {
					vcall(c.ctx, ctxCopyResource, uintptr(stg), uintptr(tex))
					tex.release()
					for _, d := range rects {
						hv := hashRect(d)
						if old, ok := last[d]; ok {
							if old == hv {
								same[d]++
								tag += " same"
							} else {
								diff[d]++
								tag += " CHANGED"
							}
						}
						last[d] = hv
					}
				}
			}
			var moveNeed uint32
			_ = check("GetFrameMoveRects", vcall(c.dup, dupGetMoveRects, uintptr(len(buf)), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&moveNeed))))
			if len(rects) == 0 && moveNeed == 0 {
				empty++
			}
			s := ""
			for i, d := range rects {
				if i == 6 {
					s += " …"
					break
				}
				s += fmt.Sprintf(" [%d,%d %dx%d]", d.L, d.T, d.R-d.L, d.B-d.T)
			}
			t.Logf("%7.3fs acc=%d meta=%d dirty=%d move=%d%s%s", time.Since(t0).Seconds(), fi.AccumulatedFrames, fi.TotalMetadataSize, len(rects), moveNeed/24, s, tag)
		}
		res.release()
		vcall(c.dup, dupReleaseFrame)
	}
	t.Logf("frames=%d emptyDirty=%d", frames, empty)
	for d, n := range same {
		t.Logf("rect [%d,%d %dx%d]: same=%d changed=%d", d.L, d.T, d.R-d.L, d.B-d.T, n, diff[d])
	}
	for d, n := range diff {
		if same[d] == 0 {
			t.Logf("rect [%d,%d %dx%d]: same=0 changed=%d", d.L, d.T, d.R-d.L, d.B-d.T, n)
		}
	}
}
