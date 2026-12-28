package system

import (
	"syscall"
	"time"
	"unsafe"
)

// kernel32 is always loaded from the system folder, so these can't be
// swapped for a DLL placed next to the program.
var (
	kernel32             = syscall.NewLazyDLL("kernel32.dll")
	globalMemoryStatusEx = kernel32.NewProc("GlobalMemoryStatusEx")
	getProcessMemoryInfo = kernel32.NewProc("K32GetProcessMemoryInfo")
)

// processMemoryCounters is PROCESS_MEMORY_COUNTERS.
type processMemoryCounters struct {
	cb                         uint32
	pageFaultCount             uint32
	peakWorkingSetSize         uintptr
	workingSetSize             uintptr
	quotaPeakPagedPoolUsage    uintptr
	quotaPagedPoolUsage        uintptr
	quotaPeakNonPagedPoolUsage uintptr
	quotaNonPagedPoolUsage     uintptr
	pagefileUsage              uintptr
	peakPagefileUsage          uintptr
}

// memoryStatusEx is MEMORYSTATUSEX.
type memoryStatusEx struct {
	length               uint32
	memoryLoad           uint32
	totalPhys            uint64
	availPhys            uint64
	totalPageFile        uint64
	availPageFile        uint64
	totalVirtual         uint64
	availVirtual         uint64
	availExtendedVirtual uint64
}

func ProcessUsage(pid int) (cpu time.Duration, rss int64, ok bool) {
	const queryLimitedInformation = 0x1000
	h, err := syscall.OpenProcess(queryLimitedInformation, false, uint32(pid))
	if err != nil {
		return 0, 0, false
	}
	defer syscall.CloseHandle(h)
	var created, exited, kernel, user syscall.Filetime
	if syscall.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil {
		return 0, 0, false
	}
	mem := processMemoryCounters{}
	mem.cb = uint32(unsafe.Sizeof(mem))
	if r, _, _ := getProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&mem)), uintptr(mem.cb)); r == 0 {
		return 0, 0, false
	}
	return filetimeSpan(kernel) + filetimeSpan(user), int64(mem.workingSetSize), true
}

// filetimeSpan reads a FILETIME that holds a length of time, in 100 ns steps.
// Filetime.Nanoseconds is for dates and would subtract 369 years.
func filetimeSpan(f syscall.Filetime) time.Duration {
	return time.Duration(uint64(f.HighDateTime)<<32|uint64(f.LowDateTime)) * 100
}

// TotalMemoryMB returns installed RAM, or 0 if unknown.
func TotalMemoryMB() int {
	status := memoryStatusEx{}
	status.length = uint32(unsafe.Sizeof(status))
	if r, _, _ := globalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&status))); r == 0 {
		return 0
	}
	return int(status.totalPhys >> 20)
}
