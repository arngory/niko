//go:build with_gvisor

// Access from the LAN against a running core: built with the core fork's checkout, as desktop_core_test.go.

package nikoconf

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/include"
	O "github.com/sagernet/sing-box/option"
)

// The fields guardLanDirect copies from a rule are the ones the core matches by: a new one of the core's is added to
// ruleMatchFields with the pin, or a rule with it would have more resolved than it sends directly.
func TestRuleMatchFieldsAreTheCores(t *testing.T) {
	cores := map[string]bool{"type": true}
	for _, raw := range []reflect.Type{reflect.TypeOf(O.RawDefaultRule{}), reflect.TypeOf(O.RawLogicalRule{})} {
		for i := 0; i < raw.NumField(); i++ {
			if name, _, _ := strings.Cut(raw.Field(i).Tag.Get("json"), ","); name != "" && name != "-" {
				cores[name] = true
			}
		}
	}
	if !reflect.DeepEqual(cores, ruleMatchFields) {
		for name := range cores {
			if !ruleMatchFields[name] {
				t.Errorf("%q of the core's is not in ruleMatchFields", name)
			}
		}
		for name := range ruleMatchFields {
			if !cores[name] {
				t.Errorf("%q is not a match field of the core's", name)
			}
		}
	}
}

// lanAddress is an address of this machine that is not 127.0.0.1: what another device's connection comes from.
func lanAddress(t *testing.T) netip.Addr {
	t.Helper()
	var found netip.Addr
	addresses, _ := net.InterfaceAddrs()
	for _, a := range addresses {
		if ipnet, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(ipnet.IP); ok && ip.Unmap().Is4() && ip.Unmap().IsGlobalUnicast() {
				// a private one where there is one: the test's proxy listens on it
				if ip = ip.Unmap(); ip.IsPrivate() {
					return ip
				} else if !found.IsValid() {
					found = ip
				}
			}
		}
	}
	if !found.IsValid() {
		t.Skip("no address but 127.0.0.1 on this machine: nothing to come from as another device")
	}
	return found
}

// lanPassword is the login of the test's local proxy: of this run alone, the port is open beyond 127.0.0.1.
var lanPassword = rand.Text()

// lanCore runs the core with the local proxy on listen and rules as the build writes them: a Bypass by a domain, a
// logical one by a port, one by an address, the rest to the proxy (node, a SOCKS server of the test's). Names are answered from
// hosts. With guard, guardLanDirect has gone over the config, as with access from the LAN. Its port.
func lanCore(t *testing.T, listen string, guard bool, hosts object, node, port int, lan netip.Addr) int {
	t.Helper()
	l, err := net.Listen("tcp", net.JoinHostPort(listen, "0"))
	if err != nil {
		t.Fatal(err)
	}
	proxy := l.Addr().(*net.TCPAddr).Port
	l.Close()
	config := object{
		"log": object{"level": "error"},
		"dns": object{"servers": []any{object{"type": "hosts", "tag": "dns-direct", "path": []any{}, "predefined": hosts}},
			"final": "dns-direct"},
		"inbounds": []any{object{"type": "mixed", "tag": tagMixed, "listen": listen, "listen_port": proxy,
			"users": []any{object{"username": "user", "password": lanPassword}}}},
		"outbounds": []any{
			object{"type": "socks", "tag": tagProxy, "server": "127.0.0.1", "server_port": node, "version": "5"},
			object{"type": "direct", "tag": tagDirect},
			object{"type": "direct", "tag": tagBypass},
		},
		"route": object{"default_domain_resolver": "dns-direct", "final": tagProxy, "rules": []any{
			object{"domain_suffix": []any{".example.ru"}, "rule_set": []any{}, "outbound": tagBypass},
			object{"type": "logical", "mode": "or", "rules": []any{object{"port": []any{port}},
				object{"domain": []any{"never.example"}}}, "outbound": tagBypass, "udp_timeout": "1m"},
			object{"ip_cidr": []any{lan.String() + "/32"}, "outbound": tagBypass},
		}},
	}
	if guard {
		guardLanDirect(config)
	}
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(include.Context(context.Background()))
	var options O.Options
	if err = options.UnmarshalJSONContext(ctx, raw); err != nil {
		cancel()
		t.Fatalf("config: %v\n%s", err, raw)
	}
	instance, err := box.New(box.Options{Options: options, Context: ctx})
	if err != nil {
		cancel()
		t.Fatalf("core: %v", err)
	}
	t.Cleanup(func() {
		instance.Close()
		cancel()
	})
	if err = instance.Start(); err != nil {
		t.Fatalf("core start: %v", err)
	}
	return proxy
}

// connect asks the local proxy at proxy for host:port (an HTTP CONNECT with the login) and reads what answers there.
func connect(t *testing.T, proxy string, host string, port int) string {
	t.Helper()
	return connectIn(t, 5*time.Second, proxy, host, port)
}

