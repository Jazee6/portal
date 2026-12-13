package openh264

import "golang.org/x/sys/windows"

func dlopen(path string) (uintptr, error) {
	// 只从给出的完整路径加载，依赖只在系统目录中查找。
	h, err := windows.LoadLibraryEx(path, 0, windows.LOAD_LIBRARY_SEARCH_DLL_LOAD_DIR|windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	return uintptr(h), err
}

func dlsym(lib uintptr, name string) (uintptr, error) {
	return windows.GetProcAddress(windows.Handle(lib), name)
}

func dlclose(lib uintptr) { _ = windows.FreeLibrary(windows.Handle(lib)) }
