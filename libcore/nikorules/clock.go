package nikorules

import "time"

// SystemClock is the device's clocks: the wall clock, and the time since boot counted through sleep with what tells
// one boot from another.
//
// bootID is the boot's identifier when the caller has a better one than the platform's file: on Android the app
// passes Settings.Global.BOOT_COUNT with its source's name before it ("boot_count:42"), since "хранится вместе с
// типом источника. Если тип не совпал или значение не прочиталось, считается, что перезагрузка была". With an empty
// bootID the platform's own is read:
//
//   - Linux, Android: /proc/sys/kernel/random/boot_id, and the time of CLOCK_BOOTTIME (not CLOCK_MONOTONIC, which
//     stops while the device sleeps);
//   - Windows: GetTickCount64, which counts through sleep and hibernation; Windows has no identifier of a boot to
//     read, so the identifier is the daemon's own run: a restart of the daemon reads as a reboot, which costs a
//     check against GitHub and is never wrong;
//   - elsewhere (macOS, the BSDs): there is no boot clock yet, Boot answers ok false, and the freshness stays
//     unconfirmed: nothing is confirmed by a clock that may run behind.
func SystemClock(bootID string) Clock {
	return &systemClock{given: bootID, own: platformBootID()}
}

type systemClock struct {
	given, own string
}

func (c *systemClock) Wall() time.Time {
	return time.Now()
}

func (c *systemClock) Boot() (id string, elapsed time.Duration, ok bool) {
	id = c.given
	if id == "" {
		id = c.own
	}
	elapsed, ok = sinceBoot()
	if !ok || id == "" {
		return "", 0, false
	}
	return id, elapsed, true
}
