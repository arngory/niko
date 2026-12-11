package nikoredact

import (
	"fmt"
	"strings"
	"testing"
)

func TestLog(t *testing.T) {
	SetLiterals("node.example.org\n198.51.100.7")
	defer SetLiterals("")
	in := `{"type":"vless","server":"node.example.org","uuid":"11111111-2222","password": "hunter2","private_key":"abc",` +
		`"secret":"s3cr3t","encryption_key":"k","port_key":"PK1","short_id":"SID1","dns_probe_key":"DPK1"} dial tcp 198.51.100.7:443 vless://uuid@Node.Example.org:443?pbk=PUB&sid=01&sni=x ` +
		`hysteria2://pw@1.2.3.4:443/?obfs-password=OB&niko-ygg=tls%3A%2F%2Fa%3Bseed#n`
	out := Log(in)
	for _, leak := range []string{"11111111-2222", "hunter2", `"abc"`, "s3cr3t", `"k"`, "node.example.org", "Node.Example.org",
		"198.51.100.7", "uuid@", "pw@", "PUB", "OB&", "seed", "PK1", "SID1", "DPK1"} {
		if strings.Contains(out, leak) {
			t.Fatalf("%q left in %s", leak, out)
		}
	}
	// what diagnosis needs stays
	for _, kept := range []string{`"type":"vless"`, "sni=x", "1.2.3.4:443", "dial tcp"} {
		if !strings.Contains(out, kept) {
			t.Fatalf("%q lost in %s", kept, out)
		}
	}
}

// Yggdrasil's keys in hex (the endpoint's own, ironwood's peer prefixes) leave the log; times and counts of digits stay.
func TestRedactHexKeys(t *testing.T) {
	in := "Yggdrasil address 200:1234::1, public key 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08\n" +
		"PQ: 3c2a91be07f4d2a1 announced an ML-KEM key\nat 1795323047761234 ms, 20000 packets, id 01HZX"
	out := Log(in)
	for _, leak := range []string{"9f86d081", "3c2a91be07f4d2a1"} {
		if strings.Contains(out, leak) {
			t.Fatalf("%q left in %s", leak, out)
		}
	}
	for _, kept := range []string{"public key <key>", "PQ: <key> announced", "1795323047761234", "200:1234::1", "20000"} {
		if !strings.Contains(out, kept) {
			t.Fatalf("%q lost in %s", kept, out)
		}
	}
}

// TestRedactLiteralsNonASCII: text whose case folding changes byte lengths (Ⱥ grows, K and İ shrink, bad UTF-8)
// before a node host: the host goes, nothing panics, the rest stays as it was.
func TestRedactLiteralsNonASCII(t *testing.T) {
	SetLiterals("node.example.org\nexample.org")
	defer SetLiterals("")
	for _, prefix := range []string{"ȺȺȺȺȺȺȺȺ ", "KKK ", "İİİİ ", "\xff\xfe\xfd ", ""} {
		in := prefix + "dial NODE.Example.org:443 and example.org"
		out := Log(in)
		if want := prefix + "dial <node>:443 and <node>"; out != want {
			t.Fatalf("%q -> %q, want %q", in, out, want)
		}
	}
	SetLiterals("")
	if out := Log("node.example.org"); out != "node.example.org" {
		t.Fatalf("cleared list still redacts: %q", out)
	}
}

// TestRedactURLPathTokens: a subscription token in a URL path (an url.Error quotes the request URL) goes; ordinary
// paths stay.
func TestRedactURLPathTokens(t *testing.T) {
	for in, want := range map[string]string{
		`Get "https://panel.example/sub/aB3dE5fG7hJ9kL1mN": through the local proxy: EOF`: `Get "https://panel.example/sub/<redacted>": through the local proxy: EOF`,
		`https://h.example/api/v1/client/subscribe?token=x`:                               `https://h.example/api/v1/client/subscribe?token=<redacted>`,
		`https://github.com/SagerNet/sing-geosite/releases/download/20261101/geosite.db`:  `https://github.com/SagerNet/sing-geosite/releases/download/20261101/geosite.db`,
		`https://raw.githubusercontent.com/x/y/rule-set/geosite-category-ads-all.srs`:     `https://raw.githubusercontent.com/x/y/rule-set/geosite-category-ads-all.srs`,
		`https://n.example/dns-query/0f3a9c2b7d1e4f6a8b0c`:                                `https://n.example/dns-query/<redacted>`,
		`https://panel.example/sub/qwhzkrtmbvplxnaeqwhzkrtm`:                              `https://panel.example/sub/<redacted>`,
		`https://panel.example/sub/qwhzkrtmbvplxnae`:                                      `https://panel.example/sub/qwhzkrtmbvplxnae`,
		`https://u:p@panel.example/sub/aB3dE5fG7hJ9kL1mN`:                                 `https://<redacted>@panel.example/sub/<redacted>`,
	} {
		if out := Log(in); out != want {
			t.Errorf("%q -> %q, want %q", in, out, want)
		}
	}
}

// Literals that no one pattern would hold, and ones too long to be a name (skipped: a node's name is 253 at most),
// neither fail nor leave a listed one in.
func TestRedactManyLiterals(t *testing.T) {
	defer SetLiterals("")
	var list []string
	for i := 0; i < 3*literalsPerPattern+7; i++ {
		list = append(list, fmt.Sprintf("n%04d.node.example", i))
	}
	list = append(list, strings.Repeat("x", maxLiteral+1))
	SetLiterals(strings.Join(list, "\n"))
	for _, name := range []string{"n0000.node.example", "N0517.node.example", list[3*literalsPerPattern+6]} {
		if out := Log("dial " + name + ":443"); out != "dial <node>:443" {
			t.Fatalf("%s: %q", name, out)
		}
	}
	if out := Log(strings.Repeat("x", maxLiteral+1)); strings.Contains(out, "<node>") {
		t.Fatalf("an over-long literal kept: %.40q", out)
	}
	// a host that contains another goes whole, across patterns as well
	SetLiterals("a.node.example\nsub.a.node.example")
	if out := Log("sub.a.node.example"); out != "<node>" {
		t.Fatalf("the longer first: %q", out)
	}
}
