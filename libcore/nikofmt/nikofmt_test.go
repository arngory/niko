package nikofmt

import (
	"bytes"
	"compress/zlib"
	"encoding/base64"
	"go/build"
	"reflect"
	"testing"
)

// A node leaves a DNS tunnel's resolver to the client (niko-dns=dnstt;;zone;key): the app takes its setting, which the
// golden fixtures cannot hold (the JVM test has no settings store), so the setting is checked here.
func TestResolverLeftToTheClient(t *testing.T) {
	// a stand-in for the node's public key: any 64 hex digits
	const key = "abababababababababababababababababababababababababababababababab"
	for _, tc := range []struct {
		link     string
		settings Settings
		want     string
	}{
		{"vless://u@inner:1?niko-dns=dnstt%3B%3Bt.example.com%3B" + key + "&type=raw", DefaultSettings, "auto"},
		{"vless://u@inner:1?niko-dns=dnstt%3B%20%3Bt.example.com%3B" + key + "&type=raw",
			Settings{DnsttResolver: "https://doh.example.net/dns-query"}, "https://doh.example.net/dns-query"},
		{"vless://u@inner:1?niko-dns=masterdns%3B%3Bm.example.com%3B5&niko-dnskey=k&type=raw",
			Settings{MasterDnsResolvers: "198.51.100.53\n203.0.113.53"}, "198.51.100.53\n203.0.113.53"},
		{"vless://u@inner:1?niko-dns=masterdns%3B%20%2C%20%3Bm.example.com%3B5&niko-dnskey=k&type=raw",
			DefaultSettings, "auto"},
		{"vless://u@inner:1?niko-dns=slipstream%3B%3Bs.example.com%3B11&niko-slip=v1%3Bpin%3Balpn%3Bexample.com" +
			"&type=raw", Settings{MasterDnsResolvers: "198.51.100.53"}, "198.51.100.53"},
	} {
		bean, err := ParseLink(tc.link, tc.settings)
		if err != nil {
			t.Fatalf("%s: %v", tc.link, err)
		}
		if got := *bean.base().DnsTunnelResolver; got != tc.want {
			t.Errorf("%s: resolver %q, want %q", tc.link, got, tc.want)
		}
	}
}

// The package is for the desktop daemon: the root package libcore is gomobile's, and nikod imports none of it.
func TestNoRootPackage(t *testing.T) {
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, imports := range [][]string{pkg.Imports, pkg.TestImports} {
		for _, path := range imports {
			if path == "libcore" {
				t.Errorf("imports the root package libcore")
			}
		}
	}
}

// Links of kinds the app does not import are refused as such, not taken for another kind; so is sn://neko, a
// plugin's profile (its NekoBean holds a JSONObject, which no fixture can hold either).
func TestUnsupported(t *testing.T) {
	var neko bytes.Buffer
	w := zlib.NewWriter(&neko)
	w.Write([]byte{0, 0, 0, 0})
	w.Close()
	for _, link := range []string{"NAIVE+https://h", "ssh://root@example.com:22", "wireguard://key@example.com:51820",
		"juicity://uuid:pw@example.com:443", "Trojan://pw@example.com:443", " ss://YWVz@example.com:1",
		"sn://neko?" + base64.RawURLEncoding.EncodeToString(neko.Bytes())} {
		if _, err := ParseLink(link, DefaultSettings); err != ErrUnsupported {
			t.Errorf("%s: %v, want ErrUnsupported", link, err)
		}
	}
}

// The links parseProxies takes for a subscription's are told apart from those it drops.
func TestSubscriptionLinks(t *testing.T) {
	for _, link := range []string{"clash://install-config?url=https%3A%2F%2Fexample.com%2Fs", "sn://subscription?eNpj",
		"https://example.com/sub/token", "http://[::1", "https://example.com:0/"} {
		if _, err := ParseLink(link, DefaultSettings); err != ErrSubscriptionLink {
			t.Errorf("%s: %v, want ErrSubscriptionLink", link, err)
		}
	}
	// a line terminator is no '.' of the app's regex: not an http link at all
	if _, err := ParseLink("https://example.com/ ", DefaultSettings); err != ErrUnsupported {
		t.Errorf("a line separator: %v, want ErrUnsupported", err)
	}
}

// android.util.Base64.decode, as layoutlib's copy of it decodes (the app's Util.b64Decode and NGUtil.decode stand on
// it): anything outside the alphabet is skipped, padding only where it may stand, a lone last character refused.
func TestAndroidBase64(t *testing.T) {
	for _, tc := range []struct {
		in      string
		urlSafe bool
		want    string
		ok      bool
	}{
		{"aGVsbG8=", false, "hello", true},
		{"aGVsbG8", false, "hello", true},
		{"aGVs bG8\n", false, "hello", true},
		{"a.G-V_s!béG8", false, "hello", true}, // '-' and '_' are not the standard alphabet's: skipped
		{"aGVsbG8-_w==", false, "", false},     // so this ends in a lone 'w' before its padding
		{"aGVsbG8-_w==", true, "hello>\xff", true},
		{"aGVsbG8==", false, "", false}, // a second '=' where one ends it
		{"aGVsbA==", false, "hell", true},
		{"aGVsbA= =", false, "hell", true},
		{"aGVsbA==x", false, "", false},
		{"aGVsb", false, "", false},
		{"=aGVs", false, "", false},
		{"", false, "", true},
	} {
		got, err := androidBase64Decode(tc.in, tc.urlSafe)
		if (err == nil) != tc.ok || tc.ok && string(got) != tc.want {
			t.Errorf("%q (url-safe %v): %q, %v; want %q, ok %v", tc.in, tc.urlSafe, got, err, tc.want, tc.ok)
		}
	}
}

