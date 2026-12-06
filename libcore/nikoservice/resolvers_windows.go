//go:build windows

package nikoservice

import (
	"errors"
	"net/netip"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// systemResolvers are the computer's DNS servers: those of each adapter that is up and has a gateway, as the core's
// "local" DNS takes them (dns/transport/local/systemconfig), but a tunnel's (the core's own TUN among them) and
// the site-local stand-ins (fec0::/10) Windows lists where no IPv6 server is set.
func systemResolvers() []string {
	adapters, err := adapterAddresses()
	if err != nil {
		return nil
	}
	standIn := netip.MustParsePrefix("fec0::/10")
	var out []string
	for _, a := range adapters {
		if a.OperStatus != windows.IfOperStatusUp || a.IfType == windows.IF_TYPE_TUNNEL || a.FirstGatewayAddress == nil {
			continue
		}
		for s := a.FirstDnsServerAddress; s != nil; s = s.Next {
			sockaddr, err := s.Address.Sockaddr.Sockaddr()
			if err != nil {
				continue
			}
			var addr netip.Addr
			switch sa := sockaddr.(type) {
			case *syscall.SockaddrInet4:
				addr = netip.AddrFrom4(sa.Addr)
			case *syscall.SockaddrInet6:
				addr = netip.AddrFrom16(sa.Addr)
			default:
				continue
			}
			if !standIn.Contains(addr) {
				out = append(out, addr.String())
			}
		}
	}
	return out
}

// adapterAddresses are the system's adapters with their gateways (GetAdaptersAddresses).
func adapterAddresses() ([]*windows.IpAdapterAddresses, error) {
	size := uint32(15000)
	for range 4 {
		b := make([]byte, size)
		err := windows.GetAdaptersAddresses(syscall.AF_UNSPEC, windows.GAA_FLAG_INCLUDE_GATEWAYS, 0,
			(*windows.IpAdapterAddresses)(unsafe.Pointer(&b[0])), &size)
		if errors.Is(err, syscall.ERROR_BUFFER_OVERFLOW) && size > uint32(len(b)) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if size == 0 {
			return nil, nil
		}
		var out []*windows.IpAdapterAddresses
		for a := (*windows.IpAdapterAddresses)(unsafe.Pointer(&b[0])); a != nil; a = a.Next {
			out = append(out, a)
		}
		return out, nil
	}
	return nil, errors.New("GetAdaptersAddresses: the list keeps growing")
}

// systemCountry is the country of the user's default locale ("ru-RU": GetUserDefaultLocaleName), "" where it says none.
func systemCountry() string {
	var name [85]uint16 // LOCALE_NAME_MAX_LENGTH
	r, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("GetUserDefaultLocaleName").Call(
		uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)))
	if r == 0 {
		return ""
	}
	return countryOfLocale(windows.UTF16ToString(name[:]))
}
