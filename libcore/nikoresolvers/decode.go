package nikoresolvers

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"libcore/strictjson"
)

// The decoders of manifest.json and resolvers.json (spec §2.2–§2.4). The bytes are read by libcore/strictjson, which
// refuses what §2.2 refuses of both files (invalid UTF-8, a byte-order mark, a byte after the value, a key twice, a key
// outside [a-z][a-z0-9_]*, a number outside 0|[1-9][0-9]* or above 2^53, a lone surrogate, nesting over 32); the
// decoders here hold the keys the tables of §2.3 and §2.4 name, and refuse the whole file on a known key that is null
// or of the wrong type, a required key missing, and the values §2.2 lists. Unknown keys of valid grammar are ignored
// at every level; an endpoint of an unknown transport, a measurement of an unknown vantage kind and a files[] entry of
// another name are skipped, and the file stays valid; an unknown filtering is taken as unknown. Canonical form
// (sorted keys and arrays) is not checked: signatures and hashes are over the bytes as fetched.

// DecodeManifest is the manifest of raw, the bytes of a manifest.json as fetched, when it is one: of at most 4 KiB,
// strict, v 1, an epoch of the keys' table (the build's lowest epoch and up), version and built at least 1, files of
// the grammar with no name twice and one named resolvers.json. Whether it is signed is Verify's.
func DecodeManifest(raw []byte, keys Keys) (*Manifest, error) {
	if len(raw) > MaxManifestSize {
		return nil, fmt.Errorf("%w: a manifest of %d bytes, the limit is %d", ErrTooLarge, len(raw), MaxManifestSize)
	}
	value, err := strictjson.Parse(raw)
	if err != nil {
		return nil, malformed(err)
	}
	top, err := strictjson.ObjectOf(value, "the manifest")
	if err != nil {
		return nil, malformed(err)
	}
	m, err := decodeManifest(top, keys)
	if errors.Is(err, ErrEpoch) {
		return nil, err
	}
	if err != nil {
		return nil, malformed(err)
	}
	return m, nil
}

func decodeManifest(top strictjson.Object, keys Keys) (*Manifest, error) {
	if err := schema(top); err != nil {
		return nil, err
	}
	var m Manifest
	var err error
	if m.Epoch, err = top.Integer("epoch"); err != nil {
		return nil, err
	}
	if !keys.Has(m.Epoch) {
		return nil, fmt.Errorf("%w: epoch %d", ErrEpoch, m.Epoch)
	}
	if m.Version, err = top.Integer("version"); err != nil {
		return nil, err
	}
	if m.Version < 1 {
		return nil, strictjson.Malformed("the manifest: version 0; versions are 1 … 2^53")
	}
	if m.Built, err = top.Integer("built"); err != nil {
		return nil, err
	}
	if m.Built < 1 {
		return nil, strictjson.Malformed("the manifest: built is 0")
	}
	files, err := top.List("files")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	found := false
	for i, item := range files {
		o, err := strictjson.ObjectOf(item, fmt.Sprintf("the manifest's files[%d]", i))
		if err != nil {
			return nil, err
		}
		var file ManifestFile
		if file.Name, err = o.Text("name"); err != nil {
			return nil, err
		}
		if file.SHA256, err = o.Text("sha256"); err != nil {
			return nil, err
		}
		if file.Size, err = o.Integer("size"); err != nil {
			return nil, err
		}
		switch {
		case !isSHA256(file.SHA256):
			return nil, strictjson.Malformed("%s: sha256 is not 64 lower-case hex digits", o.Where())
		case file.Size > MaxResolversSize:
			return nil, strictjson.Malformed("%s: a size of %d bytes, the limit is %d", o.Where(), file.Size, MaxResolversSize)
		case seen[file.Name]:
			return nil, strictjson.Malformed("the manifest: two files named %q", file.Name)
		}
		seen[file.Name] = true
		if file.Name == ResolversName {
			m.Resolvers, found = file, true
		}
	}
	if !found {
		return nil, strictjson.Malformed("the manifest: no file named %s", ResolversName)
	}
	return &m, nil
}

// schema holds the object's "v" to be 1: "v ≠ 1" refuses the file (spec §2.2).
func schema(o strictjson.Object) error {
	v, err := o.Integer("v")
	if err != nil {
		return err
	}
	if v != SchemaVersion {
		return strictjson.Malformed("%s: v is %d, this reader knows %d", o.Where(), v, SchemaVersion)
	}
	return nil
}

