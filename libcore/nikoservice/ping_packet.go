package nikoservice

import (
	"encoding/binary"
	"net/netip"

	"libcore/nikopb"
)

// The IP packets of Ping and Trace (ping.go, trace.go): the echo request the daemon hands to an outbound's ICMP
// port, as a TUN hands it an app's, and what the port gives back, an echo reply or an ICMP error quoting the request.
// IPv4 without options and IPv6 without extension headers: what the request has, and so what an answer to it quotes.

const (
	icmp4EchoRequest  = 8
	icmp4EchoReply    = 0
	icmp4Unreachable  = 3
	icmp4TimeExceeded = 11
	icmp4FragNeeded   = 4
	icmp6Unreachable  = 1
	icmp6TooBig       = 2
	icmp6TimeExceeded = 3
	icmp6EchoRequest  = 128
	icmp6EchoReply    = 129
	protocolICMP4     = 1
	protocolICMP6     = 58
	ip4Header         = 20
	ip6Header         = 40
	icmpHeader        = 8
	echoTTL           = 64
)

// echoRequest is an ICMP echo request from source to destination, both of one family, with its checksums and the
// TTL or hop limit it goes with (a trace's probe ends at the router where it runs out): IPv4 with "don't fragment"
// (the node never fragments, and only such an echo may be answered with "fragmentation needed").
func echoRequest(source, destination netip.Addr, ttl uint8, id, seq uint16, data []byte) []byte {
	if destination.Is4() {
		packet := make([]byte, ip4Header+icmpHeader+len(data))
		packet[0] = 0x45
		binary.BigEndian.PutUint16(packet[2:4], uint16(len(packet)))
		packet[6] = 0x40
		packet[8] = ttl
		packet[9] = protocolICMP4
		src, dst := source.As4(), destination.As4()
		copy(packet[12:16], src[:])
		copy(packet[16:20], dst[:])
		binary.BigEndian.PutUint16(packet[10:12], internetChecksum(packet[:ip4Header], 0))
		icmp := packet[ip4Header:]
		icmp[0] = icmp4EchoRequest
		binary.BigEndian.PutUint16(icmp[4:6], id)
		binary.BigEndian.PutUint16(icmp[6:8], seq)
		copy(icmp[icmpHeader:], data)
		binary.BigEndian.PutUint16(icmp[2:4], internetChecksum(icmp, 0))
		return packet
	}
	packet := make([]byte, ip6Header+icmpHeader+len(data))
	packet[0] = 0x60
	binary.BigEndian.PutUint16(packet[4:6], uint16(icmpHeader+len(data)))
	packet[6] = protocolICMP6
	packet[7] = ttl
	src, dst := source.As16(), destination.As16()
	copy(packet[8:24], src[:])
	copy(packet[24:40], dst[:])
	icmp := packet[ip6Header:]
	icmp[0] = icmp6EchoRequest
	binary.BigEndian.PutUint16(icmp[4:6], id)
	binary.BigEndian.PutUint16(icmp[6:8], seq)
	copy(icmp[icmpHeader:], data)
	// ICMPv6's checksum covers a pseudo-header: both addresses, the length, the next header
	var pseudo uint32
	for i := 8; i < ip6Header; i += 2 {
		pseudo += uint32(binary.BigEndian.Uint16(packet[i : i+2]))
	}
	pseudo += uint32(len(icmp)) + protocolICMP6
	binary.BigEndian.PutUint16(icmp[2:4], internetChecksum(icmp, pseudo))
	return packet
}

// internetChecksum is the Internet checksum of b, started from initial.
func internetChecksum(b []byte, initial uint32) uint16 {
	sum := initial
	for len(b) >= 2 {
		sum += uint32(binary.BigEndian.Uint16(b))
		b = b[2:]
	}
	if len(b) == 1 {
		sum += uint32(b[0]) << 8
	}
	for sum>>16 != 0 {
		sum = sum&0xffff + sum>>16
	}
	return ^uint16(sum)
}

// echoAnswer is what came back for an echo request: an echo reply, or an ICMP error that quotes the request.
type echoAnswer struct {
	outcome nikopb.PingProbe_Outcome
	// from sent the answer, to is whom it is for: the request's source
	from, to netip.Addr
	// asked is the address the request went to: a reply's source, an error's quoted destination
	asked netip.Addr
	// the request's id and seq: a reply's own, an error's quoted ones
	id, seq uint16
	// a reply's ICMP message, in bytes
	bytes int
	code  uint8
	// too big: the largest packet that passes
	mtu uint32
}

