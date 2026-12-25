package nikonet

import (
	"net"
	"net/netip"
	"slices"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// gatewaysOf and hardwareOf are the core's systemGateways and systemNeighborHardwareAddresses (its
// route/network_environment_windows.go), which it keeps to itself.

func gatewaysOf(interfaceIndex int) []netip.Addr {
	bufferSize := uint32(15000)
	var buffer []byte
	for {
		buffer = make([]byte, bufferSize)
		const flags = windows.GAA_FLAG_INCLUDE_GATEWAYS |
			windows.GAA_FLAG_SKIP_ANYCAST |
			windows.GAA_FLAG_SKIP_MULTICAST |
			windows.GAA_FLAG_SKIP_DNS_SERVER
		err := windows.GetAdaptersAddresses(syscall.AF_UNSPEC, flags, 0, (*windows.IpAdapterAddresses)(unsafe.Pointer(&buffer[0])), &bufferSize)
		if err == nil {
			break
		}
		if err != windows.ERROR_BUFFER_OVERFLOW || bufferSize <= uint32(len(buffer)) {
			return nil
		}
	}
	var gateways []netip.Addr
	for adapter := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buffer[0])); adapter != nil; adapter = adapter.Next {
		if int(adapter.IfIndex) != interfaceIndex && int(adapter.Ipv6IfIndex) != interfaceIndex {
			continue
		}
		for gatewayAddress := adapter.FirstGatewayAddress; gatewayAddress != nil; gatewayAddress = gatewayAddress.Next {
			gateway, valid := netip.AddrFromSlice(gatewayAddress.Address.IP())
			if valid {
				gateways = append(gateways, gateway.Unmap().WithZone(""))
			}
		}
	}
	return gateways
}

var (
	modiphlpapi        = windows.NewLazySystemDLL("iphlpapi.dll")
	procGetIpNetTable2 = modiphlpapi.NewProc("GetIpNetTable2")
	procFreeMibTable   = modiphlpapi.NewProc("FreeMibTable")
)

const (
	neighborStateUnreachable = 0
	neighborStateIncomplete  = 1
)

type mibIPNetRow2 struct {
	Address               windows.RawSockaddrInet6
	InterfaceIndex        uint32
	InterfaceLUID         uint64
	PhysicalAddress       [32]byte
	PhysicalAddressLength uint32
	State                 uint32
	Flags                 uint8
	_                     [3]byte
	ReachabilityTime      uint32
}

type mibIPNetTable2 struct {
	NumEntries uint32
	_          [4]byte
	Table      [1]mibIPNetRow2
}

func hardwareOf(interfaceIndex int, gateway netip.Addr) net.HardwareAddr {
	var table *mibIPNetTable2
	result, _, _ := procGetIpNetTable2.Call(uintptr(windows.AF_INET), uintptr(unsafe.Pointer(&table)))
	if result != 0 || table == nil {
		return nil
	}
	defer procFreeMibTable.Call(uintptr(unsafe.Pointer(table)))
	rows := unsafe.Slice(&table.Table[0], table.NumEntries)
	for i := range rows {
		row := &rows[i]
		if int(row.InterfaceIndex) != interfaceIndex || row.Address.Family != windows.AF_INET ||
			row.State == neighborStateUnreachable || row.State == neighborStateIncomplete ||
			row.PhysicalAddressLength > uint32(len(row.PhysicalAddress)) {
			continue
		}
		if netip.AddrFrom4((*windows.RawSockaddrInet4)(unsafe.Pointer(&row.Address)).Addr) == gateway {
			return slices.Clone(row.PhysicalAddress[:row.PhysicalAddressLength])
		}
	}
	return nil
}
