package nikoredact

import (
	"reflect"
	"strings"
	"testing"
)

// RayRowsTest.hostsForTheLog, the same cases.
func TestNodeHosts(t *testing.T) {
	const enc = "mlkem768x25519plus.native.0rtt.test"
	const node = "niko-node=33333333333333333333333333333333"
	reality := "vless://uuid@203.0.113.7:443?type=raw&security=reality&flow=xtls-rprx-vision&encryption=" + enc +
		"&sni=a.example&fp=chrome&pbk=key&sid=ab&pqv=pq&" + node + "&niko-svc=2"
	ygg := "vless://uuid@[200:1::2]:8443?type=raw&encryption=" + enc + "&" + node + "&niko-ygg=" +
		"tls%3A%2F%2Fy.node.example%3A443%3Fkey%3Dab%26sni%3Dy.node.example%3B" + strings.Repeat("cd", 32) +
		"&niko-ygg-via=tls%3A%2F%2Fpublic.example%3A443"
	naive := "naive+https://niko:pw@n.node.example:443?" + node
	selfSteal := strings.Replace(reality, "sni=a.example", "sni=r1.node.example", 1)
	for _, c := range []struct {
		host, doh string
		links     []string
		want      []string
	}{
		// REALITY's cover (a.example) is a public site: not the node's, it stays readable
		{"203.0.113.7", "", []string{reality, ygg, naive, selfSteal},
			[]string{"203.0.113.7", "200:1::2", "y.node.example", "n.node.example", "r1.node.example"}},
		{"203.0.113.7", "https://d.node.example/dns-query/t", []string{"vless://uuid@inner:1?type=raw&encryption=" + enc},
			[]string{"203.0.113.7", "d.node.example"}},
		// as OkHttp reads them: an IPv6 address canonical, a password of characters net/url refuses
		{"2001:DB8:0:0::1", "", []string{"vless://uuid@[2001:DB8:0:0::1]:443?type=raw", "trojan://p^w|d@t.node.example:443?sni=t.node.example"},
			[]string{"2001:DB8:0:0::1", "2001:db8::1", "t.node.example"}},
		// known only by its address: its REALITY names are taken as its own (a self-steal name must not show)
		{"203.0.113.7", "", []string{strings.Replace(reality, "sni=a.example", "sni=r1.mynode.net&tlsServerName=a.mynode.net", 1)},
			[]string{"203.0.113.7", "r1.mynode.net", "a.mynode.net"}},
	} {
		if got := NodeHosts(c.host, c.doh, c.links); !reflect.DeepEqual(got, c.want) {
			t.Errorf("NodeHosts(%s, %v) = %v, want %v", c.host, c.doh, got, c.want)
		}
	}
}

func TestSubscriptionSecrets(t *testing.T) {
	for link, want := range map[string][]string{
		// tokens the generic URL rule misses: letters only, short custom ones, encoded characters as in the log
		"https://panel.example/sub/qwhzkrtmbvplxnae":  {"qwhzkrtmbvplxnae"},
		"https://panel.example/sub/ab12cd34ef":        {"ab12cd34ef"},
		"https://panel.example/sub/aB3dE5fG7hJ9kL1mN": {"aB3dE5fG7hJ9kL1mN"},
		"https://panel.example/s/a%2Bb%3Dc%2Fd1234":   {"a%2Bb%3Dc%2Fd1234"},
		// plain words and file names stay readable
		"https://p.example/api/v1/client/subscribe?token=x": nil,
		"https://p.example/subscribe":                       nil,
		"https://raw.example/user/repo/main/config.yaml":    nil,
		"https://p.example/sub/v2ray-json":                  nil,
		"https://p.example/qwhzkrtmbvplxnae.txt":            {"qwhzkrtmbvplxnae.txt"},
		"not a link":                                        nil,
		"ftp://p.example/qwhzkrtmbvplxnae":                  nil,
	} {
		if got := SubscriptionSecrets(link); !reflect.DeepEqual(got, want) {
			t.Errorf("SubscriptionSecrets(%s) = %v, want %v", link, got, want)
		}
	}
}
