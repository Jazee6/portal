package audio

import (
	"errors"
	"runtime"
	"testing"
	"unsafe"
)

// TestWinAudioPath 报告默认输出设备的混音格式，以及环回采集用的是 AUTOCONVERTPCM 还是按混音格式自己转换（见 openDevice）。
func TestWinAudioPath(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := check("CoInitializeEx", syscallN(procCoInitializeEx, 0, coinitMultithreaded)); err != nil {
		t.Fatal(err)
	}
	defer syscallN(procCoUninitialize)
	var enum com
	if err := check("CoCreateInstance", syscallN(procCoCreateInstance, uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&enum)))); err != nil {
		t.Fatal(err)
	}
	defer enum.release()
	d, err := openDevice(enum)
	if he := (*hrError)(nil); errors.As(err, &he) && he.hr == 0x80070490 {
		// HRESULT_FROM_WIN32(ERROR_NOT_FOUND)：没有输出设备（CI 的 Windows runner）。
		t.Skip("没有默认输出设备")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	var p uintptr
	if err := check("GetMixFormat", vcall(d.client, 8, uintptr(unsafe.Pointer(&p)))); err != nil {
		t.Fatal(err)
	}
	f := *(*waveFormatExtensible)(cPtr(p))
	syscallN(procCoTaskMemFree, p)
	path := "AUTOCONVERTPCM"
	if d.convert != nil {
		path = "混音格式 + 自己转换"
	}
	t.Logf("设备 %s：混音格式 tag=0x%x %d 声道 %d Hz %d bit mask=0x%x；采集路径：%s", d.id, f.FormatTag, f.Channels, f.SamplesPerSec, f.BitsPerSample, f.ChannelMask, path)
}
