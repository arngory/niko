package nikoray

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"libcore/nikofmt"
)

// The relays in front of a node (relay-v1 §4, RayRelays.kt): the subscription's `relays`, a row of a profile through
// each relay of its `via`, and the knock at a relay, with K_relay, which the core derives from the device key.

// Relay is a relay in front of a node (RayRelay): its address and its own SPA.
type Relay struct {
	ID     string      `json:"id"`
	Host   string      `json:"host"`
	SPA    SPAParams   `json:"spa"`
	SubPin string      `json:"sub_pin,omitempty"`
	Probe  *RelayProbe `json:"probe,omitempty"`
	// Local: the relay's own way out (relay-entry-v1 §13), nil where it tells none
	Local *RelayLocal `json:"local,omitempty"`
}

// RelayProbe is the relay's own probe-v1 endpoint (RayRelayProbe).
type RelayProbe struct {
	V      int    `json:"v"`
	Port   int    `json:"port"`
	Pin    string `json:"pin"`
	UDP    bool   `json:"udp"`
	Report bool   `json:"report"`
	Svc    *int   `json:"svc,omitempty"`
}

// RelayLocal is relays[].local: the country the relay lets the device out in, lower case ("" when it tells none), and
// its entry, nil for none or one this client does not read. The country is read for the rules alone (rules-v1 §6.2),
// so also of an entry that is not taken.
type RelayLocal struct {
	*RelayEntry
	Country string `json:"country,omitempty"`
}

// RelayEntry is the relay's own naive entry (RayRelayEntry). Certs are the certificates it may show, DER in base64url:
// a server is taken with exactly one of them (§4.2). The password is a secret.
type RelayEntry struct {
	V        int             `json:"v"`
	Svc      *int            `json:"svc,omitempty"`
	Port     int             `json:"port"`
	UDP      bool            `json:"udp"`
	Lists    int64           `json:"lists"`
	Certs    []string        `json:"certs"`
	User     string          `json:"user"`
	Password string          `json:"password"`
	Next     *RelayEntryNext `json:"next,omitempty"`
	// Unattested is "allow" where the entry takes a device that is not proven (raycontrol v0.38.0), "" elsewhere
	Unattested string `json:"unattested,omitempty"`
}

// RelayEntryNext is the entry's next password, from From on (the node's clock).
type RelayEntryNext struct {
	Password string `json:"password"`
	From     int64  `json:"from"`
}

// PasswordAt is the entry's password at now, by the node's clock.
func (e *RelayEntry) PasswordAt(now int64) string {
	if e.Next != nil && now >= e.Next.From {
		return e.Next.Password
	}
	return e.Password
}

// Mark is what a config takes of the entry at now and of its relay's knock, as a hash (RayRelayEntry.mark): the running
// core is built anew when it changes. Not Lists, which moves with every version of the lists.
func (e *RelayEntry) Mark(relay *Relay, now int64) string {
	spa, _ := json.Marshal(relay.SPA)
	certs := slices.Sorted(slices.Values(e.Certs))
	fields := append([]string{relay.Host, string(spa), strconv.Itoa(e.Port), strconv.FormatBool(e.UDP), e.User, e.PasswordAt(now),
		e.Unattested}, certs...)
	sum := sha256.Sum256([]byte(strings.Join(fields, "\n")))
	return hex.EncodeToString(sum[:])
}

// Entry is the relay's entry, nil for none.
func (r *Relay) Entry() *RelayEntry {
	if r == nil || r.Local == nil {
		return nil
	}
	return r.Local.RelayEntry
}

// Country is the country the relay lets the device out in, "" when it tells none.
func (r *Relay) Country() string {
	if r == nil || r.Local == nil {
		return ""
	}
	return r.Local.Country
}

// maxEntryCerts: app-attest-v1 §4.2, a binding takes 1 to 8 values.
const maxEntryCerts = 8

var countryCode = regexp.MustCompile(`^[a-z]{2}$`)

// relaysOf is RayRelay.listFromJson of the payload: the relays that read, in order.
func relaysOf(payload map[string]any) []Relay {
	list, _ := array(payload, "relays")
	var relays []Relay
	for _, v := range list {
		if o, ok := v.(map[string]any); ok {
			if r, err := relayOf(o); err == nil {
				relays = append(relays, r)
			}
		}
	}
	return relays
}

