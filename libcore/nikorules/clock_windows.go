package nikorules

import (
	"crypto/rand"
	"encoding/hex"
	"syscall"
	"time"
	"unsafe"
)

// GetTickCount64: the milliseconds since the system started, the time in sleep and hibernation counted. Microsoft's
// "Interrupt Time": "To retrieve elapsed time that accounts for sleep or hibernation, use the GetTickCount or
// GetTickCount64 function"; QueryUnbiasedInterruptTime, which Go's own monotonic clock reads, "does not include time
// the system spends in sleep or hibernation". (QueryInterruptTime counts it too, and is of Windows 10 and later;
// GetTickCount64 is of every Windows the daemon runs on.)
var getTickCount64 = syscall.NewLazyDLL("kernel32.dll").NewProc("GetTickCount64")

func sinceBoot() (time.Duration, bool) {
	if getTickCount64.Find() != nil {
		return 0, false
	}
	low, high, _ := getTickCount64.Call()
	ticks := uint64(low)
	if unsafe.Sizeof(low) == 4 {
		// a 64-bit result of a 32-bit call comes in two registers
		ticks |= uint64(high) << 32
	}
	return time.Duration(ticks) * time.Millisecond, true
}

// platformBootID is this run of the process: Windows has no identifier of a boot to read, and its documents do not
// say whether the tick count starts again at a power-on after a fast startup. A run of the process is within one
// boot, so a reading kept with it is never carried over a reboot; a restart of the daemon reads as one.
func platformBootID() string {
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		return ""
	}
	return "process:" + hex.EncodeToString(id[:])
}
