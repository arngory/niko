//go:build with_gvisor && with_yggdrasil

// The user's devices on a node's LAN against running cores: built with the core fork's checkout, as
// desktop_core_test.go.

package nikoconf

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/include"
	O "github.com/sagernet/sing-box/option"
	"github.com/yggdrasil-network/yggdrasil-go/src/address"

	"libcore/nikofmt"
	"libcore/nikoray"
)

// meshKey is a mesh node's key as the config has it, its public half and its address.
func meshKey(seed byte) (private, public, addr string) {
	key := ed25519.NewKeyFromSeed([]byte(strings.Repeat(string(rune(seed)), ed25519.SeedSize)))
	at := address.AddrForKey(key.Public().(ed25519.PublicKey))
	return hex.EncodeToString(key), hex.EncodeToString(key.Public().(ed25519.PublicKey)), netip.AddrFrom16([16]byte(*at)).String()
}

func startLANCore(t *testing.T, config any) *box.Box {
	t.Helper()
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(include.Context(context.Background()))
	t.Cleanup(cancel)
	var options O.Options
	if err = options.UnmarshalJSONContext(ctx, raw); err != nil {
		t.Fatalf("config: %v\n%s", err, raw)
	}
	instance, err := box.New(box.Options{Options: options, Context: ctx})
	if err != nil {
		t.Fatalf("core: %v", err)
	}
	t.Cleanup(func() { instance.Close() })
	if err = instance.Start(); err != nil {
		t.Fatalf("core start: %v", err)
	}
	return instance
}

// saysOn answers every connection to 127.0.0.1 with word; its port.
func saysOn(t *testing.T, word string) int {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(conn, word)
			conn.Close()
		}
	}()
	return l.Addr().(*net.TCPAddr).Port
}

// The whole way over a mesh of its own: a listed device reaches the port the user opened here, at 127.0.0.1, and no
// other; one that is not listed reaches nothing; a program here reaches the device by its name.
func TestLANBetweenCores(t *testing.T) {
	opened, closed, theirs := saysOn(t, "opened"), saysOn(t, "closed"), saysOn(t, "theirs")
	ownKey, _, ownAddr := meshKey('a')
	phoneKey, phonePublic, phoneAddr := meshKey('b')
	strangerKey, _, _ := meshKey('c')

	// the phone, whose link the other two take
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	link := l.Addr().String()
	l.Close()
	peer := "tls://" + link + "?key=" + phonePublic
	device := func(key string, more object) object {
		mesh := object{"type": "yggdrasil", "tag": "mesh", "private_key": key}
		for k, v := range more {
			mesh[k] = v
		}
		return object{
			"log":       object{"level": "error"},
			"endpoints": []any{mesh},
			"outbounds": []any{object{"type": "direct", "tag": "direct"}},
			"route":     object{"final": "direct"},
		}
	}
	phone := startLANCore(t, device(phoneKey, object{"listen": []any{"tls://" + link}}))
	stranger := startLANCore(t, device(strangerKey, object{"peers": []any{peer}}))

	// this computer, by the build: another profile is connected, the LAN runs beside it
	in, config, _ := lanComputer(t, ownKey, ownAddr, phoneAddr, peer, opened)
	for _, e := range config["endpoints"].([]any) {
		delete(e.(map[string]any), "detour")
	}
	startLANCore(t, config)

	word := ""
	for until := time.Now().Add(20 * time.Second); word == "" && time.Now().Before(until); {
		word = ask(phone, ownAddr, opened)
	}
	if word != "opened" {
		t.Fatalf("the opened port from the phone: %q", word)
	}
	if word = ask(phone, ownAddr, closed); word != "" {
		t.Fatalf("a port that is not opened: %q", word)
	}
	if word = ask(stranger, ownAddr, opened); word != "" {
		t.Fatalf("the opened port from a device that is not listed: %q", word)
	}
	// by the name, through the local proxy, as a program does
	var proxy string
	for _, i := range config["inbounds"].([]any) {
		if i := i.(map[string]any); i["type"] == "mixed" {
			proxy = net.JoinHostPort("127.0.0.1", fmt.Sprint(i["listen_port"]))
		}
	}
	name := nikoray.LANNames(in.Nodes, in.Nodes[0].LANShowAt)[0].Name
	if !strings.HasPrefix(name, "phone.") {
		t.Fatal(name)
	}
	if word = connect(t, proxy, name, theirs); word != "theirs" {
		t.Fatalf("the phone by its name %s: %q", name, word)
	}
	if word = connect(t, proxy, "nobody."+strings.SplitN(name, ".", 2)[1], theirs); word == "theirs" {
		t.Fatal("a name of no device leads somewhere")
	}
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// With IPv6 off the TUN has an address for the devices' ones; where the system gives an interface none, it asks for none:
// it would not start.
func TestLANWithoutIPv6InTheSystem(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(goldenConfigs, "desktop-node-lan", "input.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, none := range []bool{false, true} {
		in := goldenInput(t, raw)
		in.Settings.ServiceMode, in.Settings.IPv6Mode, in.NoTUN6 = "vpn", 0, none
		result, err := Build(in)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(result.Config), privateVLAN6Client) == none || strings.Contains(string(result.Config), `"ip_version"`) == none {
			t.Fatalf("no address of IPv6 in the system: %v: %s", none, result.Config)
		}
	}
}

// lanComputer is this computer's config with a LAN of it and the phone, its mesh node's own link to peer, and the tag of
// that mesh node.
func lanComputer(t *testing.T, ownKey, ownAddr, phoneAddr, peer string, opened int) (in Input, config map[string]any, tag string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(goldenConfigs, "desktop-node-lan", "input.json"))
	if err != nil {
		t.Fatal(err)
	}
	in = goldenInput(t, raw)
	in.Settings.ServiceMode, in.Settings.LanInboundPorts = "proxy", fmt.Sprint(opened)
	for i := range in.Profiles {
		if base := nikofmt.Base(in.Profiles[i].Bean); base.YggKey != nil && *base.YggKey != "" {
			base.YggKey, base.YggPeer = &ownKey, &peer
		}
	}
	node := &in.Nodes[0]
	node.LANPrevious = nil
	node.LAN.Devices = []nikoray.LANDevice{
		{ID: node.DeviceID, Name: "computer", Label: "computer", Addr: ownAddr},
		{ID: strings.Repeat("4", 16), Name: "phone", Label: "phone", Addr: phoneAddr},
	}
	in.Nodes = in.Nodes[:1]
	result, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal([]byte(result.Config), &config); err != nil {
		t.Fatal(err)
	}
	// no node here to knock at, and no log file
	delete(config, "experimental")
	config["log"] = object{"level": "error"}
	// nothing of the test goes to the node: a key of its own to knock with, and no profile of it
	for i, o := range config["outbounds"].([]any) {
		switch o := o.(map[string]any); o["type"] {
		case "direct":
		case "knock":
			spa := o["spa_v2"].(map[string]any)
			delete(spa, "device_key_ref")
			spa["device_key"] = strings.Repeat("7", 64)
		default:
			config["outbounds"].([]any)[i] = object{"type": "socks", "tag": o["tag"], "server": "127.0.0.1", "server_port": 9}
		}
	}
	for _, i := range config["inbounds"].([]any) {
		if i := i.(map[string]any); i["type"] == "mixed" {
			i["listen_port"] = freeTCPPort(t)
			delete(i, "users")
		}
	}
	return in, config, result.LANTags[node.ID()]
}
