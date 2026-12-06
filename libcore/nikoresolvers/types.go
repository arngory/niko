package nikoresolvers

import (
	"errors"
	"fmt"
	"net/netip"

	"libcore/gittags"
	"libcore/strictjson"
)

const (
	// Repository is the lists' repository on GitHub.
	Repository = "arngory/niko-resolvers"
	// TagPrefix is what a release's tag starts with before the epoch: r1.12.
	TagPrefix = "r"
	// TrustedCommentPrefix is what a signature's trusted comment starts with; the tag's name follows: "niko-resolvers
	// manifest r1.12" (spec §3.1).
	TrustedCommentPrefix = "niko-resolvers manifest "

	// ManifestName and ResolversName are the files of a release (spec §1, §2.3).
	ManifestName  = "manifest.json"
	ResolversName = "resolvers.json"

	// The caps of spec §2.3: "Read no further than the cap (or the manifest's size) and refuse what is longer."
	MaxManifestSize  = 4 << 10
	MaxSignatureSize = 4 << 10
	MaxResolversSize = 1 << 20

	// SchemaVersion is the "v" of both files.
	SchemaVersion = 1
	// MaxNumber is the largest integer of the files: 2^53.
	MaxNumber = strictjson.MaxNumber

	// MaxManifestsPerCheck is how many of the highest tags above the held version a check fetches the manifests of
	// (spec §1.1).
	MaxManifestsPerCheck = 4

	// MinSlipstreamEDNS is the least EDNS size a resolver must pass for slipstream (spec §6): its QUIC packets, about
	// 900 bytes, come back whole only through it, and slipstream has no TCP to fall back to.
	MinSlipstreamEDNS = 1206
	// MaxSlipstreamResolvers is how many resolvers slipstream takes: a path each (libcore/nikoconf maxSlipResolvers).
	MaxSlipstreamResolvers = 4
)

// The kinds of refusal, for errors.Is. A refusal says which rule refused; nothing is retried by "reading a little less
// strictly".
var (
	// ErrFormat: a file that is not what spec §2 describes, by any of §2.2's refusals (the strict reading of JSON
	// among them) or a tag name that is not canonical. strictjson.ErrMalformed is wrapped with it when the bytes were
	// not JSON of the grammar.
	ErrFormat = errors.New("nikoresolvers: malformed")
	// ErrTooLarge: a file over its cap (the manifest, a signature, resolvers.json), checked before anything is
	// parsed. It is gittags' error, so that one test serves a file refused while fetched and one refused given.
	ErrTooLarge = gittags.ErrTooLarge
	// ErrEpoch: the manifest's or the tag's epoch is not one the reader has a key for (spec §3.3), or is below the
	// lowest a build takes (epoch 0 is for test vectors only).
	ErrEpoch = errors.New("nikoresolvers: an epoch with no key")
	// ErrTagMismatch: the tag's name is not "r" + the manifest's epoch + "." + its version byte for byte: a false
	// tag (spec §1; r1.08 holding version 8 is false).
	ErrTagMismatch = errors.New("nikoresolvers: the tag's name is not the manifest's epoch and version")
	// ErrSignature: no signature holds under a key of the epoch, in the prehashed form; minisign's own error is
	// wrapped with it (minisign.ErrLegacy for the legacy "Ed" form, which is refused whether or not it holds).
	ErrSignature = errors.New("nikoresolvers: no signature holds")
	// ErrTrustedComment: the signature holds and its trusted comment is not exactly "niko-resolvers manifest
	// r<E>.<N>", the tag's name (spec §3.1).
	ErrTrustedComment = errors.New("nikoresolvers: another trusted comment")
	// ErrFileSize and ErrFileHash: resolvers.json is not the manifest's, by its size (checked first) or its SHA-256.
	ErrFileSize = errors.New("nikoresolvers: the file's size is not the manifest's")
	ErrFileHash = errors.New("nikoresolvers: the file's SHA-256 is not the manifest's")
	// ErrRollback: a version below the held one in the held epoch, or an epoch below the held one: "a reader never
	// takes a version lower than the one it holds, including the build-embedded snapshot" (spec §3.3).
	ErrRollback = errors.New("nikoresolvers: a release below the held one")
	// ErrOtherManifest: "a manifest with the held version but another SHA-256 is refused and is an event: one version,
	// one manifest" (spec §3.3).
	ErrOtherManifest = errors.New("nikoresolvers: the held version with another manifest")
)

