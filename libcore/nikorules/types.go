package nikorules

import (
	"context"
	"errors"
	"time"

	"libcore/minisign"
	"libcore/nikosig"
)

// Active says whether rules-v1 does anything. While it is false the plan of every node is empty, the weekly check
// never runs and nothing is fetched: with no plan the config generators write what they wrote before, byte for byte.
// It is true from 1.70.0, every part in place: the lists through the node and its relays, the check against GitHub,
// the administrator's rules with their locked rows on the node's screen and above the user's rules. A part alone was
// unsafe; turning it off again turns all of them off together.
const Active = true

// The limits of FORMAT.md §7: "manifest.json ≤ 1 MiB; any file ≤ 32 MiB; timestamp.json ≤ 4 KiB; a .minisig ≤ 4 KiB.
// Read no further than the limit (or than the manifest's size) and refuse what is longer."
const (
	MaxManifestSize  = 1 << 20
	MaxFileSize      = 32 << 20
	MaxTimestampSize = 4 << 10
	MaxSignatureSize = 4 << 10
)

const (
	// MaxVersion is the largest version, epoch and any other integer of the signed files: 2^53 (FORMAT.md §4,
	// "version: integer, 1 … 2^53"; §1, "each at most 2^53").
	MaxVersion uint64 = 1 << 53
	// SchemaVersion is the "v" of manifest.json, of timestamp.json and of the subscription's rules field. Another
	// value in a manifest or a timestamp refuses it (FORMAT.md §4); in the field it makes the client skip the field
	// whole (rules-v1 §5).
	SchemaVersion = 1
	// MaxSRSVersion is the newest sing-box rule-set format the core reads: "A client does not load a file newer than
	// its core" (FORMAT.md §4, srs_version).
	MaxSRSVersion = 5
	// maxManifestSRSVersion is the largest srs_version a manifest may hold (a byte): 1 to 255, outside it the manifest
	// is refused. A version above MaxSRSVersion only makes that set not available (CheckFile).
	maxManifestSRSVersion = 255
	// MaxTagLen is the longest tag a reader takes, in bytes (a builder writes up to 64): a files[] item with a
	// longer one is skipped, and the manifest stays valid.
	MaxTagLen = 128
	// FreshnessSpan is a timestamp's term: expires is signed + 1 209 600 seconds (14 days) exactly; any other term
	// refuses the timestamp (the format decisions of 2026-12-05, b).
	FreshnessSpan = 14 * 24 * time.Hour
	// MaxSignedAhead: "signed more than 2 days ahead of the reader's reference time leaves it unconfirmed"
	// (FORMAT.md §9 step 7).
	MaxSignedAhead = 2 * 24 * time.Hour
)