func relayOf(o map[string]any) (Relay, error) {
	var r Relay
	var ok bool
	if r.ID, ok = gsonString(o["id"]); !ok || nikofmt.KtIsBlank(r.ID) {
		return r, errors.New("a relay without an id")
	}
	if r.Host, ok = gsonString(o["host"]); !ok || nikofmt.KtIsBlank(r.Host) {
		return r, errors.New("a relay without a host")
	}
	spa, ok := o["spa"].(map[string]any)
	if !ok {
		return r, errors.New("a relay without its SPA")
	}
	var err error
	if r.SPA, err = spaFromJSON(spa); err != nil {
		return r, err
	}
	r.SubPin, _ = primitiveString(o, "sub_pin")
	r.Probe = relayProbeOf(object(o, "probe"))
	if local := object(o, "local"); local != nil {
		country, _ := primitiveString(local, "country")
		if !countryCode.MatchString(country) {
			country = ""
		}
		if entry := relayEntryOf(local); entry != nil || country != "" {
			r.Local = &RelayLocal{RelayEntry: entry, Country: country}
		}
	}
	return r, nil
}

func relayProbeOf(o map[string]any) *RelayProbe {
	v, okV := asInt(o["v"])
	port, okPort := asInt(o["port"])
	pin, okPin := gsonString(o["pin"])
	udp, okUDP := optionalBool(o, "udp")
	report, okReport := optionalBool(o, "report")
	svc, okSvc := optionalInt(o, "svc")
	if !okV || !okPort || !okPin || !okUDP || !okReport || !okSvc || v != 1 || port < 1 || port > 65535 ||
		nikofmt.KtIsBlank(pin) {
		return nil
	}
	return &RelayProbe{V: 1, Port: int(port), Pin: pin, UDP: udp, Report: report, Svc: svc}
}

// relayEntryOf is RayRelayEntry.fromJson: relays[].local of version 1, nil for one that does not read whole.
func relayEntryOf(o map[string]any) *RelayEntry {
	if v, ok := asInt(o["v"]); !ok || v != 1 {
		return nil
	}
	e := &RelayEntry{V: 1}
	port, okPort := asInt(o["port"])
	udp, okUDP := optionalBool(o, "udp")
	svc, okSvc := optionalInt(o, "svc")
	user, okUser := gsonString(o["user"])
	password, okPassword := gsonString(o["password"])
	if !okPort || !okUDP || !okSvc || !okUser || !okPassword || port < 1 || port > 65535 ||
		nikofmt.KtIsBlank(user) || nikofmt.KtIsBlank(password) {
		return nil
	}
	e.Port, e.UDP, e.Svc, e.User, e.Password = int(port), udp, svc, user, password
	if v, ok := o["lists"]; ok {
		if e.Lists, ok = asLong(v); !ok {
			return nil
		}
	}
	certs, _ := array(o, "certs")
	if len(certs) < 1 || len(certs) > maxEntryCerts {
		return nil
	}
	for _, v := range certs {
		cert, ok := gsonString(v)
		if !ok || !isCertificate(cert) {
			return nil
		}
		e.Certs = append(e.Certs, cert)
	}
	if next := object(o, "next"); next != nil {
		var from int64
		if v, ok := next["from"]; ok {
			if from, ok = asLong(v); !ok {
				return nil
			}
		}
		if v, ok := next["password"]; ok {
			password, ok := gsonString(v)
			if !ok || nikofmt.KtIsBlank(password) {
				return nil
			}
			e.Next = &RelayEntryNext{Password: password, From: from}
		}
	}
	if word, _ := primitiveString(o, "unattested"); word == "allow" {
		e.Unattested = word
	}
	return e
}

// isCertificate: der, base64url, is one X.509 certificate and nothing after it.
func isCertificate(der string) bool {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(der, "="))
	if err != nil {
		return false
	}
	_, err = x509.ParseCertificate(raw)
	return err == nil
}

// optionalBool is JsonElement.getAsBoolean of a field, false for none; ok false where Gson throws.
func optionalBool(o map[string]any, name string) (value, ok bool) {
	v, has := o[name]
	if !has {
		return false, true
	}
	s, ok := gsonString(v)
	return strings.EqualFold(s, "true"), ok
}