// parseAnswer reads an answer to an echo request out of an IP packet; false for anything else (another protocol, an
// echo request, an error about something that is no echo request, a cut packet).
func parseAnswer(packet []byte) (echoAnswer, bool) {
	if len(packet) < ip4Header {
		return echoAnswer{}, false
	}
	switch packet[0] >> 4 {
	case 4:
		icmp, from, to, ok := icmp4Of(packet)
		if !ok {
			return echoAnswer{}, false
		}
		answer := echoAnswer{from: from, to: to, code: icmp[1]}
		switch icmp[0] {
		case icmp4EchoReply:
			answer.outcome, answer.asked, answer.bytes = nikopb.PingProbe_REPLY, from, len(icmp)
			answer.id, answer.seq = binary.BigEndian.Uint16(icmp[4:6]), binary.BigEndian.Uint16(icmp[6:8])
			return answer, true
		case icmp4TimeExceeded:
			answer.outcome = nikopb.PingProbe_TIME_EXCEEDED
		case icmp4Unreachable:
			answer.outcome = nikopb.PingProbe_UNREACHABLE
			if icmp[1] == icmp4FragNeeded {
				answer.outcome, answer.mtu = nikopb.PingProbe_TOO_BIG, uint32(binary.BigEndian.Uint16(icmp[6:8]))
			}
		default:
			return echoAnswer{}, false
		}
		// the error quotes the request: its IP header and the first 8 bytes of its ICMP
		quoted, _, asked, ok := icmp4Of(icmp[icmpHeader:])
		if !ok || quoted[0] != icmp4EchoRequest {
			return echoAnswer{}, false
		}
		answer.asked = asked
		answer.id, answer.seq = binary.BigEndian.Uint16(quoted[4:6]), binary.BigEndian.Uint16(quoted[6:8])
		return answer, true
	case 6:
		icmp, from, to, ok := icmp6Of(packet)
		if !ok {
			return echoAnswer{}, false
		}
		answer := echoAnswer{from: from, to: to, code: icmp[1]}
		switch icmp[0] {
		case icmp6EchoReply:
			answer.outcome, answer.asked, answer.bytes = nikopb.PingProbe_REPLY, from, len(icmp)
			answer.id, answer.seq = binary.BigEndian.Uint16(icmp[4:6]), binary.BigEndian.Uint16(icmp[6:8])
			return answer, true
		case icmp6TimeExceeded:
			answer.outcome = nikopb.PingProbe_TIME_EXCEEDED
		case icmp6Unreachable:
			answer.outcome = nikopb.PingProbe_UNREACHABLE
		case icmp6TooBig:
			answer.outcome, answer.mtu = nikopb.PingProbe_TOO_BIG, binary.BigEndian.Uint32(icmp[4:8])
		default:
			return echoAnswer{}, false
		}
		quoted, _, asked, ok := icmp6Of(icmp[icmpHeader:])
		if !ok || quoted[0] != icmp6EchoRequest {
			return echoAnswer{}, false
		}
		answer.asked = asked
		answer.id, answer.seq = binary.BigEndian.Uint16(quoted[4:6]), binary.BigEndian.Uint16(quoted[6:8])
		return answer, true
	}
	return echoAnswer{}, false
}

// icmp4Of is the ICMP message of an IPv4 packet, at least its header (a quoted packet is cut after it), and the
// packet's addresses; false for another protocol, a fragment's tail or a packet cut short of it.
func icmp4Of(packet []byte) (icmp []byte, from, to netip.Addr, ok bool) {
	if len(packet) < ip4Header || packet[0]>>4 != 4 {
		return nil, netip.Addr{}, netip.Addr{}, false
	}
	ihl := int(packet[0]&0x0f) * 4
	if ihl < ip4Header || len(packet) < ihl+icmpHeader || packet[9] != protocolICMP4 ||
		binary.BigEndian.Uint16(packet[6:8])&0x1fff != 0 {
		return nil, netip.Addr{}, netip.Addr{}, false
	}
	end := len(packet)
	if total := int(binary.BigEndian.Uint16(packet[2:4])); total >= ihl+icmpHeader && total < end {
		end = total
	}
	return packet[ihl:end], netip.AddrFrom4([4]byte(packet[12:16])), netip.AddrFrom4([4]byte(packet[16:20])), true
}

// icmp6Of is icmp4Of for an IPv6 packet with no extension headers.
func icmp6Of(packet []byte) (icmp []byte, from, to netip.Addr, ok bool) {
	if len(packet) < ip6Header+icmpHeader || packet[0]>>4 != 6 || packet[6] != protocolICMP6 {
		return nil, netip.Addr{}, netip.Addr{}, false
	}
	end := len(packet)
	if total := ip6Header + int(binary.BigEndian.Uint16(packet[4:6])); total >= ip6Header+icmpHeader && total < end {
		end = total
	}
	return packet[ip6Header:end], netip.AddrFrom16([16]byte(packet[8:24])), netip.AddrFrom16([16]byte(packet[24:40])), true
}
