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

// A TCP forward is its owner's alone (Linux): its inbound asks the kernel whose socket an accepted connection came
// out of, by the connection's own addresses, and closes anyone else's. No second user is to be had in a test, so the
// test's own connections are the owner's in one core and another user's in a core built for a user this process is
// not: there no connection passes, from 127.0.0.1 or from another loopback address, to the forward on 127.0.0.1 or
// to the one on ::1, and nothing reaches the profile's server. A UDP forward is nobody's: in both cores every datagram passes, whatever socket sends it, and
// nothing in the config says otherwise.
func TestForwardOwner(t *testing.T) {
	me := os.Getuid()
	other := me + 1
	payload := []byte("a TCP forward is its owner's")
	// from an address of the loopback to the forward on the loopback of its family: 127.0.0.1's, ::1's
	tcp := func(from string, port int) ([]byte, error) {
		to := "127.0.0.1"
		if strings.Contains(from, ":") {
			to = "::1"
		}
		conn, err := (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(from)}, Timeout: 3 * time.Second}).Dial("tcp",
			net.JoinHostPort(to, strconv.Itoa(port)))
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
	froms := []string{"127.0.0.1", "127.0.0.2"}
	if loopback6() {
		froms = append(froms, "::1")
		udp["to ::1"] = func(port int) ([]byte, error) {
			conn, err := net.Dial("udp", fmt.Sprintf("[::1]:%d", port))
			if err != nil {
				return nil, err
			}
			defer conn.Close()
			conn.Write(payload)
			conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			buffer := make([]byte, 2048)
			n, err := conn.Read(buffer)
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
		for _, from := range froms {
			if back, err := tcp(from, port); err != nil || !bytes.Equal(back, payload) {
				t.Errorf("TCP from %s: %q %v", from, back, err)
			}
		}
		everyones(t, port)
		if datagrams, connections := echo.seen(); datagrams != len(udp) || connections != len(froms) {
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
		for _, from := range froms {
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

// The kernel's overflow user (65534, nobody's uid) is no owner: inside a user namespace every user without a mapping
// reads as that one, and the core does not start with a forward kept to it. Such a caller's connect fails in the
// core's words; it is not given a forward that only looks its own.
func TestForwardOwnerOverflow(t *testing.T) {
	content, err := os.ReadFile("/proc/sys/kernel/overflowuid")
	if err != nil {
		t.Skip(err)
	}
	overflow, err := strconv.Atoi(strings.TrimSpace(string(content)))
	if err != nil {
		t.Fatal(err)
	}
	ports := freePorts(t, 2)
	_, err = forwardCore(t, forwardSocks(ports[0]), 0, fmt.Sprintf("tcp:%d=192.0.2.53:9", ports[1]), &overflow)
	if err == nil || !strings.Contains(err.Error(), "is the kernel's overflow user") {
		t.Fatalf("a forward kept to the overflow user %d: %v", overflow, err)
	}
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
