package main

import (
	"syscall"
	"unsafe"
)

func rss() int64 {
	var c struct {
		CB, PageFaultCount                 uint32
		PeakWorkingSetSize, WorkingSetSize uintptr
		Other                              [6]uintptr
	}
	c.CB = uint32(unsafe.Sizeof(c))
	if ok, _, _ := syscall.NewLazyDLL("psapi.dll").NewProc("GetProcessMemoryInfo").Call(^uintptr(0), uintptr(unsafe.Pointer(&c)), uintptr(c.CB)); ok != 0 {
		return int64(c.WorkingSetSize)
	}
	return -1
}