// The kinds of error the checks answer with, for errors.Is. A refusal says which rule refused; nothing here is
// retried by "trying a little less strictly".
var (
	// ErrNotImplemented is what a part not written yet answers.
	ErrNotImplemented = errors.New("nikorules: not implemented")
	// ErrTooLarge: a file over its limit of FORMAT.md §7.
	ErrTooLarge = errors.New("nikorules: over the size limit")
	// ErrFormat: a file that is not what FORMAT.md §3–§6 describe. A reader is strict and refuses the whole file
	// on any of (the format decisions of 2026-12-05, c): bytes that are not UTF-8, a byte order mark, a byte after
	// the top-level value; a key twice in one object; a key anywhere that is not [a-z][a-z0-9_]*; a number anywhere
	// that is not 0|[1-9][0-9]* or is above 2^53; a known key with null or of the wrong type, a required key
	// missing; "v" other than 1; a version below 1; a sha256 that is not 64 lower-case hex digits, a country that
	// is not [a-z]{2}, a name outside the tag grammar; no freshness keys, or one that is not a minisign public
	// key; a cdn file in another form than text or with a country. Unknown keys of that grammar are ignored; a
	// file of an unknown kind or form is skipped.
	ErrFormat = errors.New("nikorules: malformed")
	// ErrSignature: no signature holds under a key that may sign the file (a lists key of the trust for a manifest,
	// a freshness key of the manifest for a timestamp), the legacy form "Ed" among the reasons, and an ML-DSA-65 file
	// of that key's pair that is there and does not hold (nikosig's error is wrapped with it).
	ErrSignature = errors.New("nikorules: no trusted signature holds")
	// ErrTrustedComment: the signature holds, its trusted comment is not exactly "niko-routes manifest
	// m<epoch>.<version>" or "niko-routes timestamp m<epoch>.<version> <signed>", the decimal values of the file's own
	// fields (FORMAT.md §2 with the format decisions of 2026-12-05, d: the comment carries the tag's name).
	ErrTrustedComment = errors.New("nikorules: another trusted comment")
	// ErrEpoch: "A manifest whose epoch is not the reader's built-in epoch is refused" (FORMAT.md §8); so is a
	// timestamp, which carries its epoch too (the format decisions of 2026-12-05, e).
	ErrEpoch = errors.New("nikorules: another epoch")
	// ErrRollback: a version below the one accepted in this epoch (FORMAT.md §8).
	ErrRollback = errors.New("nikorules: a version below the accepted one")
	// ErrOtherManifest: "A manifest with the accepted version but another SHA-256 is refused and is an event: one
	// version, one manifest" (FORMAT.md §8).
	ErrOtherManifest = errors.New("nikorules: the accepted version with another hash")
	// ErrTimestampManifest: the timestamp names another manifest, by SHA-256 or by version (FORMAT.md §9 step 4).
	ErrTimestampManifest = errors.New("nikorules: the timestamp names another manifest")
	// ErrFreshnessSpan: a timestamp whose expires is not its signed + FreshnessSpan exactly.
	ErrFreshnessSpan = errors.New("nikorules: the timestamp's term is void")
	// ErrFileSize and ErrFileHash: a file that is not the manifest's, by its size (checked first) or its SHA-256
	// (FORMAT.md §9 step 5).
	ErrFileSize = errors.New("nikorules: another size than the manifest's")
	ErrFileHash = errors.New("nikorules: another SHA-256 than the manifest's")
	// ErrNotHeld: a Source answered that it does not have the file (Source).
	ErrNotHeld = errors.New("nikorules: the source does not have the file")
	// ErrSRSVersion: a rule-set of a format newer than MaxSRSVersion.
	ErrSRSVersion = errors.New("nikorules: a rule-set format newer than the core's")
)

// Trust is what a build trusts for the lists: its epoch and the lists keys of that epoch. "The lists keys are built
// into the readers; the freshness keys a reader takes only from the signed manifest" (FORMAT.md §2). "Production
// epochs are ≥ 1. Epoch 0 is the test vectors' and no production reader accepts it" (FORMAT.md §4): a Trust of epoch
// 0 exists in test code only.
type Trust struct {
	Epoch uint64
	Keys  []minisign.PublicKey
	// MLDSA is the ML-DSA-65 keys paired with each of Keys (hybrid-sig-v1), by that key's ID (KeyID): a signature of one
	// lists key's pair never stands beside another's. A key with none is read by its minisign signature alone.
	MLDSA map[string][]nikosig.PublicKey
}

// signers is the trust's lists keys, each with its pair.
func (t Trust) signers() []nikosig.Verifier {
	out := make([]nikosig.Verifier, 0, len(t.Keys))
	for _, key := range t.Keys {
		out = append(out, nikosig.Verifier{Minisign: key, MLDSA: t.MLDSA[KeyID(key)]})
	}
	return out
}

// MLDSAFiles is the ML-DSA-65 signature files of one manifest, as fetched, by the ID of the key each is named after
// (nikosig.PublicKey.FileName). A file that is there and empty is an empty slice, not nil: it is refused, as any file
// there that does not hold, where a key with no file is none.
type MLDSAFiles map[string][]byte

// of is the signer's file and the ID it is under: nil and "" when it has none.
func (f MLDSAFiles) of(signer nikosig.Verifier) ([]byte, string) {
	for _, key := range signer.MLDSA {
		if file, ok := f[key.KeyID()]; ok {
			if file == nil {
				file = []byte{}
			}
			return file, key.KeyID()
		}
	}
	return nil, ""
}

