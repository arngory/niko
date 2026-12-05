package nikorules

import (
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// clockBoottime is CLOCK_BOOTTIME: the time since boot, the time asleep counted (Linux 2.6.39; Android's
// elapsedRealtime reads the same clock).
const clockBoottime = 7

func sinceBoot() (time.Duration, bool) {
	var ts syscall.Timespec
	if _, _, errno := syscall.Syscall(syscall.SYS_CLOCK_GETTIME, clockBoottime, uintptr(unsafe.Pointer(&ts)), 0); errno != 0 {
		return 0, false
	}
	return time.Duration(ts.Nano()), true
}

// platformBootID is the kernel's identifier of this boot, with its source's name before it; empty when it cannot be
// read (an app on Android may be refused the file: there the app passes its own).
func platformBootID() string {
	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(string(raw))
	if id == "" {
		return ""
	}
	return "boot_id:" + id
}
