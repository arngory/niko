package nikoservice

import "golang.org/x/sys/windows/registry"

// tunTakes6: a new interface may have an IPv6 address: not where IPv6 is turned off on the interfaces that are no tunnels
// (DisabledComponents' 0x10, in 0xFF too). Where the system does not say, it may.
var tunTakes6 = func() bool {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\Tcpip6\Parameters`, registry.QUERY_VALUE)
	if err != nil {
		return true
	}
	defer key.Close()
	off, _, err := key.GetIntegerValue("DisabledComponents")
	return err != nil || off&0x10 == 0
}