// Accepted is the manifest a reader accepted last in its epoch: "The accepted version only grows, and it is kept per
// epoch" (FORMAT.md §8). The zero value is "none yet". SHA256 is the lower-case hex of the manifest's bytes; empty
// when only the number is known.
type Accepted struct {
	Version uint64
	SHA256  string
}

// The forms of a file (FORMAT.md §4, files[].form).
const (
	FormSRS     = "srs"     // <tag>.srs: a sing-box rule-set, the client's
	FormText    = "text"    // <tag>.txt: the node's and the relay's
	FormEntries = "entries" // <tag>.entries.json: the records
)

// The kinds of a file (FORMAT.md §4, files[].kind). The kind comes from the client's own verified manifest, found by
// the file's name, never from the node's word (rules-v1 §5: "kind в sets[] нет и не будет").
const (
	KindInsideOnly = "inside-only"
	KindBlocked    = "blocked"
	KindAds        = "ads"
	KindCountry    = "country"
	KindCDN        = "cdn"
)

// Manifest is a verified manifest.json (FORMAT.md §4): only VerifyManifest makes one.
type Manifest struct {
	// Epoch: "epoch of the lists keys; must equal the reader's built-in epoch".
	Epoch uint64
	// Version: "integer, 1 … 2^53; grows by release within an epoch".
	Version uint64
	// Issued: "build time, unix seconds (the commit time of the build, for reproducibility); for display only".
	Issued int64
	// FreshnessKeys: "minisign public keys (RW…) that may sign timestamp.json for this version"; never empty.
	FreshnessKeys []minisign.PublicKey
	// Files: "the files of this version", without those of a kind or a form this reader does not know ("A file with
	// an unknown kind or form is skipped; the manifest stays valid").
	Files []File
	// SHA256 is the SHA-256 of the manifest's bytes as fetched, lower-case hex: what timestamp.json names
	// (manifest.sha256) and what Accepted keeps.
	SHA256 string
}

// File is one of a manifest's files[] (FORMAT.md §4).
type File struct {
	// Name: "<tag>.srs, <tag>.txt or <tag>.entries.json" (FORMAT.md §6): "A tag is [a-z0-9-] with dots inside,
	// never ending in .entries, .srs or .txt; a file name is a tag plus exactly one of .srs, .txt, .entries.json".
	Name string
	// Tag is Name without the suffix of its form: what an enforce rule's set names (rules-v1 §5).
	Tag string
	// Form: FormSRS, FormText or FormEntries.
	Form string
	// Kind: KindInsideOnly, KindBlocked, KindAds, KindCountry or KindCDN. "No set, nftables rule or client rule is
	// built from kind: cdn files; only the relay's check of its own resolution reads them."
	Kind string
	// Country: "ISO 3166-1 alpha-2, lower case; absent: the set is bound to no country. Never present for kind: cdn".
	Country string
	// License: "SPDX id of the file's data".
	License string
	// SHA256: "SHA-256 of the file, 64 lower-case hex".
	SHA256 string
	// Size: "bytes".
	Size int64
	// SRSVersion: "integer, only with form: srs; sing-box rule-set format version (5). A client does not load a
	// file newer than its core" (MaxSRSVersion).
	SRSVersion uint64
}

// Find is the manifest's file of a tag in a form (FormSRS, FormText, FormEntries): "Набор ищется по имени, не по
// хешу. Клиент находит <tag>.srs в своём принятом манифесте и берёт оттуда и файл, и kind" (rules-v1 §5).
func (m *Manifest) Find(tag, form string) (File, bool) {
	if m == nil {
		return File{}, false
	}
	for _, f := range m.Files {
		if f.Tag == tag && f.Form == form {
			return f, true
		}
	}
	return File{}, false
}