// isSHA256 says whether text is a SHA-256 as the files write it: 64 lower-case hex digits.
func isSHA256(text string) bool {
	if len(text) != 64 {
		return false
	}
	for i := 0; i < len(text); i++ {
		if c := text[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// DecodeList is the list of raw, the bytes of a resolvers.json as fetched, when it is one: of at most 1 MiB, strict,
// with the entries and endpoints and measurements of §2.4 and the refusals of §2.2.
func DecodeList(raw []byte) (*List, error) {
	if len(raw) > MaxResolversSize {
		return nil, fmt.Errorf("%w: a list of %d bytes, the limit is %d", ErrTooLarge, len(raw), MaxResolversSize)
	}
	value, err := strictjson.Parse(raw)
	if err != nil {
		return nil, malformed(err)
	}
	top, err := strictjson.ObjectOf(value, "resolvers.json")
	if err != nil {
		return nil, malformed(err)
	}
	list, err := decodeList(top)
	if err != nil {
		return nil, malformed(err)
	}
	return list, nil
}

func decodeList(top strictjson.Object) (*List, error) {
	if err := schema(top); err != nil {
		return nil, err
	}
	out := &List{Also: map[string][]string{}}
	also, err := top.Object("also")
	if err != nil {
		return nil, err
	}
	for _, country := range also.Keys() {
		if out.Also[country], err = also.Texts(country); err != nil {
			return nil, err
		}
	}
	entries, err := top.List("resolvers")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for i, item := range entries {
		o, err := strictjson.ObjectOf(item, fmt.Sprintf("resolvers[%d]", i))
		if err != nil {
			return nil, err
		}
		entry, err := decodeEntry(o)
		if err != nil {
			return nil, err
		}
		if seen[entry.Name()] {
			return nil, strictjson.Malformed("%s: %s twice", o.Where(), entry.Name())
		}
		seen[entry.Name()] = true
		out.Entries = append(out.Entries, entry)
	}
	return out, nil
}

// isID is [a-z0-9][a-z0-9-]{0,62}.
func isID(id string) bool {
	if id == "" || len(id) > 63 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && (c != '-' || i == 0) {
			return false
		}
	}
	return true
}

// isCountry is [a-z]{2}.
func isCountry(country string) bool {
	return len(country) == 2 && country[0] >= 'a' && country[0] <= 'z' && country[1] >= 'a' && country[1] <= 'z'
}

func decodeEntry(o strictjson.Object) (Entry, error) {
	var e Entry
	var err error
	if e.ID, err = o.Text("id"); err != nil {
		return e, err
	}
	if !isID(e.ID) {
		return e, strictjson.Malformed("%s: the id %q is not [a-z0-9][a-z0-9-]{0,62}", o.Where(), e.ID)
	}
	if e.Operator, err = o.Text("operator"); err != nil {
		return e, err
	}
	if e.Country, err = o.Text("country"); err != nil {
		return e, err
	}
	if !isCountry(e.Country) && e.Country != GlobalList {
		return e, strictjson.Malformed("%s: the country %q is neither [a-z]{2} nor %s", o.Where(), e.Country, GlobalList)
	}
	if e.ASN, err = o.Integers("asn"); err != nil {
		return e, err
	}
	filtering, err := o.Text("filtering")
	if err != nil {
		return e, err
	}
	switch f := Filtering(filtering); f {
	case FilteringNone, FilteringBlocklistState, FilteringMalware, FilteringAds, FilteringFamily, FilteringRewrites:
		e.Filtering = f
	default:
		e.Filtering = FilteringUnknown
	}
	if o.Has("tier") {
		tier, err := o.Text("tier")
		if err != nil {
			return e, err
		}
		switch t := Tier(tier); t {
		case TierISP, TierNational, TierGlobal:
			e.Tier = t
		}
	}
	endpoints, err := o.List("endpoints")
	if err != nil {
		return e, err
	}
	for i, item := range endpoints {
		eo, err := strictjson.ObjectOf(item, fmt.Sprintf("%s.endpoints[%d]", o.Where(), i))
		if err != nil {
			return e, err
		}
		endpoint, known, err := decodeEndpoint(eo)
		if err != nil {
			return e, err
		}
		if known {
			e.Endpoints = append(e.Endpoints, endpoint)
		}
	}
	measurements, err := o.List("measurements")
	if err != nil {
		return e, err
	}
	for i, item := range measurements {
		mo, err := strictjson.ObjectOf(item, fmt.Sprintf("%s.measurements[%d]", o.Where(), i))
		if err != nil {
			return e, err
		}
		measurement, known, err := decodeMeasurement(mo)
		if err != nil {
			return e, err
		}
		if known {
			e.Measurements = append(e.Measurements, measurement)
		}
	}
	return e, nil
}

// optionalText is the key's value when the key is there (and then a string), and whether it was.
func optionalText(o strictjson.Object, key string) (string, bool, error) {
	if !o.Has(key) {
		return "", false, nil
	}
	text, err := o.Text(key)
	return text, err == nil, err
}

// addresses reads the key's array of IP literals: "an element of v4 that is not an IPv4 literal, or of v6 not an IPv6
// literal (no zone, no IPv4-mapped form)" refuses the file.
func addresses(o strictjson.Object, key string, v6 bool) ([]netip.Addr, error) {
	texts, err := o.Texts(key)
	if err != nil {
		return nil, err
	}
	out := make([]netip.Addr, 0, len(texts))
	for _, text := range texts {
		addr, err := netip.ParseAddr(text)
		switch {
		case err != nil, addr.Zone() != "":
			return nil, strictjson.Malformed("%s: %q holds %q, which is not an IP literal", o.Where(), key, text)
		case !v6 && !addr.Is4(), v6 && (!addr.Is6() || addr.Is4In6()):
			return nil, strictjson.Malformed("%s: %q holds %q, which is not an IPv%d literal", o.Where(), key, text, map[bool]int{false: 4, true: 6}[v6])
		case !isPublic(addr):
			return nil, strictjson.Malformed("%s: %q holds %q, which is not a public address", o.Where(), key, text)
		}
		out = append(out, addr)
	}
	return out, nil
}

// isPublic says whether a resolver's address may be one a release names: not unspecified, loopback, link-local,
// multicast or private (RFC 1918, unique-local). The documentation ranges are global unicast to Go and stay allowed,
// which is what the tests and the spec's examples are written with.
func isPublic(addr netip.Addr) bool {
	return !addr.IsUnspecified() && addr.IsGlobalUnicast() && !addr.IsPrivate()
}

// isHostname says whether text is a name as RFC 1123 writes one: labels of letters, digits and hyphens, none starting
// or ending with a hyphen or longer than 63, the whole at most 253, no trailing dot.
func isHostname(text string) bool {
	if text == "" || len(text) > 253 {
		return false
	}
	for _, label := range strings.Split(text, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	return true
}

// isHost says whether text is what a TLS server name or a URL's host may be: a name (RFC 1123) or an IP literal
// with no zone.
func isHost(text string) bool {
	if addr, err := netip.ParseAddr(text); err == nil {
		return addr.Zone() == ""
	}
	return isHostname(text)
}

func port(o strictjson.Object) (uint16, error) {
	n, err := o.Integer("port")
	if err != nil {
		return 0, err
	}
	if n < 1 || n > 65535 {
		return 0, strictjson.Malformed("%s: the port %d", o.Where(), n)
	}
	return uint16(n), nil
}

// decodeEndpoint reads an endpoint; known is false for one of a transport this reader does not know, which is
// skipped (its required keys are still held to their types).
func decodeEndpoint(o strictjson.Object) (e Endpoint, known bool, err error) {
	if e.Transport, err = o.Text("transport"); err != nil {
		return e, false, err
	}
	if e.V4, err = addresses(o, "v4", false); err != nil {
		return e, false, err
	}
	if e.V6, err = addresses(o, "v6", true); err != nil {
		return e, false, err
	}
	host, hasHost, err := optionalText(o, "host")
	if err != nil {
		return e, false, err
	}
	address, hasURL, err := optionalText(o, "url")
	if err != nil {
		return e, false, err
	}
	switch e.Transport {
	case TransportUDP, TransportTCP:
		if hasHost || hasURL {
			return e, false, strictjson.Malformed("%s: a %s endpoint with a host or a url", o.Where(), e.Transport)
		}
		if len(e.V4)+len(e.V6) == 0 {
			return e, false, strictjson.Malformed("%s: a %s endpoint with no address", o.Where(), e.Transport)
		}
		e.Port, err = port(o)
	case TransportDoT:
		if hasHost && !isHost(host) {
			return e, false, strictjson.Malformed("%s: the host %q is not a name or an IP literal", o.Where(), host)
		}
		e.Host = host
		e.Port, err = port(o)
	case TransportDoH:
		if hasHost && !isHost(host) {
			return e, false, strictjson.Malformed("%s: the host %q is not a name or an IP literal", o.Where(), host)
		}
		e.Host = host
		if !hasURL {
			return e, false, strictjson.Malformed("%s: a doh endpoint with no url", o.Where())
		}
		if err := checkDoHURL(address); err != nil {
			return e, false, strictjson.Malformed("%s: %v", o.Where(), err)
		}
		e.URL = address
	default:
		return e, false, nil
	}
	return e, err == nil, err
}

// checkDoHURL holds a DoH URL to be what dnstt takes and dials as it reads: https, no space or backslash, no user
// information and no fragment, a host that is a name or an IP literal, a port, if written, of 1 … 65535.
func checkDoHURL(text string) error {
	if !strings.HasPrefix(text, "https://") || strings.ContainsAny(text, " \t\n\v\f\r\\#\u0085\u00a0\u2028\u2029") {
		return fmt.Errorf("the url %q is not https://… without spaces, backslash or fragment", text)
	}
	u, err := url.Parse(text)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Opaque != "" || !isHost(u.Hostname()) {
		return fmt.Errorf("the url %q is not a DoH URL with a name or an IP address as its host", text)
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("the url %q has the port %q", text, p)
		}
	}
	return nil
}

func optionalBool(o strictjson.Object, key string) (*bool, error) {
	if !o.Has(key) {
		return nil, nil
	}
	b, err := o.Bool(key)
	if err != nil {
		return nil, err
	}
	return &b, nil
}

func optionalInteger(o strictjson.Object, key string) (*uint64, error) {
	if !o.Has(key) {
		return nil, nil
	}
	n, err := o.Integer(key)
	if err != nil {
		return nil, err
	}
	return &n, nil
}

// decodeMeasurement reads a summary; known is false for one of a vantage kind this reader does not know, which is
// skipped.
func decodeMeasurement(o strictjson.Object) (m Measurement, known bool, err error) {
	if m.Date, err = o.Text("date"); err != nil {
		return m, false, err
	}
	if _, perr := time.Parse(time.DateOnly, m.Date); perr != nil || len(m.Date) != len("2006-01-02") {
		return m, false, strictjson.Malformed("%s: the date %q is not YYYY-MM-DD", o.Where(), m.Date)
	}
	v, err := o.Object("vantage")
	if err != nil {
		return m, false, err
	}
	if m.Vantage.Country, err = v.Text("country"); err != nil {
		return m, false, err
	}
	if m.Vantage.Kind, err = v.Text("kind"); err != nil {
		return m, false, err
	}
	if asn, err := optionalInteger(v, "asn"); err != nil {
		return m, false, err
	} else if asn != nil {
		m.Vantage.ASN, m.Vantage.HasASN = *asn, true
	}
	if project, err := optionalBool(v, "project"); err != nil {
		return m, false, err
	} else if project != nil {
		m.Vantage.Project = *project
	}
	for key, into := range map[string]**bool{
		"probe_small": &m.ProbeSmall, "probe_large": &m.ProbeLarge, "udp": &m.UDP, "tcp": &m.TCP,
		"case0x20": &m.Case0x20, "intercepted": &m.Intercepted, "dnstt": &m.DNSTT, "masterdns": &m.MasterDNS,
		"slipstream": &m.Slipstream, "throttled": &m.Throttled,
	} {
		if *into, err = optionalBool(o, key); err != nil {
			return m, false, err
		}
	}
	for key, into := range map[string]**uint64{"max_answer": &m.MaxAnswer, "edns": &m.EDNS, "rate_qps": &m.RateQPS} {
		if *into, err = optionalInteger(o, key); err != nil {
			return m, false, err
		}
	}
	if (m.RateQPS == nil) != (m.Throttled == nil) {
		return m, false, strictjson.Malformed("%s: rate_qps and throttled come together", o.Where())
	}
	switch m.Vantage.Kind {
	case VantageHosting, VantageMobile, VantageWired:
		return m, true, nil
	}
	return m, false, nil
}