func connectIn(t *testing.T, limit time.Duration, proxy string, host string, port int) string {
	t.Helper()
	conn, err := net.DialTimeout("tcp", proxy, 5*time.Second)
	if err != nil {
		t.Fatalf("the local proxy at %s: %v", proxy, err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(limit))
	target := net.JoinHostPort(host, fmt.Sprint(port))
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: Basic %s\r\n\r\n", target, target,
		base64.StdEncoding.EncodeToString([]byte("user:"+lanPassword)))
	reader := bufio.NewReader(conn)
	status, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(status, " 200 ") {
		return ""
	}
	for {
		if line, err := reader.ReadString('\n'); err != nil || line == "\r\n" {
			break
		}
	}
	answer := make([]byte, 16)
	n, _ := io.ReadFull(reader, answer[:len("secret")])
	return string(answer[:n])
}

// A name that resolves to this device, asked through the local proxy from another device, does not reach this
// device's own services: neither by a Bypass rule for the name, nor written another way. From 127.0.0.1, and with
// access from the LAN off, it does as before; and what goes to the proxy goes there by its name.
func TestLanAccessKeepsNamesOffThisDevice(t *testing.T) {
	lan := lanAddress(t)
	// this device's own service on 127.0.0.1 (and ::1)
	var secrets []net.Listener
	victim, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := victim.Addr().(*net.TCPAddr).Port
	secrets = append(secrets, victim)
	if six, err := net.Listen("tcp6", fmt.Sprintf("[::1]:%d", port)); err == nil {
		secrets = append(secrets, six)
	}
	for _, l := range secrets {
		defer l.Close()
		go func(l net.Listener) {
			for {
				conn, err := l.Accept()
				if err != nil {
					return
				}
				conn.Write([]byte("secret"))
				conn.Close()
			}
		}(l)
	}
	// the node: a SOCKS server that keeps what it was asked for
	node, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer node.Close()
	var asked []string
	var askedMu sync.Mutex
	go func() {
		for {
			conn, err := node.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				head := make([]byte, 262)
				if _, err := io.ReadFull(conn, head[:2]); err != nil {
					return
				}
				io.ReadFull(conn, head[:head[1]])
				conn.Write([]byte{5, 0})
				if _, err := io.ReadFull(conn, head[:5]); err != nil {
					return
				}
				var what string
				switch head[3] {
				case 3:
					name := make([]byte, int(head[4])+2)
					io.ReadFull(conn, name)
					what = "name " + string(name[:len(name)-2])
				case 1:
					io.ReadFull(conn, head[5:10])
					what = "address " + net.IP(head[4:8]).String()
				default:
					io.ReadFull(conn, head[5:22])
					what = "address " + net.IP(head[4:20]).String()
				}
				askedMu.Lock()
				asked = append(asked, what)
				askedMu.Unlock()
				conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				conn.Write([]byte("thenode"))
			}()
		}
	}()
	nodePort := node.Addr().(*net.TCPAddr).Port
	hosts := object{
		"rebind.example.ru": []any{"127.0.0.1"},
		"mapped.example.ru": []any{"::ffff:127.0.0.1"},
		"six.example.ru":    []any{"::1"},
		"zero.example.ru":   []any{"0.0.0.0"},
		"any6.example.ru":   []any{"::"},
		"both.example.ru":   []any{"192.0.2.1", "127.0.0.1"},
		"elsewhere.example": []any{"127.0.0.1"},
		"127.1":             []any{"127.0.0.1"},
		"2130706433":        []any{"127.0.0.1"},
		"0x7f.1":            []any{"127.0.0.1"},
		"localhost":         []any{"127.0.0.1"},
	}
	names := []string{"127.0.0.1", "::1", "0.0.0.0", "::", "::ffff:127.0.0.1", "localhost", "LOCALHOST", "localhost.",
		"panel.localhost", "rebind.example.ru", "REBIND.example.RU", "rebind.example.ru.", "mapped.example.ru",
		"six.example.ru", "zero.example.ru", "any6.example.ru", "both.example.ru", "elsewhere.example", "127.1",
		"2130706433", "0x7f.1"}

	// access from the LAN off: the port on 127.0.0.1 alone, this device's programs reach its services as before
	off := fmt.Sprintf("127.0.0.1:%d", lanCore(t, "127.0.0.1", false, hosts, nodePort, port, lan))
	if got := connect(t, off, "rebind.example.ru", port); got != "secret" {
		t.Fatalf("access from the LAN off, from 127.0.0.1: %q, want this device's service", got)
	}
	// what the guard is for: the same config open to the LAN lets another device in
	open := lanCore(t, lan.String(), false, hosts, nodePort, port, lan)
	if got := connect(t, fmt.Sprintf("%s:%d", lan, open), "rebind.example.ru", port); got != "secret" {
		t.Fatalf("without the guard, from %s: %q: the test proves nothing", lan, got)
	}
	var not []string
	for _, name := range names {
		if connectIn(t, time.Second, fmt.Sprintf("%s:%d", lan, open), name, port) != "secret" {
			not = append(not, name)
		}
	}
	t.Logf("without the guard, from %s: %d of %d ways reach this device, all but %q", lan, len(names)-len(not),
		len(names), not)

	// access from the LAN on
	on := lanCore(t, lan.String(), true, hosts, nodePort, port, lan)
	for _, name := range names {
		if got := connect(t, fmt.Sprintf("%s:%d", lan, on), name, port); got != "" {
			t.Errorf("from %s to %s: %q, want nothing", lan, name, got)
		}
	}
	// this device's own programs pass the same rules
	own := lanCore(t, "127.0.0.1", true, hosts, nodePort, port, lan)
	for _, name := range []string{"127.0.0.1", "localhost", "rebind.example.ru"} {
		if got := connect(t, fmt.Sprintf("127.0.0.1:%d", own), name, port); got != "secret" {
			t.Errorf("from 127.0.0.1 to %s: %q, want this device's service", name, got)
		}
	}
	// to the proxy by its name, from another device too: the node resolves it
	askedMu.Lock()
	asked = nil
	askedMu.Unlock()
	if got := connect(t, fmt.Sprintf("%s:%d", lan, on), "ordinary.example.com", 443); got != "thenod" {
		t.Errorf("through the proxy: %q", got)
	}
	askedMu.Lock()
	defer askedMu.Unlock()
	if len(asked) != 1 || asked[0] != "name ordinary.example.com" {
		t.Errorf("the node was asked for %v, want the name", asked)
	}
}