// Timestamp is a verified timestamp.json (FORMAT.md §5): only VerifyTimestamp makes one. "It has no number of its
// own: freshness is ordered by the manifest's version, and of two verified signatures for one manifest the later
// signed wins."
type Timestamp struct {
	// Version: "manifest.version: that manifest's version".
	Version uint64
	// SHA256: "manifest.sha256: SHA-256 of the manifest's bytes, 64 lower-case hex".
	SHA256 string
	// Epoch is the timestamp's own "epoch": the epoch of the manifest it names, equal to the reader's (the format
	// decisions of 2026-12-05, e: a timestamp per epoch, on the branch timestamp-e<epoch>).
	Epoch uint64
	// Signed: "signing time, unix seconds"; at least 1.
	Signed int64
	// Expires: unix seconds; Signed + FreshnessSpan exactly, and at most 2^53.
	Expires int64
}

// Entry is one record of a <tag>.entries.json (FORMAT.md §6, "Records"): "an array of objects sorted by id, one per
// record of the set".
type Entry struct {
	// ID: "the record's file name without .yaml".
	ID string `json:"id"`
	// Name: "display name".
	Name string `json:"name"`
	// Android: "the packages; cert_sha256 lists the signing certificates' SHA-256 (the lineage after rotation),
	// sorted, non-empty".
	Android []AndroidApp `json:"android"`
	// CDN: "the CDN providers the record names; their ranges are cdn-<provider>.txt".
	CDN []string `json:"cdn"`
	// CIDR: "the record's subnets with its AS numbers expanded, canonical, collapsed".
	CIDR []string `json:"cidr"`
	// CNAME: "exact CNAME targets outside suffixes the record's names may point at; empty: none allowed".
	CNAME []string `json:"cname"`
	// Suffixes: "domain suffixes, as in the text form".
	Suffixes []string `json:"suffixes"`
	// Windows: "program file names (ExampleBank.exe); no signature check exists for them".
	Windows []string `json:"windows"`
}

// AndroidApp is a package of a record and the SHA-256 of the certificates it may be signed with: "the client tags an
// app only when its signing certificate matches entries.json" (FORMAT.md §6). The certificate gates routing too: a
// package joins a rule only when the installed package's signing certificate is one of these.
type AndroidApp struct {
	Package    string   `json:"package"`
	CertSHA256 []string `json:"cert_sha256"`
}

// Field is the subscription's optional rules field (rules-v1 §5), under the node's signature. The node record keeps
// the field's bytes as they came; ParseField reads them.
type Field struct {
	// V: "версия поля; внутри v = 1 появляются только новые необязательные поля. Неизвестную v клиент пропускает
	// целиком".
	V int `json:"v"`
	// Preset: "необязательно: подсказка пресета страны, код ru | cn | ir. Только предложение"; an unknown code is
	// read as none.
	Preset string `json:"preset,omitempty"`
	// Timestamp: "текущий у ноды timestamp.json: его signed и пути к файлу и подписи". Nil while the node's mirror
	// is off or has accepted nothing: the field then comes with the preset alone.
	Timestamp *FieldTimestamp `json:"timestamp,omitempty"`
	// Manifest: "принятый манифест: version, sha256, пути".
	Manifest *FieldManifest `json:"manifest,omitempty"`
	// Sets: "наборы, которые нода отдаёт: tag, sha256, size, path. Только формы srs".
	Sets []FieldSet `json:"sets,omitempty"`
	// Enforce: "правила администратора (§6), по порядку".
	Enforce []EnforceRule `json:"enforce,omitempty"`
}

// FieldTimestamp is where the node serves its current timestamp.json.
type FieldTimestamp struct {
	Signed int64  `json:"signed"`
	Path   string `json:"path"`
	Sig    string `json:"sig"`
}

// FieldManifest is where the node serves the manifest it accepted. Its version and hash are the node's word: the
// client verifies the bytes it gets (VerifyManifest). The signatures are at Path + ".<key ID>.minisig", one per lists
// key (ManifestSignatureNames); a 404 says that key did not sign this version. Sig, a signature the node verified,
// need not be read.
type FieldManifest struct {
	Version uint64 `json:"version"`
	SHA256  string `json:"sha256"`
	Path    string `json:"path"`
	Sig     string `json:"sig"`
}

