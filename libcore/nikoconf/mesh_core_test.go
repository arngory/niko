//go:build with_gvisor && with_yggdrasil

package nikoconf

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"
)

// The user's own mesh node on a computer: a program reaches a mesh address through the local proxy, and anybody in the
// mesh reaches the ports named here and no other; with none named, none.
func TestMeshNodeBetweenCores(t *testing.T) {
	opened, closed, theirs := saysOn(t, "opened"), saysOn(t, "closed"), saysOn(t, "theirs")
	ownKey, _, ownAddr := meshKey('d')
	peerKey, peerPublic, peerAddr := meshKey('e')
	link := net.JoinHostPort("127.0.0.1", fmt.Sprint(freeTCPPort(t)))
	peer := startLANCore(t, object{
		"log": object{"level": "error"},
		"endpoints": []any{object{"type": "yggdrasil", "tag": "mesh", "private_key": peerKey,
			"listen": []any{"tls://" + link}}},
		"outbounds": []any{object{"type": "direct", "tag": "direct"}},
		"route":     object{"final": "direct"},
	})
	ask := func(port int) string {
		mesh, _ := peer.Endpoint().Get("mesh")
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		conn, err := mesh.DialContext(ctx, "tcp", M.ParseSocksaddrHostPort(ownAddr, uint16(port)))
		if err != nil {
			return ""
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		word, _ := io.ReadAll(conn)
		return string(word)
	}

	raw, err := os.ReadFile(filepath.Join(goldenConfigs, "desktop-mesh", "input.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, ports := range []string{fmt.Sprint(opened), ""} {
		t.Run("ports "+ports, func(t *testing.T) {
			in := goldenInput(t, raw)
			in.Settings.ServiceMode, in.Settings.YggdrasilInboundPorts = "proxy", ports
			in.Settings.YggdrasilPeers, in.Settings.YggdrasilPeersViaProxy = "tls://"+link+"?key="+peerPublic, false
			in.Settings.Secrets.YggdrasilKey, in.Settings.MixedPort = ownKey, freeTCPPort(t)
			result, err := Build(in)
			if err != nil {
				t.Fatal(err)
			}
			var config map[string]any
			if err = json.Unmarshal([]byte(result.Config), &config); err != nil {
				t.Fatal(err)
			}
			delete(config, "experimental")
			config["log"] = object{"level": "error"}
			for _, i := range config["inbounds"].([]any) {
				delete(i.(map[string]any), "users")
			}
			startLANCore(t, config)

			proxy := net.JoinHostPort("127.0.0.1", fmt.Sprint(in.Settings.MixedPort))
			word := ""
			for until := time.Now().Add(20 * time.Second); word == "" && time.Now().Before(until); {
				word = connect(t, proxy, peerAddr, theirs)
			}
			if word != "theirs" {
				t.Fatalf("a mesh address through the local proxy: %q", word)
			}
			want := ""
			if ports != "" {
				want = "opened"
			}
			if word = ask(opened); word != want {
				t.Fatalf("the port of %q from the mesh: %q", ports, word)
			}
			for _, port := range []int{closed, in.Settings.MixedPort} {
				if word = ask(port); word != "" {
					t.Fatalf("a port that is not named: %q", word)
				}
			}
		})
	}
}
