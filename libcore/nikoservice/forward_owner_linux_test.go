package nikoservice

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"libcore/routetest"

	"github.com/sagernet/sing-box/experimental/boxdd"
)

// forwardPair is a profile's server (SOCKS, whose route sends 192.0.2.53 to the echo) and a core built for the owner
// with a TCP and UDP forward to 192.0.2.53:9: the forward's port.
func forwardPair(t *testing.T, echo *echoes, owner *int) (context.Context, int) {
	t.Helper()
	var core context.Context
	ports := onFreePorts(t, 3, func(ports []int) error {
		_, err := forwardBox(t, []byte(fmt.Sprintf(`{"log": {"level": "error"},
			"inbounds": [{"type": "socks", "tag": "socks-in", "listen": "127.0.0.1", "listen_port": %d}],
			"outbounds": [{"type": "direct", "tag": "direct"}],
			"route": {"rules": [{"ip_cidr": ["192.0.2.53/32"], "action": "route", "outbound": "direct",
				"override_address": "127.0.0.1", "override_port": %d}], "final": "direct"}}`, ports[0], echo.port)))
		if err != nil {
			return err
		}
		core, err = forwardCore(t, forwardSocks(ports[0]), ports[1], fmt.Sprintf("both:%d=192.0.2.53:9", ports[2]), owner)
		return err
	})
	return core, ports[2]
}

// A TCP forward is its owner's alone (Linux): its inbound asks the kernel whose socket an accepted connection came
// out of, by the connection's own addresses, and closes anyone else's. No second user is to be had in a test, so the
// test's own connections are the owner's in one core and another user's in a core built for a user this process is
// not: there no connection passes, from 127.0.0.1 or from another loopback address, and nothing reaches the
// profile's server. A UDP forward is nobody's: in both cores every datagram passes, whatever socket sends it, and
// nothing in the config says otherwise.
func TestForwardOwner(t *testing.T) {
	me := os.Getuid()
	other := me + 1
	payload := []byte("a TCP forward is its owner's")
	tcp := func(from string, port int) ([]byte, error) {
		conn, err := (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(from)}, Timeout: 3 * time.Second}).Dial("tcp",
			fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(3 * time.Second))
		if _, err = conn.Write(payload); err != nil {
			return nil, err
		}
		back := make([]byte, len(payload))
		_, err = io.ReadFull(conn, back)
		return back, err
	}
	// UDP from a socket connected to the forward, from one bound to 127.0.0.1 and not connected, and from one bound
	// to every address of both families (as a WireGuard client's is)
	udp := map[string]func(port int) ([]byte, error){
		"connected": func(port int) ([]byte, error) {
			conn, err := net.Dial("udp", fmt.Sprintf("127.0.0.1:%d", port))
			if err != nil {
				return nil, err
			}
			defer conn.Close()
			conn.Write(payload)
			conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			buffer := make([]byte, 2048)
			n, err := conn.Read(buffer)
			return buffer[:n], err
		},
	}
	for name, listen := range map[string][2]string{"bound to the loopback": {"udp4", "127.0.0.1:0"}, "bound to every address": {"udp", ":0"}} {
		udp[name] = func(port int) ([]byte, error) {
			conn, err := net.ListenPacket(listen[0], listen[1])
			if err != nil {
				return nil, err
			}
			defer conn.Close()
			conn.WriteTo(payload, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
			conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			buffer := make([]byte, 2048)
			n, _, err := conn.ReadFrom(buffer)
			return buffer[:n], err
		}
	}
	everyones := func(t *testing.T, port int) {
		t.Helper()
		for name, send := range udp {
			if back, err := send(port); err != nil || !bytes.Equal(back, payload) {
				t.Errorf("UDP, %s: %q %v", name, back, err)
			}
		}
	}

	t.Run("the owner", func(t *testing.T) {
		echo := startEchoes(t)
		core, port := forwardPair(t, echo, &me)
		for _, from := range []string{"127.0.0.1", "127.0.0.2"} {
			if back, err := tcp(from, port); err != nil || !bytes.Equal(back, payload) {
				t.Errorf("TCP from %s: %q %v", from, back, err)
			}
		}
		everyones(t, port)
		if datagrams, connections := echo.seen(); datagrams != len(udp) || connections != 2 {
			t.Errorf("the echo saw %d datagrams and %d connections", datagrams, connections)
		}
		// the rules know no users: a forward's traffic is the profile's by them, and the inbound is who refuses
		for _, network := range []string{"tcp", "udp"} {
			r, err := routetest.Run(core, routetest.Query{Network: network, Host: "192.0.2.53", Port: 9,
				Inbound: fmt.Sprintf("forward-%s-%d", network, port), UID: int32(other)})
			if err != nil || r.Outbound != "proxy" || r.Action == "reject" {
				t.Errorf("%s by the rules: %+v %v", network, r, err)
			}
		}
	})
	t.Run("another user", func(t *testing.T) {
		echo := startEchoes(t)
		_, port := forwardPair(t, echo, &other)
		for _, from := range []string{"127.0.0.1", "127.0.0.2"} {
			if back, err := tcp(from, port); err == nil {
				t.Errorf("TCP from %s passed: %q", from, back)
			}
		}
		if datagrams, connections := echo.seen(); datagrams != 0 || connections != 0 {
			t.Errorf("the echo saw %d datagrams and %d connections", datagrams, connections)
		}
		// and the UDP forward beside it is still everyone's
		everyones(t, port)
		if datagrams, connections := echo.seen(); datagrams != len(udp) || connections != 0 {
			t.Errorf("the echo saw %d datagrams and %d connections", datagrams, connections)
		}
	})
	// no owner known: the TCP forward is every local user's too, as the local proxy with no password is
	t.Run("no owner", func(t *testing.T) {
		echo := startEchoes(t)
		_, port := forwardPair(t, echo, nil)
		if back, err := tcp("127.0.0.1", port); err != nil || !bytes.Equal(back, payload) {
			t.Errorf("TCP: %q %v", back, err)
		}
		everyones(t, port)
	})
}

