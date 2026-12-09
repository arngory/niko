//go:build !linux && !windows

package nikorules

import "time"

// No boot clock here: the monotonic clock of these systems (macOS, the BSDs) stops while the machine sleeps, and a
// clock that runs behind would keep an expired signature alive. Boot answers ok false, and the freshness stays
// unconfirmed there until a clock that counts through sleep is read for them.
func sinceBoot() (time.Duration, bool) {
	return 0, false
}

func platformBootID() string {
	return ""
}
