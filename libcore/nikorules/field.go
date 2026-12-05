package nikorules

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The bounds of the subscription's rules field. rules-v1 §5 names none, so these are the client's own: wide enough
// for a field that names every set of a manifest, narrow enough that a node cannot make the client hold or build
// without end.
const (
	// MaxFieldSize is the field's text in bytes: what the node record keeps of it at most (nikoray.MaxRules, the
	// app's RaySubscription.MAX_RULES). A longer one is not read at all.
	MaxFieldSize = 256 << 10
	// MaxFieldSets and MaxFieldRules: the elements of sets[] and of enforce[] that are read; the rest are left out
	// with a warning. The rules are read from the top, so the ones left out are the last, the weakest.
	MaxFieldSets  = 512
	MaxFieldRules = 512
	// MaxFieldPath is a path's length in bytes.
	MaxFieldPath = 256
	// maxFieldTag is a lists' tag's length in bytes: the lists' builder writes none above 64, a reader takes up to
	// 128. A longer one names no set: its sets[] element is left out and a rule on it is dropped (ReasonSetName).
	// maxFieldWord is an action's and a relay id's.
	maxFieldTag  = 128
	maxFieldWord = 64
)

// maxOwnName is the length of a node's own set's name, after "own:". The own sets' other bounds are MaxOwnSets,
// MaxOwnSetSize and MaxOwnSetsTotal: an own set is the node's word alone, under no lists key, so it is kept small. A
// set over MaxOwnSetSize is left out; with more sets than MaxOwnSets, or more bytes in all than MaxOwnSetsTotal,
// every own set is: which ones the administrator meant to keep is not the client's to guess. The lines
// (MaxOwnSetLines) are counted by whoever reads the file.
const maxOwnName = 32

// FieldPathPrefix starts every path the field may name: the node serves the lists at /rules/v1/ of its subscription
// port (rules-v1 §4.3), and the client asks it for nothing else on the field's word.
const FieldPathPrefix = "/rules/v1/"

// The parser's own warnings (Warning.Code), beside the plan rules' reasons (ReasonOwnTag is one a set gets here).
const (
	// WarnFieldTooLarge: the field is over MaxFieldSize and was not read.
	WarnFieldTooLarge = "field-too-large"
	// WarnFieldMalformed: the field is not a JSON object and was not read.
	WarnFieldMalformed = "field-malformed"
	// WarnFieldVersion: "Неизвестную v клиент пропускает целиком" (rules-v1 §5): v is not the integer 1.
	WarnFieldVersion = "field-version"
	// WarnTimestamp and WarnManifest: the reference to the node's timestamp.json or manifest was left out (a key
	// missing or mistyped, a path outside the grammar).
	WarnTimestamp = "bad-timestamp"
	WarnManifest  = "bad-manifest"
	// WarnSet: an element of sets[] was left out; WarnDuplicateSet: its tag was there already (the first one stays).
	WarnSet          = "bad-set"
	WarnDuplicateSet = "duplicate-set"
	// WarnRule: an element of enforce[] does not read as a rule (not an object, no set, no action, a relay rule
	// without its relay). The rule stays in its place with what of it reads: Resolve does not apply it, or, for the
	// relay, lets it fall back.
	WarnRule = "bad-rule"
	// WarnTooMany: sets[] or enforce[] is longer than MaxFieldSets or MaxFieldRules; the rest was left out.
	WarnTooMany = "too-many"
	// WarnOwnLimit: an own set over MaxOwnSetSize was left out (Set names it), or every own set was: there are more
	// than MaxOwnSets of them, or they are over MaxOwnSetsTotal in all.
	WarnOwnLimit = "own-limit"
)

// The presets a field may hint at: "подсказка пресета страны, код ru | cn | ir" (rules-v1 §5).
var fieldPresets = map[string]bool{"ru": true, "cn": true, "ir": true}