// The core refuses an inbound that would have an owner and UDP: nikoconf gives an owner to TCP inbounds alone, and a
// config that gave one to a UDP listener does not start, so that none looks its owner's and is not.
func TestForwardOwnerNoUDP(t *testing.T) {
	config := func(port int, network string) []byte {
		return []byte(fmt.Sprintf(`{"log": {"level": "error"},
			"inbounds": [{"type": "direct", "tag": "forward", "listen": "127.0.0.1", "listen_port": %d, %s
				"override_address": "192.0.2.53", "override_port": 9, "owner_user_id": [%d]}],
			"outbounds": [{"type": "direct", "tag": "direct"}]}`, port, network, os.Getuid()))
	}
	for _, network := range []string{`"network": "udp",`, `"network": ["tcp", "udp"],`, ``} {
		_, err := forwardBox(t, config(freePorts(t, 1)[0], network))
		if err == nil || !strings.Contains(err.Error(), "owner_user_id is for a TCP inbound alone") {
			t.Errorf("an owner, %q: %v", network, err)
		}
	}
	onFreePorts(t, 1, func(ports []int) error {
		_, err := forwardBox(t, config(ports[0], `"network": "tcp",`))
		return err
	})
}

// The owner a config is built for: the uid the daemon verified; in development mode, where the caller is "local",
// the daemon's own user; none for a caller who is no uid.
func TestForwardOwnerOfCaller(t *testing.T) {
	as := func(id string) *int {
		users := newUsers(t.TempDir(), daemonHome(t.TempDir()), verifiedCaller(func(context.Context) (boxdd.Caller, error) {
			return boxdd.Caller{UserID: id}, nil
		}), nil)
		return users.ownerUID(context.Background())
	}
	for id, want := range map[string]int{"1000": 1000, "0": 0, "local": os.Getuid(), strconv.Itoa(os.Getuid()): os.Getuid()} {
		if got := as(id); got == nil || *got != want {
			t.Errorf("%q: %v, want %d", id, got, want)
		}
	}
	for _, id := range []string{"S-1-5-21-1-2-3-1001", "-1", "01000", "1000 ", "root", ""} {
		if got := as(id); got != nil {
			t.Errorf("%q: %d", id, *got)
		}
	}
}
