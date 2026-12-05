package nikorules

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"libcore/minisign"
)

// The decoders of manifest.json, timestamp.json and <tag>.entries.json (FORMAT.md §3–§6). Every reader of the same
// signed bytes (this one, the node's, a relay's) must read the same thing from them, and encoding/json alone is
// lenient where another reader is not: a difference between two parsers is how a signed file comes to mean two
// things. So the files are read by a small decoder of their own, which walks the tokens (encoding/json's scanner is
// used for the syntax and the tokens only, never to fill a struct) and refuses the whole file on any of these (the
// format decisions of 2026-12-05, c):
//
//   - bytes that are not UTF-8, a byte order mark, anything but white space after the top-level value;
//   - one name twice in one object, at every level and whatever the name;
//   - a key anywhere that is not [a-z][a-z0-9_]*, written as it is (an escape in a key is refused too): "Epoch" and
//     "EPOCH" are not "epoch", which encoding/json would take them for, and are not unknown keys either;
//   - a number anywhere that is not 0|[1-9][0-9]* (no sign, no fraction, no exponent) or is above 2^53; integers are
//     read as uint64 and never through float64: 9007199254740993 is not 9007199254740992;
//   - a key the tables of FORMAT.md name that is null or of another type than they give, or is missing and not
//     called optional.
//
// A key the tables do not name is ignored when its grammar holds, at every level ("Unknown keys are ignored, at every
// level"). Canonical form (FORMAT.md §3: the order of keys, no white space, sorted arrays) is not checked: "Readers
// never re-serialise to check anything: signatures and hashes are over the bytes as fetched. Canonical form is what
// makes a build reproducible, not what a reader verifies."

// maxDepth is how deep the values of a file may nest. The files of FORMAT.md nest five deep at most (a record's
// android[].cert_sha256[]); the rest is room for keys to come.
const maxDepth = 32

func malformed(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrFormat, fmt.Sprintf(format, args...))
}

// checkJSON holds raw to be UTF-8 and exactly one JSON value.
func checkJSON(raw []byte) error {
	if !utf8.Valid(raw) {
		return malformed("not UTF-8")
	}
	if !json.Valid(raw) {
		return malformed("not one JSON value")
	}
	return nil
}

// parseJSON is the value of raw: map[string]any, []any, string, json.Number, bool or nil.
func parseJSON(raw []byte) (any, error) {
	if err := checkJSON(raw); err != nil {
		return nil, err
	}
	return newReader(raw).value(0)
}

// reader walks the tokens of bytes checkJSON has passed: the syntax holds, so what is left to refuse is a name twice
// in an object, a key or a number outside its grammar, and too deep a nesting.
type reader struct {
	raw []byte
	dec *json.Decoder
}

func newReader(raw []byte) *reader {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return &reader{raw, dec}
}

// plainInteger is the value of a number's token when the token is 0|[1-9][0-9]* and at most 2^53.
func plainInteger(text string) (uint64, error) {
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return 0, malformed("the number %s is not a plain decimal integer", text)
		}
	}
	// JSON has no leading zeros; more than 16 digits is over 2^53 (9007199254740992) whatever they are
	value, err := strconv.ParseUint(text, 10, 64)
	if err != nil || len(text) > 16 || value > MaxVersion {
		return 0, malformed("the number %s is over 2^53", text)
	}
	return value, nil
}