// ParseField reads the subscription's rules field (rules-v1 §5) from its bytes as the node record keeps them, and
// says what of it was not taken as written. It answers nil for no field and for a field of an unknown v ("Неизвестную
// v клиент пропускает целиком"), for one over MaxFieldSize and for one that is not a JSON object.
//
// What it holds the field to, the node's word being under the node's signature and nothing more:
//   - a member's name is read in its own letters, and unknown members are passed over at every level;
//   - an integer is a plain decimal one (no sign, fraction or exponent, no leading zero) up to 2^53, read digit by
//     digit: 1.0 is not 1;
//   - a path starts with FieldPathPrefix and goes on in letters, digits, ".", "_", "-" and "/" alone, without "..",
//     "//" or a "/" at its end, MaxFieldPath bytes at most: no scheme, no host, no query, no escape. An element with
//     another path is left out with a warning;
//   - a set's tag is a manifest tag (FORMAT.md §6) of 128 bytes at most or, with own: true and only then,
//     own:[a-z0-9][a-z0-9-]{0,31};
//     a SHA-256 is 64 lower-case hex digits; a size is 1 … MaxFileSize;
//   - a node's own set is text the client builds its rule-set from: its size is 0 … MaxOwnSetSize (an empty one is a
//     set, whose rule matches nothing), its path exactly /rules/v1/<its sha256>.txt, and the own sets are MaxOwnSets
//     and MaxOwnSetsTotal at most, or none of them is taken;
//   - preset is ru, cn or ir, anything else none ("Незнакомый код клиент пропускает");
//   - a rule keeps an action this client does not know (Resolve drops it, for the user to see); relay, fallback and
//     adaptive are read for the action relay alone, fallback as none unless it is the string "node" ("Другое значение
//     — клиент читает как none", rules-v1 §6.2), adaptive as false unless it is true;
//   - every element of enforce[] up to MaxFieldRules becomes a rule, in its place, one that does not read too (with
//     an empty action, or a set that is no tag): it is shown, and the rules after it keep their order to it.
//
// The manifest's signatures are not the field's to name: the node serves one per lists key at
// <manifest.path>.<KEYID>.minisig (KEYID as FORMAT.md §2), and whoever fetches the manifest derives those paths from
// Path for the key IDs it trusts (the spec's owner, 2026-12-05: "the client derives <manifest.path>.<KEYID>.minisig
// and need not read the subscription's manifest.sig"). The reference's sig is "один путь, подпись, которую нода
// проверила, в форме по ключу" (rules-v1 §5): it is taken in that form alone, this manifest's path with a key ID
// and .minisig. The plain <manifest.path>.minisig is a name no reader looks for and a node does not serve: a sig
// written so, or in any other way, is not taken, with a warning. The reference stands without it, and with none:
// nothing is fetched by sig.
func ParseField(rules []byte) (*Field, []Warning) {
	rules = bytes.TrimSpace(rules)
	if len(rules) == 0 || string(rules) == "null" {
		return nil, nil
	}
	if len(rules) > MaxFieldSize {
		return nil, []Warning{{Code: WarnFieldTooLarge, Detail: strconv.Itoa(len(rules)) + " bytes"}}
	}
	o, ok := fieldObject(rules)
	if !ok {
		return nil, []Warning{{Code: WarnFieldMalformed, Detail: "not a JSON object"}}
	}
	if v, ok := fieldInteger(o["v"]); !ok || v != SchemaVersion {
		return nil, []Warning{{Code: WarnFieldVersion, Detail: "v is not " + strconv.Itoa(SchemaVersion)}}
	}
	p := fieldParser{}
	f := &Field{V: SchemaVersion}
	if preset, ok := fieldString(o["preset"]); ok && fieldPresets[preset] {
		f.Preset = preset
	}
	if raw, ok := o["timestamp"]; ok {
		f.Timestamp = p.timestamp(raw)
	}
	if raw, ok := o["manifest"]; ok {
		f.Manifest = p.manifest(raw)
	}
	if raw, ok := o["sets"]; ok {
		f.Sets = p.sets(raw)
	}
	if raw, ok := o["enforce"]; ok {
		f.Enforce = p.enforce(raw)
	}
	return f, p.warnings
}

type fieldParser struct{ warnings []Warning }

func (p *fieldParser) warn(code, set, detail string) {
	p.warnings = append(p.warnings, Warning{Code: code, Set: set, Detail: detail})
}