func malformed(err error) error {
	if errors.Is(err, ErrFormat) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrFormat, err)
}

func format(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrFormat, fmt.Sprintf(format, args...))
}

// Manifest is manifest.json (spec §2.3), what a reader keeps of it: the files of other names are skipped.
type Manifest struct {
	Epoch, Version uint64
	// Built is the build time, unix seconds, the built commit's time: what a client shows as the list's age. Nothing
	// decides by it.
	Built uint64
	// Resolvers is the manifest's entry for resolvers.json: its SHA-256 and size.
	Resolvers ManifestFile
}

// ManifestFile is an entry of the manifest's files.
type ManifestFile struct {
	Name   string
	SHA256 string
	Size   uint64
}

// Filtering is an entry's "filtering" (spec §2.5): what the resolver does with names it does not know. A value this
// reader does not know is FilteringUnknown.
type Filtering string

const (
	FilteringNone           Filtering = "none"
	FilteringBlocklistState Filtering = "blocklist-state"
	FilteringMalware        Filtering = "malware"
	FilteringAds            Filtering = "ads"
	FilteringFamily         Filtering = "family"
	FilteringRewrites       Filtering = "rewrites"
	FilteringUnknown        Filtering = "unknown"
)

// Tier is where an entry's resolver stands, an optional field of the file (spec §2.4, to come): isp is an operator's
// own, for the network it serves, national one of the country's, global an international service. An absent value, or
// one this reader does not know, is TierUnknown, all of them one tier after the known ones.
type Tier string

const (
	TierISP      Tier = "isp"
	TierNational Tier = "national"
	TierGlobal   Tier = "global"
	TierUnknown  Tier = ""
)

// The transports of an endpoint this reader knows; an endpoint of another is skipped (spec §2.2).
const (
	TransportUDP = "udp"
	TransportTCP = "tcp"
	TransportDoT = "dot"
	TransportDoH = "doh"
)

// The kinds of vantage this reader knows; a measurement of another kind is skipped.
const (
	VantageHosting = "hosting"
	VantageMobile  = "mobile"
	VantageWired   = "wired"
)

// GlobalList is the country of the entries of international services.
const GlobalList = "global"

// List is resolvers.json (spec §2.4).
type List struct {
	// Also maps a country (a list a client may have no entries of) to entries of other lists worth trying from it,
	// "<country>/<id>", in the order the file gives.
	Also map[string][]string
	// Entries are the file's entries in its order (by country, then id). Endpoints of unknown transport and
	// measurements of unknown vantage kind are not in them.
	Entries []Entry
}

// Entry is a resolver of a list.
type Entry struct {
	ID, Operator string
	// Country is the list the entry is in: a lower-case alpha-2 code, or GlobalList.
	Country   string
	ASN       []uint64
	Filtering Filtering
	// Tier is the entry's optional "tier"; TierUnknown when absent or not known.
	Tier      Tier
	Endpoints []Endpoint
	// Measurements are newest first, at most 16 in a file.
	Measurements []Measurement
}

// Name is the entry as "also" and the diagnostics name it: <country>/<id>.
func (e Entry) Name() string { return e.Country + "/" + e.ID }

// Endpoint is how an entry is reached (spec §2.4).
type Endpoint struct {
	Transport string
	// Port is the port of udp, tcp and dot; 0 for doh, whose URL holds it.
	Port uint16
	// Host is the TLS server name of a dot endpoint, the URL's host of a doh endpoint when a name; empty when absent.
	Host string
	// URL is the DoH URL, "https://…"; empty for the others.
	URL string
	// V4 and V6 are IP literals: the resolver's addresses for udp and tcp (at least one in all), the addresses to
	// connect to (bootstrap) for dot and doh, possibly none.
	V4, V6 []netip.Addr
}

