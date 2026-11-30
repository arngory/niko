package libcore

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/option"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	"github.com/sagernet/sing/protocol/socks"
)

// freeLoopbackPort is a TCP port of 127.0.0.1 that nothing holds a moment ago: the core's listeners take a port of
// the config, not :0.
func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

// TestVLESSUDPToHostName: UDP to a host name through VLESS with its own UDP (packet_encoding "", what nikoconf writes
// for a node's REALITY row, which names no packetEncoding) reaches the app, as UDP to an address does. The core read
// such a packet through sing's ExtendedPacketConn, which dropped the name, and the local proxy refused the answer:
// "packet download closed: unsupported address" (arngory/sing-box protocol/vless/packet_neko.go).
func TestVLESSUDPToHostName(t *testing.T) {
	// every address of the port, IPv4 and IPv6: the node's direct outbound may resolve localhost to ::1 as well as
	// to 127.0.0.1, and its answer must come either way
	echo, err := net.ListenPacket("udp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		packet := make([]byte, 2048)
		for {
			n, from, err := echo.ReadFrom(packet)
			if err != nil {
				return
			}
			echo.WriteTo(packet[:n], from)
		}
	}()
	echoPort := uint16(echo.LocalAddr().(*net.UDPAddr).Port)

	mixedPort, vlessPort := freeLoopbackPort(t), freeLoopbackPort(t)
	const user = "11111111-2222-3333-4444-555555555555"
	config, _ := json.Marshal(map[string]any{
		"log": map[string]any{"level": "warn"},
		"inbounds": []any{
			map[string]any{"type": "mixed", "tag": "mixed-in", "listen": "127.0.0.1", "listen_port": mixedPort},
			map[string]any{"type": "vless", "tag": "node", "listen": "127.0.0.1", "listen_port": vlessPort,
				"users": []any{map[string]any{"uuid": user}}},
		},
		"outbounds": []any{
			map[string]any{"type": "vless", "tag": "proxy", "server": "127.0.0.1", "server_port": vlessPort, "uuid": user,
				"packet_encoding": ""},
			map[string]any{"type": "direct", "tag": "direct"},
		},
		"route": map[string]any{
			"rules": []any{
				map[string]any{"inbound": []any{"node"}, "outbound": "direct"},
				map[string]any{"inbound": []any{"mixed-in"}, "action": "sniff"},
			},
			"final": "proxy",
		},
	})
	ctx, cancel := context.WithCancel(include.Context(context.Background()))
	defer cancel()
	var options option.Options
	if err = options.UnmarshalJSONContext(ctx, config); err != nil {
		t.Fatal(err)
	}
	instance, err := box.New(box.Options{Options: options, Context: ctx})
	if err != nil {
		t.Fatal(err)
	}
	defer instance.Close()
	if err = instance.Start(); err != nil {
		t.Fatal(err)
	}

	proxy := socks.NewClient(N.SystemDialer, M.ParseSocksaddrHostPort("127.0.0.1", uint16(mixedPort)), socks.Version5, "", "")
	for _, host := range []string{"127.0.0.1", "localhost"} {
		t.Run(host, func(t *testing.T) {
			destination := M.ParseSocksaddrHostPort(host, echoPort)
			conn, err := proxy.ListenPacket(context.Background(), destination)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if _, err = conn.WriteTo([]byte("ping"), destination); err != nil {
				t.Fatal(err)
			}
			conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			answer := make([]byte, 64)
			n, from, err := conn.ReadFrom(answer)
			if err != nil {
				t.Fatalf("no answer through the proxy: %v", err)
			}
			if string(answer[:n]) != "ping" {
				t.Fatalf("answer %q", answer[:n])
			}
			if source := M.SocksaddrFromNet(from); source.Port != echoPort {
				t.Errorf("answer from %s, want port %d", source, echoPort)
			}
		})
	}
}