func (p *fieldParser) timestamp(raw json.RawMessage) *FieldTimestamp {
	o, ok := fieldObject(raw)
	if !ok {
		p.warn(WarnTimestamp, "", "timestamp: not an object")
		return nil
	}
	signed, ok := fieldInteger(o["signed"])
	if !ok || signed == 0 {
		p.warn(WarnTimestamp, "", "timestamp: signed")
		return nil
	}
	path, ok := fieldString(o["path"])
	if !ok || !fieldPath(path) {
		p.warn(WarnTimestamp, "", "timestamp: path")
		return nil
	}
	sig, ok := fieldString(o["sig"])
	if !ok || !fieldPath(sig) {
		p.warn(WarnTimestamp, "", "timestamp: sig")
		return nil
	}
	return &FieldTimestamp{Signed: int64(signed), Path: path, Sig: sig}
}

func (p *fieldParser) manifest(raw json.RawMessage) *FieldManifest {
	o, ok := fieldObject(raw)
	if !ok {
		p.warn(WarnManifest, "", "manifest: not an object")
		return nil
	}
	version, ok := fieldInteger(o["version"])
	if !ok || version == 0 {
		p.warn(WarnManifest, "", "manifest: version")
		return nil
	}
	sha, ok := fieldString(o["sha256"])
	if !ok || !fieldSHA256(sha) {
		p.warn(WarnManifest, "", "manifest: sha256")
		return nil
	}
	path, ok := fieldString(o["path"])
	if !ok || !fieldPath(path) {
		p.warn(WarnManifest, "", "manifest: path")
		return nil
	}
	// sig: in the per-key form of this path or not taken; nothing depends on it, so the reference stands either way
	sig := ""
	if raw, there := o["sig"]; there {
		if text, ok := fieldString(raw); ok && fieldManifestSig(path, text) {
			sig = text
		} else {
			p.warn(WarnManifest, "", "manifest: sig is not <path>.<KEYID>.minisig, not taken")
		}
	}
	return &FieldManifest{Version: version, SHA256: sha, Path: path, Sig: sig}
}

