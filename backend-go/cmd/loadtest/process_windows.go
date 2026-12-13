//go:build windows

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var getMemory = windows.NewLazySystemDLL("psapi.dll").NewProc("GetProcessMemoryInfo")

// PROCESS_MEMORY_COUNTERS uses pointer-width counters on both Win32 and Win64.
type memoryCounters struct {
	Size, Faults               uint32
	PeakWorkingSet, WorkingSet uintptr
	PoolAndPagefile            [6]uintptr
}

func sample(pid int) (usage, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_INFORMATION|windows.PROCESS_VM_READ, false, uint32(pid))
	if err != nil {
		return usage{}, err
	}
	defer windows.CloseHandle(h)
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return usage{}, err
	}
	var m memoryCounters
	m.Size = uint32(unsafe.Sizeof(m))
	if ok, _, err := getMemory.Call(uintptr(h), uintptr(unsafe.Pointer(&m)), uintptr(m.Size)); ok == 0 {
		return usage{}, err
	}
	ticks := func(t windows.Filetime) uint64 { return uint64(t.HighDateTime)<<32 | uint64(t.LowDateTime) }
	return usage{seconds: float64(ticks(kernel)+ticks(user)) / 1e7, rss: uint64(m.WorkingSet)}, nil
}