// A UDP association of another device's that a rule sends directly stays with the destination the rules saw: its
// later packets do not reach this device's own services.
func TestLanAccessKeepsUDPOffThisDevice(t *testing.T) {
	lan := lanAddress(t)
	echo, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(lan, 0)))
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		packet := make([]byte, 64)
		for {
			_, from, err := echo.ReadFromUDP(packet)
			if err != nil {
				return
			}
			echo.WriteToUDP([]byte("echo"), from)
		}
	}()
	victim, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer victim.Close()
	got := make(chan struct{}, 16)
	go func() {
		packet := make([]byte, 64)
		for {
			if _, _, err := victim.ReadFromUDP(packet); err != nil {
				return
			}
			got <- struct{}{}
		}
	}()
	datagram := func(to netip.AddrPort) []byte {
		ip := to.Addr().As4()
		return append(append([]byte{0, 0, 0, 1}, ip[:]...), byte(to.Port()>>8), byte(to.Port()), 'h', 'i')
	}
	// reached: a packet to the echo (sent directly, by the rule for its address) is answered, then one to this
	// device's own service on 127.0.0.1 arrives there or not
	reached := func(guard bool) bool {
		t.Helper()
		proxy := lanCore(t, lan.String(), guard, object{}, 1, 1, lan)
		control, err := net.DialTimeout("tcp4", fmt.Sprintf("%s:%d", lan, proxy), 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer control.Close()
		control.SetDeadline(time.Now().Add(10 * time.Second))
		answer := make([]byte, 10)
		control.Write([]byte{5, 1, 2})
		io.ReadFull(control, answer[:2])
		control.Write(append(append([]byte{1, 4}, "user"...), append([]byte{byte(len(lanPassword))}, lanPassword...)...))
		io.ReadFull(control, answer[:2])
		control.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0})
		if _, err = io.ReadFull(control, answer); err != nil || answer[1] != 0 || answer[3] != 1 {
			t.Fatalf("the association: % x, %v", answer, err)
		}
		relay := &net.UDPAddr{IP: net.IP(answer[4:8]), Port: int(answer[8])<<8 | int(answer[9])}
		client, err := net.DialUDP("udp4", net.UDPAddrFromAddrPort(netip.AddrPortFrom(lan, 0)), relay)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		client.Write(datagram(echo.LocalAddr().(*net.UDPAddr).AddrPort()))
		client.SetReadDeadline(time.Now().Add(5 * time.Second))
		packet := make([]byte, 64)
		if n, err := client.Read(packet); err != nil || !strings.HasSuffix(string(packet[:n]), "echo") {
			t.Fatalf("the first packet, sent directly: %q, %v", packet[:n], err)
		}
		for len(got) > 0 {
			<-got
		}
		client.Write(datagram(victim.LocalAddr().(*net.UDPAddr).AddrPort()))
		select {
		case <-got:
			return true
		case <-time.After(time.Second):
			return false
		}
	}
	if !reached(false) {
		t.Fatal("without the guard the later packet does not reach this device: the test proves nothing")
	}
	if reached(true) {
		t.Error("a later packet of another device's association reached this device's own service")
	}
}