// optionalInt is a primitive field's getAsInt, nil for none and for one that is no primitive.
func optionalInt(o map[string]any, name string) (*int, bool) {
	v, has := o[name]
	if !has || !isPrimitive(v) {
		return nil, true
	}
	n, ok := asInt(v)
	if !ok {
		return nil, false
	}
	i := int(n)
	return &i, true
}

// via is what a row's key has between the profile's key and the relay's id (RayRelays.VIA).
const via = "#via-"

// ViaKey is the key of a profile's row through a relay. The part before the first '#' stays the service's id.
func ViaKey(key, relay string) string { return key + via + relay }

// ProfileKey is the key of the profile a row is of: the row's own, without the relay it goes through.
func ProfileKey(key string) string {
	key, _, _ = strings.Cut(key, via)
	return key
}

// RelayOfKey is the id of the relay a row goes through, "" for a row straight to the node.
func RelayOfKey(key string) string {
	_, relay, _ := strings.Cut(key, via)
	return relay
}

// viaOf is the relays a profile also goes through: its `via`, each once.
func viaOf(profile map[string]any) []string {
	list, _ := array(profile, "via")
	var ids []string
	for _, v := range list {
		if id, ok := gsonString(v); ok && !nikofmt.KtIsBlank(id) {
			ids = append(ids, id)
		}
	}
	return distinct(ids)
}

// viaLinkOf is a profile's, or its next's, own line through a relay by the relay's name (relay-names-v1 §8,
// `via_links`), "" for none.
func viaLinkOf(o map[string]any, relay string) string {
	link, _ := object(o, "via_links")[relay].(string)
	if nikofmt.KtIsBlank(link) {
		return ""
	}
	return link
}

// viaLink is RayRelays.viaLink: the profile's link through the relay, at the relay's host; UDP (Hysteria2) on 443
// without port hopping, which relay-v1 §4 leaves off. The credentials, the names and the pins stay the node's: the
// tunnel ends there. "" for a link that does not read. The link stays as written but for its authority and mport.
func viaLink(link string, relay Relay) string {
	scheme, rest, ok := strings.Cut(link, "://")
	if !ok || scheme == "" {
		return ""
	}
	if _, err := nikofmt.ParseOkURL("https://" + rest); err != nil {
		return ""
	}
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	authority, tail := rest[:end], rest[end:]
	userInfo, hostPort := "", authority
	if i := strings.LastIndexByte(authority, '@'); i >= 0 {
		userInfo, hostPort = authority[:i], authority[i+1:]
	}
	port := ""
	if strings.HasPrefix(hostPort, "[") {
		_, port, _ = strings.Cut(hostPort, "]")
		port = strings.TrimPrefix(port, ":")
	} else {
		_, port, _ = strings.Cut(hostPort, ":")
	}
	if scheme == "hysteria2" || scheme == "hy2" {
		port = "443"
	}
	host := strings.Trim(relay.Host, "[]")
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	// the node's port hopping is not at the relay
	if before, after, ok := strings.Cut(tail, "?"); ok {
		query, fragment, hasFragment := strings.Cut(after, "#")
		if query != "" {
			var kept []string
			for _, part := range strings.Split(query, "&") {
				if name, _, _ := strings.Cut(part, "="); name != "mport" {
					kept = append(kept, part)
				}
			}
			tail = before
			if q := strings.Join(kept, "&"); q != "" {
				tail += "?" + q
			}
			if hasFragment {
				tail += "#" + fragment
			}
		}
	}
	out := scheme + "://"
	if userInfo != "" {
		out += userInfo + "@"
	}
	out += host
	if port != "" {
		out += ":" + port
	}
	return out + tail
}