// Gson().fromJson of v2rayN's JSON: lenient inside the object, strict after it.
func TestGsonObject(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string // the value of "a", "<nil>" for null
		ok   bool
	}{
		{`{"a":"x"}`, "x", true},
		{")]}'\n{a:x}", "x", true},
		{`{a=>1.50,b:[1,,{c:[]}],}`, "", false}, // a trailing ',' asks for a name
		{`{a=>1.50,b:[1,,{c:[]}]}`, "1.50", true},
		{`{'a':TRUE;}`, "", false},
		{`{'a':TRUE;b:2}`, "true", true},
		{`{a:nulls}`, "nulls", true},
		{`{a:null}`, "<nil>", true},
		{`{a:"A\'\/"}`, "A'/", true},
		{`{a:"\x"}`, "", false},
		{`{a:{}}`, "", false}, // an object is no string
		{`{a:x} `, "x", true},
		{`{a:x} // a comment`, "", false},
		{`/* first */ {a:x}`, "x", true},
		{`{a:x}{}`, "", false},
		{`[]`, "", false},
		{` `, "", false},
	} {
		var a *string
		err := gsonReadObject(tc.in, func(name string) **string {
			if name == "a" {
				return &a
			}
			return nil
		})
		got := "<nil>"
		if a != nil {
			got = *a
		}
		if (err == nil) != tc.ok || tc.ok && got != tc.want {
			t.Errorf("%s: %q, %v; want %q, ok %v", tc.in, got, err, tc.want, tc.ok)
		}
	}
}

// GsonMap reads a custom outbound's JSON as the app's lenient Gson reads it into a Map, numbers as LONG_OR_DOUBLE.
func TestGsonMap(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want map[string]any // nil with ok: Gson's null
		ok   bool
	}{
		{`{"type":"direct","tag":"x"}`, map[string]any{"type": "direct", "tag": "x"}, true},
		{" // nothing\n", nil, true},
		{`null and more`, nil, true}, // no end check after a null
		{`{a:1,b:1.5,c:-0,d:01,e:[1,,2],f:{g:null,g:TRUE}}`, map[string]any{"a": int64(1), "b": 1.5, "c": int64(0),
			"d": "01", "e": []any{int64(1), nil, int64(2)}, "f": map[string]any{"g": true}}, true},
		{`{a:99999999999999999999,b:1e2}`, map[string]any{"a": 1e20, "b": 100.0}, true},
		{`{a:1,a:2}`, nil, false}, // the map's own duplicate
		{`{a:null,a:2}`, map[string]any{"a": int64(2)}, true},
		{`[["a",1],["b",[]]]`, map[string]any{"a": int64(1), "b": []any{}}, true},
		{`[["a",1,2]]`, nil, false},
		{`{a:x} /* the end */`, map[string]any{"a": "x"}, true},
		{`{a:x} y`, nil, false},
		{`"s"`, nil, false},
		{`{a:1,}`, nil, false},
	} {
		got, err := GsonMap(tc.in)
		if (err == nil) != tc.ok || tc.ok && !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %#v, %v; want %#v, ok %v", tc.in, got, err, tc.want, tc.ok)
		}
	}
}

// TUIC under BBR v1 (sing-quic's "bbr"): a new profile and a link without congestion_control; a link's own kept,
// cubic among them. A record before version 3 holding cubic, the old default, reads as bbr; one of version 3 keeps
// cubic, picked again. LinkParsersTest.tuicCongestionControlDefault.
func TestTuicCongestionControlDefault(t *testing.T) {
	fresh := &TuicBean{}
	fresh.InitializeDefaultValues()
	if got := str(fresh.CongestionController); got != "bbr" {
		t.Errorf("a new bean: %q, want bbr", got)
	}
	cc := func(link string) string {
		t.Helper()
		bean, err := ParseLink(link, DefaultSettings)
		if err != nil {
			t.Fatalf("%s: %v", link, err)
		}
		return str(bean.(*TuicBean).CongestionController)
	}
	const base = "tuic://00000000-0000-4000-8000-000000000001:pw@203.0.113.5:443"
	if got := cc(base + "?sni=t.example"); got != "bbr" {
		t.Errorf("a link without congestion_control: %q, want bbr", got)
	}
	for _, want := range []string{"cubic", "new_reno", "bbr"} {
		if got := cc(base + "?congestion_control=" + want); got != want {
			t.Errorf("congestion_control=%s: %q", want, got)
		}
	}
	record := func(cc string, version byte) []byte {
		t.Helper()
		b := &TuicBean{}
		b.InitializeDefaultValues()
		b.ServerAddress, b.ServerPort = ptr("203.0.113.5"), ptr(443)
		b.CongestionController = ptr(cc)
		data, err := KryoBytes(b)
		if err != nil {
			t.Fatal(err)
		}
		// the record's version, its first int (little-endian)
		if !bytes.Equal(data[:4], []byte{3, 0, 0, 0}) {
			t.Fatalf("the record's version: % x", data[:4])
		}
		data[0] = version
		return data
	}
	read := func(data []byte) string {
		t.Helper()
		b, err := kryoBean("tuic", data)
		if err != nil {
			t.Fatal(err)
		}
		return str(b.(*TuicBean).CongestionController)
	}
	for _, c := range []struct {
		cc      string
		version byte
		want    string
	}{
		{"cubic", 3, "cubic"}, {"cubic", 2, "bbr"}, {"new_reno", 2, "new_reno"}, {"bbr", 2, "bbr"},
	} {
		if got := read(record(c.cc, c.version)); got != c.want {
			t.Errorf("a record of version %d holding %s read as %q, want %s", c.version, c.cc, got, c.want)
		}
	}
}
