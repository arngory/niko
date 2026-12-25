//go:build with_gvisor && with_yggdrasil

package nikoconf

import (
	"context"
	"io"
	"net"
	"regexp"
	"strings"
	"testing"
	"time"

	box "github.com/sagernet/sing-box"
	O "github.com/sagernet/sing-box/option"
	M "github.com/sagernet/sing/common/metadata"
)

// localInterface has an IPv6 link-local address and takes multicast; "" where none does (a container without IPv6).
func localInterface() string {
	interfaces, _ := net.Interfaces()
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagMulticast == 0 || i.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
			continue
		}
		addresses, _ := i.Addrs()
		for _, a := range addresses {
			if p, ok := a.(*net.IPNet); ok && p.IP.To4() == nil && p.IP.IsLinkLocalUnicast() {
				return i.Name
			}
		}
	}
	return ""
}

// In one network, the node away: the mesh node a LAN runs on finds the phone by the node's password alone once the core is
// told to look, past the knock its own peer is behind, and the phone reaches the opened port.
func TestLANDirectBetweenCores(t *testing.T) {
	name := localInterface()
	if name == "" {
		t.Skip("no interface with an IPv6 link-local address and multicast")
	}
	opened := saysOn(t, "opened")
	ownKey, _, ownAddr := meshKey('d')
	phoneKey, _, phoneAddr := meshKey('e')
	password := strings.Repeat("p", 43)
	look := []O.YggdrasilMulticastOptions{{Interface: "^" + regexp.QuoteMeta(name) + "$", Beacon: true, Listen: true, Password: password}}

	phone := startLANCore(t, object{
		"log": object{"level": "error"},
		"endpoints": []any{object{"type": "yggdrasil", "tag": "mesh", "private_key": phoneKey, "multicast": []any{
			object{"interface": look[0].Interface, "beacon": true, "listen": true, "password": password}}}},
		"outbounds": []any{object{"type": "direct", "tag": "direct"}},
		"route":     object{"final": "direct"},
	})
	// 192.0.2.0/24 is nobody's
	_, config, tag := lanComputer(t, ownKey, ownAddr, phoneAddr, "tls://192.0.2.1:443", opened)
	computer := startLANCore(t, config)
	mesh, found := computer.Endpoint().Get(tag)
	if !found {
		t.Fatalf("no mesh node %q in the config", tag)
	}
	if ask(phone, ownAddr, opened) != "" {
		t.Fatal("reached before the core was told to look")
	}
	if err := mesh.(interface {
		SetMulticast([]O.YggdrasilMulticastOptions) error
	}).SetMulticast(look); err != nil {
		t.Fatal(err)
	}
	word := ""
	for until := time.Now().Add(20 * time.Second); word == "" && time.Now().Before(until); {
		word = ask(phone, ownAddr, opened)
	}
	if word != "opened" {
		t.Fatalf("the opened port from the phone in the same network: %q", word)
	}
}

// ask is what the port answers through the mesh node of from; "" for nothing.
func ask(from *box.Box, addr string, port int) string {
	mesh, _ := from.Endpoint().Get("mesh")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := mesh.DialContext(ctx, "tcp", M.ParseSocksaddrHostPort(addr, uint16(port)))
	if err != nil {
		return ""
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	word, _ := io.ReadAll(conn)
	return string(word)
}