// fieldManifestSig: sig is the manifest's signature under one lists key as a node serves it: the manifest's own path,
// the key's ID in 16 upper-case hex digits (FORMAT.md §2) and ".minisig".
func fieldManifestSig(path, sig string) bool {
	id, ok := strings.CutPrefix(sig, path+".")
	if !ok || !fieldPath(sig) {
		return false
	}
	if id, ok = strings.CutSuffix(id, ".minisig"); !ok || len(id) != 16 {
		return false
	}
	for _, c := range []byte(id) {
		if (c < '0' || c > '9') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

func (p *fieldParser) sets(raw json.RawMessage) []FieldSet {
	list, ok := fieldArray(raw)
	if !ok {
		p.warn(WarnSet, "", "sets: not an array")
		return nil
	}
	if len(list) > MaxFieldSets {
		p.warn(WarnTooMany, "", "sets: "+strconv.Itoa(len(list))+", the first "+strconv.Itoa(MaxFieldSets)+" read")
		list = list[:MaxFieldSets]
	}
	var sets []FieldSet
	seen := map[string]bool{}
	for i, raw := range list {
		at := "sets[" + strconv.Itoa(i) + "]: "
		set, code, bad := fieldSet(raw)
		if code != "" {
			p.warn(code, set.Tag, at+bad)
			continue
		}
		if seen[set.Tag] {
			p.warn(WarnDuplicateSet, set.Tag, at+"the tag is there already")
			continue
		}
		seen[set.Tag] = true
		sets = append(sets, set)
	}
	// the own sets together: over either bound, none of them
	count, total := 0, int64(0)
	for _, set := range sets {
		if set.Own {
			count++
			total += set.Size
		}
	}
	if count > MaxOwnSets || total > MaxOwnSetsTotal {
		p.warn(WarnOwnLimit, "", "sets: "+strconv.Itoa(count)+" own sets of "+strconv.FormatInt(total, 10)+
			" bytes in all, at most "+strconv.Itoa(MaxOwnSets)+" and "+strconv.Itoa(MaxOwnSetsTotal)+": none is taken")
		sets = slices.DeleteFunc(sets, func(set FieldSet) bool { return set.Own })
	}
	return sets
}

// fieldSet is one element of sets[]; with a code, the warning it is left out with, what of it is wrong, and its tag
// when that much of it reads.
func fieldSet(raw json.RawMessage) (set FieldSet, code, bad string) {
	o, ok := fieldObject(raw)
	if !ok {
		return set, WarnSet, "not an object"
	}
	tag, ok := fieldString(o["tag"])
	if !ok {
		return set, WarnSet, "tag"
	}
	own := false
	if raw, ok := o["own"]; ok {
		if own, ok = fieldBool(raw); !ok {
			return set, WarnSet, "own"
		}
	}
	if !fieldSetTag(tag) {
		return set, WarnSet, "tag"
	}
	set.Tag = tag
	// "Тег без приставки … rayctl rules own add не принимает, а клиент такой набор отбрасывает с предупреждением"
	// (rules-v1 §5); the prefix without own: true is the same mismatch from the other side.
	if own != strings.HasPrefix(tag, OwnPrefix) {
		return set, ReasonOwnTag, "own and the tag's prefix disagree"
	}
	sha, ok := fieldString(o["sha256"])
	if !ok || !fieldSHA256(sha) {
		return set, WarnSet, "sha256"
	}
	size, ok := fieldInteger(o["size"])
	// a node's own set may be empty, a file of no bytes: its rule matches nothing; a rule-set of the lists is never
	// of no bytes
	if !ok || size == 0 && !own || size > MaxFileSize {
		return set, WarnSet, "size"
	}
	if own && size > MaxOwnSetSize {
		return set, WarnOwnLimit, "size: over " + strconv.Itoa(MaxOwnSetSize) + " bytes"
	}
	path, ok := fieldString(o["path"])
	if !ok || !fieldPath(path) {
		return set, WarnSet, "path"
	}
	// a node's own set is text, the lists' strict text form, and the client builds the rule-set itself: its item
	// is {"tag":"own:…","own":true,"sha256":"…","size":N,"path":"/rules/v1/<sha256>.txt"}, the path exactly that
	// of its own sha256 (the spec's owner, 2026-12-05)
	if own && path != FieldPathPrefix+sha+".txt" {
		return set, WarnSet, "path: not /rules/v1/<sha256>.txt of its own sha256"
	}
	return FieldSet{Tag: tag, SHA256: sha, Size: int64(size), Path: path, Own: own}, "", ""
}

func (p *fieldParser) enforce(raw json.RawMessage) []EnforceRule {
	list, ok := fieldArray(raw)
	if !ok {
		p.warn(WarnRule, "", "enforce: not an array")
		return nil
	}
	if len(list) > MaxFieldRules {
		p.warn(WarnTooMany, "", "enforce: "+strconv.Itoa(len(list))+", the first "+strconv.Itoa(MaxFieldRules)+" read")
		list = list[:MaxFieldRules]
	}
	var rules []EnforceRule
	for i, raw := range list {
		at := "enforce[" + strconv.Itoa(i) + "]: "
		// An element that does not read stays in its place, as a rule with what of it reads: a set that is not a
		// set's name (a tag over 128 bytes too) is one whose rule is dropped, an action it cannot read is one it
		// does not know. Left out, the rule would not be shown, and a direct rule below it would no longer wait
		// for it (rules-v1 §6.1).
		o, ok := fieldObject(raw)
		if !ok {
			p.warn(WarnRule, "", at+"not an object")
			rules = append(rules, EnforceRule{})
			continue
		}
		set, ok := fieldString(o["set"])
		if !ok || !fieldSetTag(set) {
			if !fieldShown(set) {
				set = ""
			}
			p.warn(WarnRule, set, at+"set")
		}
		action, ok := fieldString(o["action"])
		if !ok || !fieldWord(action) {
			action = ""
			p.warn(WarnRule, set, at+"action")
		}
		rule := EnforceRule{Set: set, Action: action}
		if action == ActionRelay {
			// a relay rule without a relay to name stays: left out, its traffic would go by the user's rules, "то
			// есть, может быть, за границу" (rules-v1 §6.2); kept, it falls back
			if relay, ok := fieldString(o["relay"]); ok && fieldRelay(relay) {
				rule.Relay = relay
			} else {
				p.warn(WarnRule, set, at+"relay")
			}
			rule.Fallback = FallbackNone
			if fallback, ok := fieldString(o["fallback"]); ok && fallback == FallbackNode {
				rule.Fallback = FallbackNode
			}
			rule.Adaptive, _ = fieldBool(o["adaptive"])
		}
		rules = append(rules, rule)
	}
	return rules
}

// The values of the field's JSON, each read as its own type and nothing near it: no number from a string, no string
// from a number.

func fieldObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return nil, false
	}
	var o map[string]json.RawMessage
	if json.Unmarshal(raw, &o) != nil {
		return nil, false
	}
	return o, true
}

