package nikoredact

import "testing"

func TestError(t *testing.T) {
	for text, want := range map[string]string{
		`Get "http://probe.example/x?y=1": dial tcp 203.0.113.7:39541: connect: connection refused`:  "dial tcp: connect: connection refused",
		`dial tcp: lookup node.example on 192.0.2.53:53: no such host`:                               "dial tcp: lookup: no such host",
		`lookup node.example: no such host`:                                                          "lookup: no such host",
		`read udp 192.168.1.5:4000->[2001:db8::1]:443: i/o timeout`:                                  "read udp: i/o timeout",
		`dial tcp4 node.example:443: i/o timeout`:                                                    "dial tcp4: i/o timeout",
		`tls: failed to verify certificate: x509: certificate is valid for a.example, not b.example`: "tls: failed to verify certificate: x509: certificate is valid for …",
		"refused by 2001:db8::1: at 10:20":                                                           "refused by <address>: at 10:20",
		"no answer from [2001:db8::1]:443.":                                                          "no answer from <address>.",
		"timeout":                                                                                    "timeout",
		"429 Too Many Requests":                                                                      "429 Too Many Requests",
		"naive 1.12.0: stalled after 10.5 s":                                                         "naive 1.12.0: stalled after 10.5 s",
	} {
		if got := Error(text); got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}
