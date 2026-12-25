package nikoservice

import (
	"testing"
	"time"
)

// Silent ways take no more than their part: the last of many relays is still asked.
func TestFetchShare(t *testing.T) {
	for _, relays := range []int{0, 1, 3, 8} {
		left := fetchAnyTime
		for ways := 1 + relays; ways > 0; ways-- {
			share := fetchShare(left, ways, 1+relays)
			if share > fetchTime {
				t.Errorf("%d relays, %d ways left: %v, more than one fetch may take", relays, ways, share)
			}
			if least := min(fetchTime, fetchAnyTime/2/time.Duration(relays+1)); share < least {
				t.Errorf("%d relays, %d ways left: %v, less than %v", relays, ways, share, least)
			}
			left -= share
		}
		if left < 0 {
			t.Errorf("%d relays: over the time of all the ways by %v", relays, -left)
		}
	}
}