// FieldSet is a set the node serves. "Файл с хешем, который есть в манифесте клиента, берётся с ноды; другой — с
// GitHub или из своей копии" (rules-v1 §5). A set that is not Own and is not in the client's manifest is never
// applied by the node's file: its rules show «set not found».
type FieldSet struct {
	// Tag: a manifest file's name without its extension, or a node's own set's tag with the prefix "own:".
	Tag    string `json:"tag"`
	SHA256 string `json:"sha256"`
	// Size: a file is exactly this many bytes.
	Size int64  `json:"size"`
	Path string `json:"path"`
	// Own: "true — свой набор ноды, его нет в манифесте". Its tag is own:[a-z0-9][a-z0-9-]{0,31}; another is
	// dropped with a warning. Signed by the node's signature only, and never the set of a relay rule. An own set is
	// text, not a rule-set: the lists' strict text form (FORMAT.md §6: suffix: and cidr: lines, sorted, LF), served
	// as /rules/v1/<sha256>.txt, from which the client builds the rule itself: no opaque binary from a node reaches
	// the core (the format decisions of 2026-12-05, h).
	Own bool `json:"own,omitempty"`
}

// OwnPrefix starts the tag of a node's own set (rules-v1 §5, "own:office").
const OwnPrefix = "own:"

// The limits of a node's own sets (the format decisions of 2026-12-05, h): "at most 16 own sets; each ≤ 256 KiB and
// ≤ 10 000 lines; 1 MiB in all".
const (
	MaxOwnSets      = 16
	MaxOwnSetSize   = 256 << 10
	MaxOwnSetLines  = 10000
	MaxOwnSetsTotal = 1 << 20
)

// EnforceRule is one of the administrator's rules (rules-v1 §6): above the user's rules, in the array's order.
type EnforceRule struct {
	// Set: "тег набора: имя файла манифеста без расширения или тег своего набора ноды".
	Set string `json:"set"`
	// Action: ActionBlock, ActionNode, ActionRelay or ActionDirect; "Неизвестное действие клиент пропускает (правило
	// целиком)".
	Action string `json:"action"`
	// Relay: "только у relay: id из relays[]".
	Relay string `json:"relay,omitempty"`
	// Fallback: "только у relay: none (по умолчанию) | node"; "Другое значение — клиент читает как none".
	Fallback string `json:"fallback,omitempty"`
	// Adaptive: "только у relay: true — адаптивный режим (§6.2); по умолчанию false, приложение целиком".
	Adaptive bool `json:"adaptive,omitempty"`
}

// The actions of an enforce rule (rules-v1 §5) and a relay rule's fallbacks (§6.2).
const (
	ActionBlock  = "block"
	ActionNode   = "node"
	ActionRelay  = "relay"
	ActionDirect = "direct"

	FallbackNone = "none"
	FallbackNode = "node"
)

// Warning is something of the field the client did not take as written, for the user to see: a rule dropped, a set
// dropped. Code is one of the plan rules' reasons (ReasonCDN and the others) or a parser's own; Set is the tag it is
// about.
type Warning struct {
	Code   string `json:"code"`
	Set    string `json:"set"`
	Detail string `json:"detail"`
}

// RelayInfo is what a rule with the action relay needs to know of a relay of the node's relays[]: "Только на набор
// с kind: inside-only из манифеста под ключом списков, той же страны, что relay" (rules-v1 §6.2). Country is lower
// case; empty when the node does not say.
type RelayInfo struct {
	ID      string `json:"id"`
	Country string `json:"country"`
}

// Have is what the store holds for a node, as Resolve needs it: the sets whose files are on disk and checked, by tag
// (a manifest set's tag or a node's own "own:<name>"). A manifest set is here only with the files of the manifest
// in use: all files of a version switch together.
type Have struct {
	Sets map[string]HaveSet
}

// HaveSet is a set ready for the core: a file whose size and SHA-256 were checked (CheckFile) and which the core
// reads (Open's checkSRS); for a node's own set, the rule-set the client built from its text.
type HaveSet struct {
	// Path is the stable absolute path of the file the core reads (sets/<tag>.srs; under own/<node_id>/ for an own
	// set).
	Path string
	// Kinds is what the rule-set holds, in the bits of libcore/ruleset: 1 domains, 2 IP CIDRs.
	Kinds int
	// Packages is the Android packages of the set's records (<tag>.entries.json) that passed the certificate check
	// on this device: installed, and signed with a certificate the record lists. Sorted; none for an own set, and
	// none on a desktop (no check exists for program names). Who fills Have does the check; Resolve and the
	// generators take the packages as given.
	Packages []string
}

