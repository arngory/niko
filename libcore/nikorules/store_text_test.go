package nikorules

import (
	"errors"
	"math"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

// The text form as niko-routes' ParseText reads it (FORMAT.md §6), and the server's vector's texts.
func TestParseText(t *testing.T) {
	set, err := parseText([]byte("cidr:192.0.2.0/24\ncidr:2001:db8::/32\nsuffix:bank.example\nsuffix:xn--e1afmkfd.example\n"), 0)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(set.Suffixes, []string{"bank.example", "xn--e1afmkfd.example"}) ||
		!slices.Equal(set.cidrs(), []string{"192.0.2.0/24", "2001:db8::/32"}) {
		t.Fatalf("%+v", set)
	}
	if set, err := parseText(nil, 0); err != nil || len(set.Suffixes)+len(set.Prefixes) != 0 {
		t.Fatalf("an empty set: %+v %v", set, err)
	}
	for _, name := range []string{"ads", "country-zz", "zz-blocked", "zz.bank", "zz.news", "cdn-testcdn"} {
		if _, err := parseText(readFile(t, "testdata/vectors/basic/expected/"+name+".txt"), 0); err != nil {
			t.Errorf("the vector's %s.txt: %v", name, err)
		}
	}
	for name, text := range map[string]string{
		"no final LF":         "suffix:a.example",
		"an empty line":       "suffix:a.example\n\nsuffix:b.example\n",
		"a CR":                "suffix:a.example\r\n",
		"out of order":        "suffix:b.example\nsuffix:a.example\n",
		"cidr after suffix":   "suffix:a.example\ncidr:192.0.2.0/24\n",
		"repeated":            "suffix:a.example\nsuffix:a.example\n",
		"unknown line":        "domain:a.example\n",
		"a comment":           "# lists\n",
		"one label":           "suffix:example\n",
		"upper case":          "suffix:A.example\n",
		"trailing dot":        "suffix:a.example.\n",
		"empty label":         "suffix:a..example\n",
		"leading hyphen":      "suffix:-a.example\n",
		"trailing hyphen":     "suffix:a-.example\n",
		"underscore":          "suffix:_dmarc.example\n",
		"non-ASCII":           "suffix:банк.example\n",
		"a space":             "suffix: a.example\n",
		"too long":            "suffix:" + strings.Repeat("a.", 125) + "abcd\n",
		"a label over 63":     "suffix:" + strings.Repeat("a", 64) + ".example\n",
		"host bits":           "cidr:192.0.2.1/24\n",
		"no length":           "cidr:192.0.2.0\n",
		"IPv4 in IPv6":        "cidr:::ffff:192.0.2.0/120\n",
		"a zone":              "cidr:fe80::%eth0/64\n",
		"leading zero":        "cidr:192.0.02.0/24\n",
		"upper-case IPv6":     "cidr:2001:DB8::/32\n",
		"uncompressed IPv6":   "cidr:2001:db8:0:0:0:0:0:0/32\n",
		"a length out of bit": "cidr:192.0.2.0/33\n",
	} {
		if _, err := parseText([]byte(text), 0); !errors.Is(err, ErrFormat) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := parseText([]byte("suffix:a.example\nsuffix:b.example\n"), 1); !errors.Is(err, ErrFormat) {
		t.Errorf("over the lines: %v", err)
	}
	if _, err := parseText([]byte("suffix:a.example\nsuffix:b.example\n"), 2); err != nil {
		t.Errorf("at the lines: %v", err)
	}
	if err := textDomain(strings.Repeat("a.", 125) + "abc"); err != nil {
		t.Errorf("253 bytes: %v", err)
	}
}

func TestCoverage(t *testing.T) {
	prefixes := func(texts ...string) []netip.Prefix {
		var out []netip.Prefix
		for _, text := range texts {
			out = append(out, netip.MustParsePrefix(text))
		}
		return out
	}
	for _, c := range []struct {
		prefixes   []netip.Prefix
		ipv4, ipv6 uint64
	}{
		{nil, 0, 0},
		{prefixes("192.0.2.0/24"), 256, 0},
		{prefixes("192.0.2.0/24", "192.0.2.128/25", "198.51.100.7/32"), 257, 0},
		{prefixes("192.0.2.128/25", "192.0.2.0/24"), 256, 0},
		{prefixes("0.0.0.0/0"), 1 << 32, 0},
		{prefixes("2001:db8::/32", "2001:db8:1::/48"), 0, 1 << 32},
		// longer than /64: the /64 it is in, once
		{prefixes("2001:db8::1/128", "2001:db8::2/128", "2001:db8:0:1::/64"), 0, 2},
		{prefixes("::/0"), 0, math.MaxUint64},
		{prefixes("::/1", "8000::/1"), 0, math.MaxUint64},
	} {
		if v4, v6 := coverage(c.prefixes); v4 != c.ipv4 || v6 != c.ipv6 {
			t.Errorf("%v: %d %d, want %d %d", c.prefixes, v4, v6, c.ipv4, c.ipv6)
		}
	}
}

func TestOwnTag(t *testing.T) {
	for tag, ok := range map[string]bool{
		"own:office": true, "own:a": true, "own:0-9": true, "own:" + strings.Repeat("a", 32): true,
		"own:": false, "own:-a": false, "own:Office": false, "own:a.b": false, "own:a_b": false, "office": false,
		"own:" + strings.Repeat("a", 33): false, "Own:a": false, "own:con": true,
	} {
		if ownTag(tag) != ok {
			t.Errorf("%q: %v", tag, !ok)
		}
	}
}
