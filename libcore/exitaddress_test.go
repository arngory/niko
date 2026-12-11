package libcore

import "testing"

// The lookup itself is exitlookup's (its TestLookup); here what is refused before it.
func TestExitAddress(t *testing.T) {
	if _, err := ExitAddress(nil, "cloudflare", 1000); err == nil {
		t.Error("no core: no error")
	}
}