// Plan is what a node's administrator rules come to on this device: the config generators (Kotlin ConfigBuilder and
// Go nikoconf) turn it into route and DNS rules above the user's, in the order of Rules, and read only Do, Tag, Path,
// Kinds and Packages of a rule, and of a relay's Relay, Adaptive and Inside. The rest is for the user to see. The zero Plan is "no rules": the generators then
// write what they write without rules-v1.
type Plan struct {
	// V is SchemaVersion.
	V int `json:"v"`
	// Node is the node's id.
	Node string `json:"node"`
	// Manifest is the version of the manifest the sets were found in; 0 with none.
	Manifest uint64 `json:"manifest"`
	// Rules follow the field's enforce, in its order; a rule is never left out silently: a dropped one stays, with
	// its State and Reason, for the locked row that shows it.
	Rules []PlanRule `json:"rules"`
}

// PlanRule is one enforce rule and what the client does about it.
type PlanRule struct {
	// Set, Action, Relay, Fallback, Adaptive are the rule as the subscription has it (EnforceRule); Fallback as
	// read: FallbackNone for anything but FallbackNode.
	Set      string `json:"set"`
	Action   string `json:"action"`
	Relay    string `json:"relay"`
	Fallback string `json:"fallback"`
	Adaptive bool   `json:"adaptive"`
	// State: StateOK, StateNotFound, StateWaiting or StateDropped.
	State string `json:"state"`
	// Reason says why the state is not StateOK; empty when there is nothing to say.
	Reason string `json:"reason"`
	// Do is what the generators write for the set: DoReject, DoProxy, DoDirect or DoNone (no rule).
	Do string `json:"do"`
	// Tag is the rule-set's tag in the config ("rules:ru-inside-only"); no ":" goes into a file name.
	Tag string `json:"tag"`
	// Path is the rule-set file's absolute path; empty when the set is not on disk.
	Path string `json:"path"`
	// Kinds is what the rule-set holds, in the bits of libcore/ruleset (1 domains, 2 IP CIDRs).
	Kinds int `json:"kinds"`
	// Packages is the Android packages of the set's records that passed the certificate check on this device
	// (HaveSet.Packages), sorted; an empty array, never null.
	Packages []string `json:"packages"`
	// Inside: the manifest has the set as inside-only, in whatever state the rule is. What such a set names never goes
	// abroad by the adaptive mode of another rule (relay-entry-v1 §14).
	Inside bool `json:"inside,omitempty"`
	// SetKind, SetCountry and SetNames name the set for a person, in Status alone (a Plan for a config has none):
	// the kind and country of its files in the manifest in use, and for an app's set (a tag with a dot,
	// "ru.gosuslugi") the display names of its records. Empty where not known: the screen shows the tag.
	SetKind    string   `json:"set_kind,omitempty"`
	SetCountry string   `json:"set_country,omitempty"`
	SetNames   []string `json:"set_names,omitempty"`
	// Own is what a node's own set holds, in Status alone: its names and subnets, and the share of the address
	// space they cover (rules-v1 §7.1, the format decisions h), so that a set of 0.0.0.0/0 does not read as one of
	// three lines. None for a set of the lists, or an own set not built on this device.
	Own *OwnCoverage `json:"own,omitempty"`
}

// OwnCoverage is a node's own set's size: its suffix: and cidr: lines, and the space its subnets cover, IPv4 in
// addresses (of 2^32) and IPv6 in /64 blocks (of 2^64, saturating at the uint64 maximum).
type OwnCoverage struct {
	Names   int    `json:"names"`
	Subnets int    `json:"subnets"`
	IPv4    uint64 `json:"ipv4"`
	IPv6    uint64 `json:"ipv6_64"`
}