func fieldArray(raw json.RawMessage) ([]json.RawMessage, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return nil, false
	}
	var a []json.RawMessage
	if json.Unmarshal(raw, &a) != nil {
		return nil, false
	}
	return a, true
}

func fieldString(raw json.RawMessage) (string, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

func fieldBool(raw json.RawMessage) (value, ok bool) {
	switch string(bytes.TrimSpace(raw)) {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// fieldInteger is a plain decimal integer up to 2^53 (MaxVersion), by its digits: no sign, no fraction, no exponent,
// no leading zero, and never through a float.
func fieldInteger(raw json.RawMessage) (uint64, bool) {
	text := string(bytes.TrimSpace(raw))
	if text == "" || len(text) > 16 || text[0] == '0' && len(text) > 1 {
		return 0, false
	}
	for _, c := range []byte(text) {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(text, 10, 64)
	if err != nil || n > MaxVersion {
		return 0, false
	}
	return n, true
}

// fieldPath: a path of the node's /rules/v1/, in the letters such a path has. Nothing that could name another host,
// another scheme or a query can be written in them, and nothing that climbs out of the prefix; a segment that is
// one dot names no file either.
func fieldPath(path string) bool {
	if len(path) <= len(FieldPathPrefix) || len(path) > MaxFieldPath || !strings.HasPrefix(path, FieldPathPrefix) ||
		strings.HasSuffix(path, "/") || strings.Contains(path, "..") || strings.Contains(path, "//") ||
		strings.Contains(path, "/./") || strings.HasSuffix(path, "/.") {
		return false
	}
	for _, c := range []byte(path) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-', c == '/':
		default:
			return false
		}
	}
	return true
}

// fieldTag: "A tag is [a-z0-9-] with dots inside, never ending in .entries, .srs or .txt" (FORMAT.md §6): no dot at
// either end and no two in a row, so a tag plus a suffix is one file name and never a path.
func fieldTag(tag string) bool {
	if tag == "" || len(tag) > maxFieldTag || tag[0] == '.' || tag[len(tag)-1] == '.' ||
		strings.Contains(tag, "..") {
		return false
	}
	for _, c := range []byte(tag) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '.' {
			return false
		}
	}
	for _, suffix := range []string{".entries", ".srs", ".txt"} {
		if strings.HasSuffix(tag, suffix) {
			return false
		}
	}
	return true
}

// fieldOwnName: the name of a node's own set, after "own:": [a-z0-9][a-z0-9-]{0,31} (the spec's owner, 2026-12-05).
// It becomes a file's name in the store.
func fieldOwnName(name string) bool {
	if name == "" || len(name) > maxOwnName || name[0] == '-' {
		return false
	}
	for _, c := range []byte(name) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// fieldSetTag: what sets[].tag and enforce[].set may name: a tag of the lists, or a node's own set.
func fieldSetTag(tag string) bool {
	if name, own := strings.CutPrefix(tag, OwnPrefix); own {
		return fieldOwnName(name)
	}
	return fieldTag(tag)
}

// fieldShown: a rule's set that is no tag and is still shown as the node wrote it: a short word in the letters tags
// are written in, in either case. It names no set: Resolve drops the rule (ReasonSetName).
func fieldShown(set string) bool {
	if set == "" || len(set) > maxFieldTag {
		return false
	}
	for _, c := range []byte(set) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-', c == ':':
		default:
			return false
		}
	}
	return true
}

// fieldSHA256: "64 lower-case hex" (FORMAT.md §4).
func fieldSHA256(sha string) bool {
	if len(sha) != 64 {
		return false
	}
	for _, c := range []byte(sha) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// fieldWord: an action, known or not: a short word in the letters the known ones have, since an unknown one is shown.
func fieldWord(word string) bool {
	if word == "" || len(word) > maxFieldWord {
		return false
	}
	for _, c := range []byte(word) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// fieldRelay: a relay's id is its name, any text (relay-v1 §3: "имя relay байтами UTF-8"); here a short one that
// is shown as it is: valid UTF-8 without control or format characters.
func fieldRelay(id string) bool {
	if id == "" || len(id) > maxFieldWord || !utf8.ValidString(id) {
		return false
	}
	for _, r := range id {
		if r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}
