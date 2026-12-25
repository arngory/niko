package nikoservice

import (
	"errors"
	"io/fs"
	"os"
	"strings"
)

// tunTakes6: a new interface may have an IPv6 address: not where IPv6 is left out at boot or turned off for the interfaces
// to come (what conf/all writes, conf/default has too). Where the system does not say, it may.
var tunTakes6 = func() bool {
	off, err := os.ReadFile("/proc/sys/net/ipv6/conf/default/disable_ipv6")
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	return err != nil || strings.TrimSpace(string(off)) != "1"
}