// viaRows are the rows of a profile through the relays of its via, row the profile's own. An error leaves out the row
// it is of and those after it, as the app's.
func viaRows(profile map[string]any, row Row, relays []Relay, dnsAuthV2 bool, settings nikofmt.Settings) ([]Row, error) {
	var rows []Row
	next, _ := profile["next"].(map[string]any)
	name := ""
	if n := nikofmt.Base(row.Bean).Name; n != nil {
		name = *n
	}
	for _, id := range viaOf(profile) {
		relay := relayByID(relays, id)
		if relay == nil {
			continue
		}
		links := row.Links
		links.Name = name + " · " + relay.ID
		// relay-names-v1 §8: the node's own line through the relay by its name where it sends one, else the profile's
		// line with the relay's address for the host. The same switch as the profile's: next.via_links, or via_links
		// as it is where that has none
		byName := viaLinkOf(profile, relay.ID)
		if byName != "" {
			links.Link = byName
			if links.Next != "" {
				if links.Next = viaLinkOf(next, relay.ID); links.Next == "" {
					links.Next = byName
				}
			}
		} else {
			if links.Link = viaLink(links.Link, *relay); links.Link == "" {
				continue
			}
			if links.Next != "" {
				links.Next = viaLink(links.Next, *relay)
			}
		}
		bean, err := ParseRow(links.ActiveLink(), settings)
		if err != nil {
			return rows, err
		}
		nikofmt.Base(bean).Name = &links.Name
		bean.InitializeDefaultValues()
		signWithHint(bean, dnsAuthV2)
		rows = append(rows, Row{Key: ViaKey(row.Key, relay.ID), Bean: bean, Links: links})
	}
	return rows, nil
}

func relayByID(relays []Relay, id string) *Relay {
	for i := range relays {
		if relays[i].ID == id {
			return &relays[i]
		}
	}
	return nil
}

// Relay is the node's relay of an id, nil for none.
func (n *Node) Relay(id string) *Relay {
	if id == "" {
		return nil
	}
	return relayByID(n.Relays, id)
}

// The ways of a rule on a relay for a device that proves nothing (RayNode.relayWay).
const (
	// RelayEntryUsed: the rule leads to the relay's entry
	RelayEntryUsed = "entry"
	// RelayEntryProof: the entry takes proven phones alone
	RelayEntryProof = "proof"
	// RelayEntryNone: the relay is not the node's, has no entry this client reads, or is not used by its address or id
	RelayEntryNone = "none"
)

// RelayWay is the way of the node's relay (relay-entry-v1 §14): anything but RelayEntryUsed, and the rule does what its
// fallback says. By its address: a name would go into the TLS, which the entry takes without one (§4.2). A relay with the
// node_id of an imported node is not taken.
func (n *Node) RelayWay(id string, nodes []Node) string {
	relay := n.Relay(id)
	if relay == nil || relay.Entry() == nil || len(Addrs([]string{relay.Host})) == 0 || strings.EqualFold(n.SPA.NodeID, relay.SPA.NodeID) {
		return RelayEntryNone
	}
	for i := range nodes {
		if strings.EqualFold(nodes[i].SPA.NodeID, relay.SPA.NodeID) {
			return RelayEntryNone
		}
	}
	if relay.Entry().Unattested != "allow" {
		return RelayEntryProof
	}
	return RelayEntryUsed
}

// OpenEntry is the node's relay whose entry a rule leads to (RelayWay), nil for none.
func (n *Node) OpenEntry(id string, nodes []Node) *Relay {
	if n.RelayWay(id, nodes) != RelayEntryUsed {
		return nil
	}
	return n.Relay(id)
}

// RelayAt is RayNode.relayAt: the relay with this address, for a profile's row through it.
func (n *Node) RelayAt(address string) *Relay {
	host := strings.TrimSuffix(strings.TrimPrefix(nikofmt.KtTrim(address), "["), "]")
	for i := range n.Relays {
		if strings.EqualFold(strings.Trim(n.Relays[i].Host, "[]"), host) {
			return &n.Relays[i]
		}
	}
	return nil
}

// RelaySPAJSON is RayRelay.spaJson: the relay's SPA for libcore's own requests, the device key and the node behind it.
func (n *Node) RelaySPAJSON(r *Relay) (map[string]any, error) {
	data, err := json.Marshal(r.SPA)
	if err != nil {
		return nil, err
	}
	var o map[string]any
	if err = json.Unmarshal(data, &o); err != nil {
		return nil, err
	}
	o["device_key"] = n.DeviceKey
	o["relay"] = map[string]any{"exit_node_id": n.SPA.NodeID, "id": r.ID}
	return o, nil
}
