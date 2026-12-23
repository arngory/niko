package nikorules

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"libcore/minisign"
	"libcore/nikosig"
)

// The decoders of manifest.json, timestamp.json and <tag>.entries.json (FORMAT.md §4–§6). The bytes are read by the
// package's own parser (strictjson.go), which refuses what FORMAT.md §4 refuses of "any JSON file of a version"; the
// decoders here hold the keys the tables of FORMAT.md name, and of manifest.json and timestamp.json refuse the whole
// file on "a known key that is null or of the wrong type, or a required key missing" and on the values §4 lists.
// "Unknown keys of valid grammar are ignored, at every level."

func malformed(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrFormat, fmt.Sprintf(format, args...))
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

// schema holds the object's "v" to be 1: "v ≠ 1" refuses the file (FORMAT.md §4).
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
// verifies" (FORMAT.md §2). The bare manifest.json.minisig is a copy for people: "No reader depends on it."
func ManifestSignatureNames(t Trust, manifest string) []string {
	out := make([]string, 0, len(t.Keys))
	for _, key := range t.Keys {
		out = append(out, signatureName(key, manifest))
	}
	return out
}

func signatureName(key minisign.PublicKey, manifest string) string {
	return manifest + "." + KeyID(key) + ".minisig"
}

// fetchMLDSA puts in into the ML-DSA-65 signature file of the manifest (its name or path, as ManifestSignatureNames
// takes it) of the signer's pair: the first of its keys that has one. read answers ErrNotHeld or ErrGitHubNotFound for a
// file that is not there, which is a signer with no such file; any other error is answered, for it must not leave the
// minisign signature alone to hold. A signer with no ML-DSA-65 key is asked for nothing.
func fetchMLDSA(signer nikosig.Verifier, manifest string, into MLDSAFiles, read func(name string) ([]byte, error)) error {
	for _, key := range signer.MLDSA {
		name := key.FileName(manifest)
		file, err := read(name)
		if errors.Is(err, ErrNotHeld) || errors.Is(err, ErrGitHubNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		into[key.KeyID()] = file
		return nil
	}
	return nil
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

// decodeManifest reads a manifest.json (FORMAT.md §4, §5). It says nothing of who signed it.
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
		// "whose name repeats another's": of every entry, a skipped one too
		if names[file.Name] {
			return nil, malformed("the manifest: two files named %s", file.Name)
		}
		names[file.Name] = true
		if !skip {
			m.Files = append(m.Files, file)
		}
	}
	return m, nil
}

// decodeFile reads one of a manifest's files[]. Every key the table of FORMAT.md §5 names is held, whatever the
// entry's kind and form; then "a file entry with an unknown kind or form (and valid known keys) is skipped; the
// manifest stays valid" (skip).
func decodeFile(value any, index int) (file File, skip bool, err error) {
	o, err := objectOf(value, fmt.Sprintf("files[%d]", index))
	if err != nil {
		return File{}, false, err
	}
	if file.Name, err = o.text("name"); err != nil {
		return File{}, false, err
	}
	o.where = fmt.Sprintf("files[%d] (%q)", index, file.Name)
	if file.Kind, err = o.text("kind"); err != nil {
		return File{}, false, err
	}
	if file.Form, err = o.text("form"); err != nil {
		return File{}, false, err
	}
	if file.License, err = o.text("license"); err != nil {
		return File{}, false, err
	}
	if file.SHA256, err = o.text("sha256"); err != nil {
		return File{}, false, err
	}
	size, err := o.integer("size")
	if err != nil {
		return File{}, false, err
	}
	file.Size = int64(size)
	if o.has("country") {
		if file.Country, err = o.text("country"); err != nil {
			return File{}, false, err
		}
	}
	if o.has("srs_version") {
		if file.SRSVersion, err = o.integer("srs_version"); err != nil {
			return File{}, false, err
		}
	}

	// "a file whose sha256 is not 64 lower-case hex, whose country is not [a-z]{2}, whose name is not <tag> + one of
	// the three suffixes (§6), whose size is above 32 MiB …; a file of kind: cdn with a form other than text or with a
	// country; a file of form: srs without srs_version, or another form with one"
	tag, nameForm, ok := SplitName(file.Name)
	switch c := file.Country; {
	case !ok:
		return File{}, false, malformed("%s: the name is not a tag with .srs, .txt or .entries.json", o.where)
	case !isSHA256(file.SHA256):
		return File{}, false, malformed("%s: sha256 is not 64 lower-case hex digits", o.where)
	case o.has("country") && (len(c) != 2 || c[0] < 'a' || c[0] > 'z' || c[1] < 'a' || c[1] > 'z'):
		return File{}, false, malformed("%s: the country %q is not two lower-case letters", o.where, c)
	case size > MaxFileSize:
		return File{}, false, malformed("%s: a size of %d bytes, the limit is %d", o.where, size, MaxFileSize)
	case file.Kind == KindCDN && file.Form != FormText:
		return File{}, false, malformed("%s: a cdn file in the form %q; cdn is text only", o.where, file.Form)
	case file.Kind == KindCDN && o.has("country"):
		return File{}, false, malformed("%s: a cdn file with a country", o.where)
	case file.Form == FormSRS && !o.has("srs_version"):
		return File{}, false, malformed("%s: a file in the form srs without srs_version", o.where)
	case file.Form != FormSRS && o.has("srs_version"):
		return File{}, false, malformed("%s: srs_version in the form %q; it is of the form srs only", o.where, file.Form)
	case o.has("srs_version") && (file.SRSVersion < 1 || file.SRSVersion > maxManifestSRSVersion):
		return File{}, false, malformed("%s: srs_version %d, the manifest takes 1 to %d", o.where, file.SRSVersion, maxManifestSRSVersion)
	}
	file.Tag = tag
	// "a tag is read up to 128 bytes" (the builder writes up to 64): a longer one is a file this reader does not take,
	// skipped as an unknown kind is, and the manifest stays valid. The name repeats are held first, in decodeManifest.
	if len(tag) > MaxTagLen {
		return file, true, nil
	}

	switch file.Kind {
	case KindInsideOnly, KindBlocked, KindAds, KindCountry, KindCDN:
	default:
		return file, true, nil
	}
	if _, known := formSuffix[file.Form]; !known {
		return file, true, nil
	}
	// The name's suffix is the form's. FORMAT.md §4 does not say so (its name rule is "<tag> + one of the three
	// suffixes"), and without it one tag in one form could be two files (ads.srs and ads.txt, both form: srs), which
	// two readers may tell apart differently. Asked of the format's owner; refused here meanwhile.
	if nameForm != file.Form {
		return File{}, false, malformed("%s: the name of a file in the form %q", o.where, file.Form)
	}
	return file, false, nil
}

// decodeTimestamp reads a timestamp.json (FORMAT.md §4, §5). It says nothing of who signed it. A term that is not 14
// days exactly is ErrFreshnessSpan.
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
	// "signed < 1, expires ≠ signed + 1209600 (exactly 14 days), expires > 2^53" (the parser has held both to 2^53):
	// the order first, so that no subtraction wraps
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
	p, err := newParser(raw)
	if err != nil {
		return nil, err
	}
	if p.peek() != '[' {
		return nil, malformed("the records are not an array")
	}
	out := []Entry{}
	// a record at a time: the whole file as a tree would weigh many times the file
	err = p.list(0, func(value any) error {
		entry, err := decodeEntry(value, len(out))
		if err != nil {
			return err
		}
		out = append(out, entry)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := p.end(); err != nil {
		return nil, err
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