// The states of a plan rule.
const (
	// StateOK: the set is on disk and the rule applies as written.
	StateOK = "ok"
	// StateNotFound: the set is not in the client's manifest (and is not a node's own): the rule matches nothing and
	// is shown as «set not found». No rule is built from it, a relay rule's fallback neither: a tag missing from
	// the accepted manifest was removed or renamed by the lists' maintainers, and a node's file never stands in
	// for it (the spec's owner, 2026-12-05).
	StateNotFound = "not-found"
	// StateWaiting: the set is in the manifest and its file is not on disk yet («downloading»), or the rule waits
	// for earlier ones' files. The rule matches nothing until the file is fetched.
	StateWaiting = "waiting"
	// StateDropped: the client does not apply the rule and warns (Reason says why).
	StateDropped = "dropped"
)

// The reasons of a plan rule.
const (
	// ReasonCDN: "Правило на набор kind: cdn недопустимо, с любым действием" (rules-v1 §6.1).
	ReasonCDN = "cdn"
	// ReasonRelayNotInsideOnly, ReasonRelayOwn, ReasonRelayOtherCountry: "клиент правило relay на другой набор (на
	// blocked, на свой набор ноды, на набор другой страны) отбрасывает и показывает предупреждение" (rules-v1 §6.2).
	ReasonRelayNotInsideOnly = "relay-not-inside-only"
	ReasonRelayOwn           = "relay-own"
	ReasonRelayOtherCountry  = "relay-other-country"
	// ReasonOwnTag: a node's own set whose tag has no "own:" prefix or names a manifest set (rules-v1 §5).
	ReasonOwnTag = "own-tag"
	// ReasonDirectWaits: a direct rule waits until the sets of the non-direct rules before it are on disk: without
	// them what those rules keep in the tunnel would leave beside it.
	ReasonDirectWaits = "direct-waits"
	// ReasonUnknownAction: "Неизвестное действие клиент пропускает (правило целиком)" (rules-v1 §6.1).
	ReasonUnknownAction = "unknown-action"
)

// What the generators write for a plan rule.
const (
	DoReject = "reject"
	DoProxy  = "proxy"
	DoDirect = "direct"
	DoNone   = "none"
)

// Status is the lists' state for a person to read: the Android screen, nikoctl rules, the desktop window.
type Status struct {
	// Active is the constant Active.
	Active bool `json:"active"`
	// Epoch is the build's epoch of the lists keys.
	Epoch uint64 `json:"epoch"`
	// Manifest is the manifest in use; its Version is 0 with none.
	Manifest StatusManifest `json:"manifest"`
	// Freshness is that manifest's own freshness (FORMAT.md §9 step 7).
	Freshness StatusFreshness `json:"freshness"`
	// Check is the check against GitHub (rules-v1 §7.3).
	Check StatusCheck `json:"check"`
	// Alarms is what the user must see; an empty array, never null.
	Alarms []Alarm `json:"alarms"`
	// Nodes is the plan of each node with a rules field, by node id; an empty object, never null.
	Nodes map[string]NodeStatus `json:"nodes"`
}

// StatusManifest is the manifest in use.
type StatusManifest struct {
	Version uint64 `json:"version"`
	// Issued is the manifest's build time, unix seconds; for display only.
	Issued int64 `json:"issued"`
	// Source: SourceNode, SourceGitHub or SourceSnapshot; empty with no manifest.
	Source string `json:"source"`
}

// Where the manifest in use came from.
const (
	SourceNode     = "node"
	SourceGitHub   = "github"
	SourceSnapshot = "snapshot" // the emergency snapshot of the build; it never moves the accepted version
)

// StatusFreshness is the freshness of the manifest in use, from its own timestamp signatures only: "a confirmed
// signature of an older manifest never extends a newer one's freshness; of one manifest's confirmed signatures the
// later counts" (FORMAT.md §9 step 7).
type StatusFreshness struct {
	// State: FreshnessConfirmed, FreshnessUnconfirmed or FreshnessExpired.
	State string `json:"state"`
	// Signed and Expires are the counted signature's, unix seconds; 0 while none is confirmed.
	Signed  int64 `json:"signed"`
	Expires int64 `json:"expires"`
	// Reference: there is a reference time, GitHub's Date read since the device's restart and carried on by the
	// boot clock. Without one (after a restart, until the next check against GitHub) nothing new is confirmed, and
	// a confirmed signature's term is held against the later of the device's clock and the last Date ever read:
	// for the screen, «not checked since restart».
	Reference bool `json:"reference"`
}

