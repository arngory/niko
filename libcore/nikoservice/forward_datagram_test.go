package nikoservice

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testCertificate(t *testing.T, name string) (certPath, keyPath string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath, keyPath = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err = os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

// UDP datagrams by their size through a forward and a profile of each protocol the core has a server for here, the
// client's config the one a computer's Connect builds of the link, over the loopback (no path's MTU in the way: what
// is measured is what the forward and the protocol carry). Around and above 1500 bytes they pass whole through every
// one, to 4096 bytes; above that Hysteria 2 cuts a datagram to 4096 bytes (its reassembly's limit), the others carry
// it to what a forward's inbound reads at once (16 KiB less the core's headroom, TestForwardCarries).
func TestForwardDatagrams(t *testing.T) {
	echo := startEchoes(t)
	certificate, key := testCertificate(t, "forward.example")
	tls := func(alpn string) string {
		return fmt.Sprintf(`{"enabled": true, "server_name": "forward.example", "certificate_path": %q, "key_path": %q%s}`,
			certificate, key, alpn)
	}
	const id = "00000000-0000-4000-8000-000000000001"
	for _, c := range []struct {
		name string
		// the server's inbound but its listener, and the profile's link to a port of 127.0.0.1
		inbound, link string
		// the largest datagram that has to pass whole
		whole int
	}{
		{"shadowsocks", `"type": "shadowsocks", "method": "aes-128-gcm", "password": "fake"`,
			"ss://YWVzLTEyOC1nY206ZmFrZQ@127.0.0.1:%d#ss", 16000},
		{"vless", `"type": "vless", "users": [{"uuid": "` + id + `"}]`, "vless://" + id + "@127.0.0.1:%d?type=raw#vless", 16000},
		{"trojan", `"type": "trojan", "users": [{"password": "fake"}], "tls": ` + tls(""),
			"trojan://fake@127.0.0.1:%d?security=tls&sni=forward.example#trojan", 16000},
		{"hysteria2", `"type": "hysteria2", "users": [{"password": "fake"}], "tls": ` + tls(`, "alpn": ["h3"]`),
			"hysteria2://fake@127.0.0.1:%d/?sni=forward.example#hy2", 4096},
		{"tuic", `"type": "tuic", "users": [{"uuid": "` + id + `", "password": "fake"}], "congestion_control": "bbr", "tls": ` +
			tls(`, "alpn": ["h3"]`),
			"tuic://" + id + ":fake@127.0.0.1:%d?sni=forward.example&congestion_control=bbr&udp_relay_mode=native&alpn=h3#tuic", 16000},
	} {
		t.Run(c.name, func(t *testing.T) {
			ports := onFreePorts(t, 3, func(ports []int) error {
				_, err := forwardBox(t, []byte(fmt.Sprintf(`{"log": {"level": "error"},
					"inbounds": [{"listen": "127.0.0.1", "listen_port": %d, %s}],
					"outbounds": [{"type": "direct", "tag": "direct"}],
					"route": {"rules": [{"ip_cidr": ["192.0.2.53/32"], "action": "route", "outbound": "direct",
						"override_address": "127.0.0.1", "override_port": %d}], "final": "direct"}}`, ports[0], c.inbound, echo.port)))
				if err != nil {
					return err
				}
				_, err = forwardCore(t, fmt.Sprintf(c.link, ports[0]), ports[1], fmt.Sprintf("udp:%d=192.0.2.53:9", ports[2]),
					forwardUser())
				return err
			})
			conn, err := net.Dial("udp", fmt.Sprintf("127.0.0.1:%d", ports[2]))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			buffer := make([]byte, 1<<16)
			for _, size := range []int{64, 1200, 1472, 1473, 1500, 2000, 4096, 4097, 9000, 16000} {
				payload := make([]byte, size)
				rand.Read(payload)
				// a datagram may be lost, the first one while the profile's connection opens: asked again
				whole, came := false, -1
				for attempt := 0; attempt < 3 && !whole; attempt++ {
					conn.Write(payload)
					conn.SetReadDeadline(time.Now().Add(3 * time.Second))
					if n, err := conn.Read(buffer); err == nil {
						whole, came = bytes.Equal(buffer[:n], payload), n
					}
				}
				switch {
				case whole:
				case size <= c.whole:
					t.Errorf("%d bytes: %d came back", size, came)
				default:
					t.Logf("%d bytes: %d came back", size, came)
				}
			}
		})
	}
}
