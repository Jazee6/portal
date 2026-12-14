package openh264

import "golang.org/x/sys/windows"

func dlopen(path string) (uintptr, error) {
	// 只从给出的完整路径加载，依赖只在 System32 中查找（Cisco 的 DLL 只导入 kernel32.dll），不从缓存目录加载其他 DLL。
	h, err := windows.LoadLibraryEx(path, 0, windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	return uintptr(h), err
}

func dlsym(lib uintptr, name string) (uintptr, error) {
	return windows.GetProcAddress(windows.Handle(lib), name)
}

func dlclose(lib uintptr) { _ = windows.FreeLibrary(windows.Handle(lib)) }