// The states of freshness.
const (
	// FreshnessConfirmed: a signature of this manifest was held against a reference time, is not more than 2 days
	// ahead of it, and has not expired by it.
	FreshnessConfirmed = "confirmed"
	// FreshnessUnconfirmed: no signature of this manifest is confirmed (none yet, or only pending ones: there is no
	// reference time since the boot).
	FreshnessUnconfirmed = "unconfirmed"
	// FreshnessExpired: the counted signature's expires has passed by the reference time; with no reference, by the
	// later of the device's clock and the last Date ever read.
	FreshnessExpired = "expired"
)

// StatusCheck is the client's own check against GitHub: "Раз в 7 дней, без часов" (rules-v1 §7.3).
type StatusCheck struct {
	// LastOK and LastTry are unix seconds, 0 for never.
	LastOK  int64 `json:"last_ok"`
	LastTry int64 `json:"last_try"`
	// Failures is the failures in a row; the answers 403 and 429 of GitHub's limits do not count (rules-v1 §7.3).
	Failures int `json:"failures"`
}

// Alarm is one thing the user must see. Node is the node's id when the alarm is about a node, Detail a line for the
// log and nikoctl (versions, a file's name), not a text for the screen.
type Alarm struct {
	Code   string `json:"code"`
	Node   string `json:"node"`
	Detail string `json:"detail"`
}

// The alarms.
const (
	// AlarmNodeServesOldLists: GitHub has a newer manifest than the node serves (rules-v1 §7.3).
	AlarmNodeServesOldLists = "node-serves-old-lists"
	// AlarmCouldNotVerify: two failed checks in a row, or 14 days without a good one (rules-v1 §7.3).
	AlarmCouldNotVerify = "could-not-verify"
	// AlarmListsCI: a release tag newer than what timestamp.json names, or a false tag (FORMAT.md §1, §9).
	AlarmListsCI = "lists-ci"
	// AlarmExpired: the lists' freshness has expired by GitHub's Date.
	AlarmExpired = "expired"
	// AlarmSnapshotInUse: the build's emergency snapshot is in use.
	AlarmSnapshotInUse = "snapshot-in-use"
	// AlarmManifestRefused: a manifest was refused (the accepted version with another hash among the reasons).
	AlarmManifestRefused = "manifest-refused"
	// AlarmFileRefused: a file's size or SHA-256 is not the manifest's; the former file stays.
	AlarmFileRefused = "file-refused"
)

// NodeStatus is one node's part of the status: its preset hint and its plan's rules.
type NodeStatus struct {
	// Preset is the field's preset hint, empty with none.
	Preset string `json:"preset"`
	// Rules is the node's plan rules; an empty array, never null.
	Rules []PlanRule `json:"rules"`
}

// Clock is the time the freshness check reads. A fake one drives the tests.
type Clock interface {
	// Wall is the device's clock: a hint only, never what confirms a signature.
	Wall() time.Time
	// Boot is the time since the device's boot, counted through sleep, and what tells one boot from another (Android:
	// Settings.Global.BOOT_COUNT, Linux: /proc/sys/kernel/random/boot_id). "Перезагрузку узнают по сохранённому
	// идентификатору загрузки, а не по тому, что монотонные часы пошли назад" (rules-v1 §3.5 step 7). ok is false when
	// either could not be read: the reader then takes it that a reboot has happened.
	Boot() (id string, elapsed time.Duration, ok bool)
}

// Source is where the files of the lists come from: a node's subscription port (/rules/v1/…), GitHub through the
// tunnel. Get writes the file at path to the file out, reading no more than max bytes and refusing what is longer,
// and answers the response's Date (the zero time when it has none). A file the source says it does not have (its 404)
// is ErrNotHeld, and nothing else is: a request that failed says nothing of the file. What it brings is only bytes: the
// caller checks them.
type Source interface {
	Get(ctx context.Context, path string, max int64, out string) (date time.Time, err error)
}