// Vantage is where a measurement was made from: its kind and country, and for an outside one the AS; "project" marks
// the project's own vantage points.
type Vantage struct {
	Country, Kind string
	ASN           uint64
	HasASN        bool
	Project       bool
}

// Measurement is a per-vantage summary of an entry (spec §4.1). Every field but Date and Vantage is nil when the
// files said nothing of it.
type Measurement struct {
	// Date is the day, YYYY-MM-DD, as the file writes it.
	Date    string
	Vantage Vantage

	ProbeSmall, ProbeLarge *bool
	MaxAnswer              *uint64
	UDP, TCP               *bool
	// EDNS is the smallest EDNS size the node saw from the resolver.
	EDNS        *uint64
	Case0x20    *bool
	Intercepted *bool
	// DNSTT, MasterDNS and Slipstream: whether a session of that engine through the entry worked end to end.
	DNSTT, MasterDNS, Slipstream *bool
	// RateQPS and Throttled come together: with Throttled true, the lowest rate in queries a second at which a
	// session saw throttling begin; with false, the highest rate reached without it.
	RateQPS   *uint64
	Throttled *bool
}

// Held is the release a reader holds: its epoch, version and the SHA-256 of its manifest. The build-embedded snapshot
// is a floor under it: pass the higher of the two (Floor). The zero Held is nothing held.
type Held struct {
	Epoch, Version uint64
	// ManifestSHA256 is the hex SHA-256 of the held manifest.json, lower case; empty when not known. With it the
	// check can tell "one version, one manifest" from a manifest of the held version that is another.
	ManifestSHA256 string
}

// Higher is the higher of two held releases, by epoch, then version; of the same version the one that knows its
// manifest's hash.
func (h Held) Higher(other Held) Held {
	switch {
	case h.above(other.Epoch, other.Version):
		return other
	case other.Epoch == h.Epoch && other.Version == h.Version && h.ManifestSHA256 == "":
		return other
	}
	return h
}

func (h Held) above(epoch, version uint64) bool {
	return epoch > h.Epoch || epoch == h.Epoch && version > h.Version
}

// Floor is the highest of the held releases, nil ones passed over: the held list and the embedded snapshot, which is
// the floor (spec §3.3).
func Floor(releases ...*Release) Held {
	var out Held
	for _, r := range releases {
		if r != nil && out.above(r.Epoch, r.Version) {
			out = r.Held()
		}
	}
	return out
}

// Supersedes is nil when a release with the epoch and the version and the SHA-256 of its manifest may replace what is
// held: above it in the order of epochs, then versions. Below it, or in a lower epoch, is ErrRollback; the held
// version with another manifest is ErrOtherManifest (an event), and with the same one is ErrRollback too: nothing
// new. "A release of a higher epoch it has a key for supersedes any release of a lower one; it never goes back to a
// lower epoch" (spec §3.3).
func (h Held) Supersedes(epoch, version uint64, manifestSHA256 string) error {
	switch {
	case h.above(epoch, version):
		return nil
	case epoch == h.Epoch && version == h.Version && h.ManifestSHA256 != "" && manifestSHA256 != h.ManifestSHA256:
		return fmt.Errorf("%w: r%d.%d is held as %s, this one is %s", ErrOtherManifest, epoch, version, h.ManifestSHA256, manifestSHA256)
	}
	return fmt.Errorf("%w: r%d.%d is not above r%d.%d", ErrRollback, epoch, version, h.Epoch, h.Version)
}

// TagName is the name of the release's tag: r1.12.
func TagName(epoch, version uint64) string {
	return fmt.Sprintf("%s%d.%d", TagPrefix, epoch, version)
}