// isKey says whether key is [a-z][a-z0-9_]*.
func isKey(key string) bool {
	if key == "" || key[0] < 'a' || key[0] > 'z' {
		return false
	}
	for i := 1; i < len(key); i++ {
		if c := key[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// key reads an object's next key: of the grammar, and written in the file as it is, between its quotes, with no
// escape standing for one of its letters.
func (r *reader) key() (string, error) {
	tok, err := r.dec.Token()
	if err != nil {
		return "", malformed("%v", err)
	}
	key, ok := tok.(string)
	if !ok {
		return "", malformed("a key that is not a string")
	}
	if !isKey(key) {
		return "", malformed("the key %q is not [a-z][a-z0-9_]*", key)
	}
	end := int(r.dec.InputOffset())
	if start := end - len(key) - 2; start < 0 || end > len(r.raw) || string(r.raw[start:end]) != `"`+key+`"` {
		return "", malformed("the key %q is written with an escape", key)
	}
	return key, nil
}

// value reads the next value: map[string]any, []any, string, uint64 (every number is a plain integer), bool or nil.
func (r *reader) value(depth int) (any, error) {
	dec := r.dec
	tok, err := dec.Token()
	if err != nil {
		return nil, malformed("%v", err)
	}
	if number, ok := tok.(json.Number); ok {
		return plainInteger(string(number))
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	if depth >= maxDepth {
		return nil, malformed("nested deeper than %d", maxDepth)
	}
	switch delim {
	case '{':
		out := map[string]any{}
		for dec.More() {
			key, err := r.key()
			if err != nil {
				return nil, err
			}
			if _, twice := out[key]; twice {
				return nil, malformed("the key %q twice in one object", key)
			}
			if out[key], err = r.value(depth + 1); err != nil {
				return nil, err
			}
		}
		if _, err := dec.Token(); err != nil {
			return nil, malformed("%v", err)
		}
		return out, nil
	case '[':
		out := []any{}
		for dec.More() {
			value, err := r.value(depth + 1)
			if err != nil {
				return nil, err
			}
			out = append(out, value)
		}
		if _, err := dec.Token(); err != nil {
			return nil, malformed("%v", err)
		}
		return out, nil
	}
	return nil, malformed("an unexpected %v", delim)
}

// object is a JSON object and what it is, for the errors.
type object struct {
	keys  map[string]any
	where string
}

func objectOf(value any, where string) (object, error) {
	keys, ok := value.(map[string]any)
	if !ok {
		return object{}, malformed("%s is not an object", where)
	}
	return object{keys, where}, nil
}

func (o object) has(key string) bool {
	_, ok := o.keys[key]
	return ok
}

// integer is the key's value when it is a number: the reader has held every number to be a plain decimal integer of
// at most 2^53.
func (o object) integer(key string) (uint64, error) {
	value, ok := o.keys[key].(uint64)
	if !ok {
		return 0, malformed("%s: %q is not an integer", o.where, key)
	}
	return value, nil
}

func (o object) text(key string) (string, error) {
	text, ok := o.keys[key].(string)
	if !ok {
		return "", malformed("%s: %q is not a string", o.where, key)
	}
	return text, nil
}

func (o object) list(key string) ([]any, error) {
	list, ok := o.keys[key].([]any)
	if !ok {
		return nil, malformed("%s: %q is not an array", o.where, key)
	}
	return list, nil
}

// texts is the key's value when it is an array of strings; empty, never nil.
func (o object) texts(key string) ([]string, error) {
	list, err := o.list(key)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(list))
	for _, item := range list {
		text, ok := item.(string)
		if !ok {
			return nil, malformed("%s: %q holds what is not a string", o.where, key)
		}
		out = append(out, text)
	}
	return out, nil
}

// schema holds the object's "v" to be 1: "schema version, 1. Another value: refuse" (FORMAT.md §4).
func (o object) schema() error {
	v, err := o.integer("v")
	if err != nil {
		return err
	}
	if v != SchemaVersion {
		return malformed("%s: v is %d, this reader knows %d", o.where, v, SchemaVersion)
	}
	return nil
}

// isSHA256 says whether text is a SHA-256 as the files write it: "64 lower-case hex".
func isSHA256(text string) bool {
	if len(text) != 2*sha256.Size {
		return false
	}
	for i := 0; i < len(text); i++ {
		if c := text[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// The suffix of a file's name in each form (FORMAT.md §6).
var formSuffix = map[string]string{
	FormSRS:     ".srs",
	FormText:    ".txt",
	FormEntries: ".entries.json",
}

// ValidTag says whether tag is a tag of FORMAT.md §6: "A tag is [a-z0-9-] with dots inside, never ending in
// .entries, .srs or .txt". Read as: one or more runs of [a-z0-9-], joined by single dots. A node's own set's tag
// ("own:office") is not one: the manifest has no such name.
func ValidTag(tag string) bool {
	if tag == "" {
		return false
	}
	for _, label := range strings.Split(tag, ".") {
		if label == "" {
			return false
		}
		for i := 0; i < len(label); i++ {
			if c := label[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	for _, end := range []string{".entries", ".srs", ".txt"} {
		if strings.HasSuffix(tag, end) {
			return false
		}
	}
	return true
}

// SplitName is the tag and the form of a file's name: "a file name is a tag plus exactly one of .srs, .txt,
// .entries.json" (FORMAT.md §6). Since a tag never ends in .entries, .srs or .txt, a name has one reading.
func SplitName(name string) (tag, form string, ok bool) {
	// .entries.json first: no other suffix ends in .json
	for _, form := range []string{FormEntries, FormSRS, FormText} {
		if tag, found := strings.CutSuffix(name, formSuffix[form]); found {
			return tag, form, ValidTag(tag)
		}
	}
	return "", "", false
}

// KeyID is a key's ID as minisign prints it and as a signature's file is named after it: "the key number read as a
// little-endian 64-bit integer and written in 16 upper-case hex digits (352369B3BF839B6E)" (FORMAT.md §2).
func KeyID(key minisign.PublicKey) string {
	return fmt.Sprintf("%016X", binary.LittleEndian.Uint64(key.ID[:]))
}

// ManifestSignatureNames is the signature files a reader with the trust t looks for, for a manifest at the name or
// path given: <manifest>.<key ID>.minisig of each lists key it trusts, and nothing else. On GitHub that is
// manifest.json.352369B3BF839B6E.minisig beside manifest.json; on a node, <the field's manifest.path>.<key
// ID>.minisig, where a 404 says that key did not sign this version. A reader "accepts the manifest if any one
// verifies" (FORMAT.md §2). The bare manifest.json.minisig is a copy for people; no reader looks for it (the format
// decisions of 2026-12-05, a).
func ManifestSignatureNames(t Trust, manifest string) []string {
	out := make([]string, 0, len(t.Keys))
	for _, key := range t.Keys {
		out = append(out, manifest+"."+KeyID(key)+".minisig")
	}
	return out
}

// publicKey is a key as a manifest's freshness_keys writes it: "base64("Ed" ‖ key number ‖ Ed25519 public key) (42
// bytes, 56 characters, starting RW)" (FORMAT.md §2), that line and nothing around it.
func publicKey(text string) (minisign.PublicKey, bool) {
	raw, err := base64.StdEncoding.Strict().DecodeString(text)
	// written back it is the same text: the decoder passes over line ends inside it, a reader of keys does not
	if err != nil || len(raw) != 2+8+ed25519.PublicKeySize || string(raw[:2]) != "Ed" ||
		base64.StdEncoding.EncodeToString(raw) != text {
		return minisign.PublicKey{}, false
	}
	var key minisign.PublicKey
	copy(key.ID[:], raw[2:10])
	key.Key = ed25519.PublicKey(bytes.Clone(raw[10:]))
	return key, true
}

// decodeManifest reads a manifest.json (FORMAT.md §4). It says nothing of who signed it.
func decodeManifest(raw []byte) (*Manifest, error) {
	value, err := parseJSON(raw)
	if err != nil {
		return nil, err
	}
	top, err := objectOf(value, "the manifest")
	if err != nil {
		return nil, err
	}
	if err := top.schema(); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	m := &Manifest{SHA256: hex.EncodeToString(sum[:])}
	if m.Epoch, err = top.integer("epoch"); err != nil {
		return nil, err
	}
	if m.Version, err = top.integer("version"); err != nil {
		return nil, err
	}
	if m.Version == 0 {
		return nil, malformed("the manifest: version 0; versions are 1 … 2^53")
	}
	issued, err := top.integer("issued")
	if err != nil {
		return nil, err
	}
	m.Issued = int64(issued)

	keys, err := top.texts("freshness_keys")
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, malformed("the manifest: no freshness keys")
	}
	for _, text := range keys {
		key, ok := publicKey(text)
		if !ok {
			return nil, malformed("the manifest: the freshness key %q is not a minisign public key", text)
		}
		m.FreshnessKeys = append(m.FreshnessKeys, key)
	}

	files, err := top.list("files")
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	m.Files = make([]File, 0, len(files))
	for i, item := range files {
		file, skip, err := decodeFile(item, i)
		if err != nil {
			return nil, err
		}
		if skip {
			continue
		}
		if names[file.Name] {
			return nil, malformed("the manifest: two files named %s", file.Name)
		}
		names[file.Name] = true
		m.Files = append(m.Files, file)
	}
	return m, nil
}

// decodeFile reads one of a manifest's files[]. skip: a file of a kind or a form this reader does not know, which is
// left out. Of such a file only kind and form are held to their types: a form to come may name its files otherwise,
// and holding its name to today's grammar would void every manifest that lists one. What the reader holds everywhere
// (the keys, the numbers, a name twice) it has held of this file too.
func decodeFile(value any, index int) (file File, skip bool, err error) {
	o, err := objectOf(value, fmt.Sprintf("files[%d]", index))
	if err != nil {
		return File{}, false, err
	}
	if file.Kind, err = o.text("kind"); err != nil {
		return File{}, false, err
	}
	if file.Form, err = o.text("form"); err != nil {
		return File{}, false, err
	}
	// "A file with kind: cdn and form other than text, or with country, makes the whole manifest invalid": before the
	// skip, so that a cdn file in a form to come is not passed over in silence
	if file.Kind == KindCDN {
		if file.Form != FormText {
			return File{}, false, malformed("%s: a cdn file in the form %q; cdn is text only", o.where, file.Form)
		}
		if o.has("country") {
			return File{}, false, malformed("%s: a cdn file with a country", o.where)
		}
	}
	switch file.Kind {
	case KindInsideOnly, KindBlocked, KindAds, KindCountry, KindCDN:
	default:
		return File{}, true, nil
	}
	if _, known := formSuffix[file.Form]; !known {
		return File{}, true, nil
	}

	if file.Name, err = o.text("name"); err != nil {
		return File{}, false, err
	}
	o.where = fmt.Sprintf("files[%d] (%q)", index, file.Name)
	tag, form, ok := SplitName(file.Name)
	if !ok {
		return File{}, false, malformed("%s: the name is not a tag with .srs, .txt or .entries.json", o.where)
	}
	if form != file.Form {
		return File{}, false, malformed("%s: the name of a file in the form %q", o.where, file.Form)
	}
	file.Tag = tag
	if o.has("country") {
		if file.Country, err = o.text("country"); err != nil {
			return File{}, false, err
		}
		if c := file.Country; len(c) != 2 || c[0] < 'a' || c[0] > 'z' || c[1] < 'a' || c[1] > 'z' {
			return File{}, false, malformed("%s: the country %q is not two lower-case letters", o.where, c)
		}
	}
	if file.License, err = o.text("license"); err != nil {
		return File{}, false, err
	}
	if file.SHA256, err = o.text("sha256"); err != nil {
		return File{}, false, err
	}
	if !isSHA256(file.SHA256) {
		return File{}, false, malformed("%s: sha256 is not 64 lower-case hex digits", o.where)
	}
	size, err := o.integer("size")
	if err != nil {
		return File{}, false, err
	}
	file.Size = int64(size)
	// "integer, only with form: srs": required there. In another form it says nothing and is not kept, and is still
	// a known key: of another type it refuses the manifest
	if file.Form == FormSRS || o.has("srs_version") {
		version, err := o.integer("srs_version")
		if err != nil {
			return File{}, false, err
		}
		if file.Form == FormSRS {
			file.SRSVersion = version
		}
	}
	return file, false, nil
}

// decodeTimestamp reads a timestamp.json (FORMAT.md §5, with its epoch and its exact term of the format decisions of
// 2026-12-05, b and e). It says nothing of who signed it. A term that is not 14 days exactly is ErrFreshnessSpan.
func decodeTimestamp(raw []byte) (*Timestamp, error) {
	value, err := parseJSON(raw)
	if err != nil {
		return nil, err
	}
	top, err := objectOf(value, "the timestamp")
	if err != nil {
		return nil, err
	}
	if err := top.schema(); err != nil {
		return nil, err
	}
	ts := &Timestamp{}
	if ts.Epoch, err = top.integer("epoch"); err != nil {
		return nil, err
	}
	signed, err := top.integer("signed")
	if err != nil {
		return nil, err
	}
	expires, err := top.integer("expires")
	if err != nil {
		return nil, err
	}
	// "1 ≤ signed, expires = signed + 1 209 600 exactly, expires ≤ 2^53" (the reader has held both to 2^53): the
	// order first, so that no subtraction wraps
	if signed == 0 {
		return nil, malformed("the timestamp: signed is 0")
	}
	if span := uint64(FreshnessSpan / time.Second); expires < signed || expires-signed != span {
		return nil, fmt.Errorf("%w: signed %d, expires %d; a timestamp expires %d seconds after it is signed, exactly",
			ErrFreshnessSpan, signed, expires, span)
	}
	ts.Signed, ts.Expires = int64(signed), int64(expires)
	if !top.has("manifest") {
		return nil, malformed("the timestamp: no manifest")
	}
	named, err := objectOf(top.keys["manifest"], "the timestamp's manifest")
	if err != nil {
		return nil, err
	}
	if ts.Version, err = named.integer("version"); err != nil {
		return nil, err
	}
	if ts.Version == 0 {
		return nil, malformed("the timestamp's manifest: version 0; versions are 1 … 2^53")
	}
	if ts.SHA256, err = named.text("sha256"); err != nil {
		return nil, err
	}
	if !isSHA256(ts.SHA256) {
		return nil, malformed("the timestamp's manifest: sha256 is not 64 lower-case hex digits")
	}
	return ts, nil
}

// ParseEntries reads a <tag>.entries.json (FORMAT.md §6, "Records") whose size and SHA-256 were checked (CheckFile):
// the bytes are the manifest's, and what is held here is their shape, record by record. The order of the records and
// of their arrays is the file's.
func ParseEntries(raw []byte) ([]Entry, error) {
	if len(raw) > MaxFileSize {
		return nil, fmt.Errorf("%w: records of %d bytes, the limit is %d", ErrTooLarge, len(raw), MaxFileSize)
	}
	if err := checkJSON(raw); err != nil {
		return nil, err
	}
	r := newReader(raw)
	if tok, err := r.dec.Token(); err != nil || tok != json.Delim('[') {
		return nil, malformed("the records are not an array")
	}
	out := []Entry{}
	// a record at a time: the whole file as a tree would weigh many times the file
	for r.dec.More() {
		value, err := r.value(1)
		if err != nil {
			return nil, err
		}
		entry, err := decodeEntry(value, len(out))
		if err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, nil
}

func decodeEntry(value any, index int) (Entry, error) {
	o, err := objectOf(value, fmt.Sprintf("record %d", index))
	if err != nil {
		return Entry{}, err
	}
	var e Entry
	if e.ID, err = o.text("id"); err != nil {
		return Entry{}, err
	}
	if e.ID == "" {
		return Entry{}, malformed("%s: an empty id", o.where)
	}
	o.where = fmt.Sprintf("record %d (%q)", index, e.ID)
	if e.Name, err = o.text("name"); err != nil {
		return Entry{}, err
	}
	apps, err := o.list("android")
	if err != nil {
		return Entry{}, err
	}
	e.Android = make([]AndroidApp, 0, len(apps))
	for i, item := range apps {
		a, err := objectOf(item, fmt.Sprintf("%s: android[%d]", o.where, i))
		if err != nil {
			return Entry{}, err
		}
		var app AndroidApp
		if app.Package, err = a.text("package"); err != nil {
			return Entry{}, err
		}
		if app.Package == "" {
			return Entry{}, malformed("%s: an empty package", a.where)
		}
		if app.CertSHA256, err = a.texts("cert_sha256"); err != nil {
			return Entry{}, err
		}
		// "cert_sha256 lists the signing certificates' SHA-256, sorted, non-empty": a package with no certificate
		// would be a package anybody's app of that name answers to
		if len(app.CertSHA256) == 0 {
			return Entry{}, malformed("%s: %s has no certificate", a.where, app.Package)
		}
		for _, cert := range app.CertSHA256 {
			if !isSHA256(cert) {
				return Entry{}, malformed("%s: a certificate's SHA-256 is not 64 lower-case hex digits", a.where)
			}
		}
		e.Android = append(e.Android, app)
	}
	for _, list := range []struct {
		key  string
		into *[]string
	}{
		{"cdn", &e.CDN}, {"cidr", &e.CIDR}, {"cname", &e.CNAME}, {"suffixes", &e.Suffixes}, {"windows", &e.Windows},
	} {
		if *list.into, err = o.texts(list.key); err != nil {
			return Entry{}, err
		}
	}
	return e, nil
}
