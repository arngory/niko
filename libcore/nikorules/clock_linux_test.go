package nikorules

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestSystemClockLinux(t *testing.T) {
	c := SystemClock("")
	id, first, ok := c.Boot()
	if !ok {
		t.Skip("no boot clock or no boot_id here")
	}
	if !strings.HasPrefix(id, "boot_id:") || len(id) < len("boot_id:")+8 {
		t.Errorf("the boot's identifier is %q", id)
	}
	if first <= 0 {
		t.Errorf("%v since boot", first)
	}
	again, second, _ := c.Boot()
	if again != id || second < first {
		t.Errorf("read again: %q %v after %q %v", again, second, id, first)
	}
	// /proc/uptime counts through suspend, as CLOCK_BOOTTIME does: the two agree, where CLOCK_MONOTONIC would lag by
	// the time this machine has slept
	if raw, err := os.ReadFile("/proc/uptime"); err == nil {
		if seconds, err := strconv.ParseFloat(strings.Fields(string(raw))[0], 64); err == nil {
			uptime := time.Duration(seconds * float64(time.Second))
			_, now, _ := c.Boot()
			if diff := now - uptime; diff < -5*time.Second || diff > 5*time.Second {
				t.Errorf("the boot clock reads %v, /proc/uptime %v", now, uptime)
			}
		}
	}
	// the caller's identifier, when it has one
	if id, _, ok := SystemClock("boot_count:42").Boot(); !ok || id != "boot_count:42" {
		t.Errorf("%q %v", id, ok)
	}
	if wall := c.Wall(); time.Since(wall) > time.Minute || time.Since(wall) < -time.Minute {
		t.Errorf("the wall clock reads %v", wall)
	}
}
