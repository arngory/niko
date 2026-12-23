package nikorules

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"

	"libcore/minisign"
)

// The decoders, rule by rule of FORMAT.md §4–§7. The files here are written by hand, key by key, so that a case can
// hold what encoding/json would never write: a key twice, a number that is not a plain integer.

const (
	someSHA  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	otherSHA = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	// a well-formed minisign public key (the test vectors' freshness key)
	someKey = "RWSwJes/bmRz5jOvGAN336CGg484PkMHv/ER60F2r5JnoZvEdhtl8s66"
)

// keyed writes an object of raw JSON values, its keys sorted; a change with the value "" leaves its key out, and a
// key of changes that base does not have is added
func keyed(base map[string]string, changes map[string]string) string {
	all := map[string]string{}
	for k, v := range base {
		all[k] = v
	}
	for k, v := range changes {
		if v == "" {
			delete(all, k)
		} else {
			all[k] = v
		}
	}
	keys := make([]string, 0, len(all))
	for k := range all {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, `"`+k+`":`+all[k])
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// fileJSON is a file of a manifest: ads.srs, with the changes given
func fileJSON(changes map[string]string) string {
	return keyed(map[string]string{
		"form": `"srs"`, "kind": `"ads"`, "license": `"CC0-1.0"`, "name": `"ads.srs"`,
		"sha256": `"` + someSHA + `"`, "size": "49", "srs_version": "5",
	}, changes)
}

// manifestJSON is a manifest of one file, with the changes given
func manifestJSON(changes map[string]string) string {
	return keyed(map[string]string{
		"epoch": "0", "files": "[" + fileJSON(nil) + "]", "freshness_keys": `["` + someKey + `"]`,
		"issued": "1767225600", "v": "1", "version": "7",
	}, changes)
}

func timestampJSON(changes map[string]string) string {
	return keyed(map[string]string{
		"epoch": "0", "expires": "1768435200", "manifest": `{"sha256":"` + someSHA + `","version":7}`, "signed": "1767225600", "v": "1",
	}, changes)
}

func entryJSON(changes map[string]string) string {
	return keyed(map[string]string{
		"android": `[{"cert_sha256":["` + someSHA + `"],"package":"example.bank.app"}]`, "cdn": `[]`, "cidr": `["192.0.2.0/25"]`,
		"cname": `[]`, "id": `"bank"`, "name": `"Example Bank"`, "suffixes": `["bank.example"]`, "windows": `[]`,
	}, changes)
}

func TestManifestDecodes(t *testing.T) {
	m, err := decodeManifest([]byte(manifestJSON(nil)))
	if err != nil {
		t.Fatal(err)
	}
	if m.Epoch != 0 || m.Version != 7 || m.Issued != 1767225600 || len(m.FreshnessKeys) != 1 || len(m.Files) != 1 {
		t.Fatalf("%+v", m)
	}
	want := File{Name: "ads.srs", Tag: "ads", Form: FormSRS, Kind: KindAds, License: "CC0-1.0", SHA256: someSHA, Size: 49, SRSVersion: 5}
	if m.Files[0] != want {
		t.Errorf("%+v", m.Files[0])
	}
}

// what a manifest may hold and stay a manifest
func TestManifestTaken(t *testing.T) {
	file := func(changes map[string]string) map[string]string {
		return map[string]string{"files": "[" + fileJSON(changes) + "]"}
	}
	for name, c := range map[string]struct {
		changes map[string]string
		check   func(m *Manifest) bool
	}{
		// "Unknown keys are ignored, at every level"
		"an unknown key at the top": {map[string]string{"next": `{"a":[1,9007199254740992,null,true,"x",{"b_2":[[]]}]}`, "x9_": `""`}, nil},
		"an unknown key in a file":  {file(map[string]string{"behavior": `"domain"`, "mirrors": `[{"url":"x"}]`}), nil},
		"no files":                  {map[string]string{"files": "[]"}, func(m *Manifest) bool { return len(m.Files) == 0 }},
		"two freshness keys":        {map[string]string{"freshness_keys": `["` + someKey + `","` + productionListsKey + `"]`}, func(m *Manifest) bool { return len(m.FreshnessKeys) == 2 }},
		"version 2^53":              {map[string]string{"version": "9007199254740992"}, func(m *Manifest) bool { return m.Version == 1<<53 }},
		"epoch 2^53":                {map[string]string{"epoch": "9007199254740992"}, func(m *Manifest) bool { return m.Epoch == 1<<53 }},
		"issued 0":                  {map[string]string{"issued": "0"}, nil},
		"whitespace around":         {map[string]string{"issued": " 1767225600\n"}, nil},
		// a key is held to its grammar "after unescaping": "\u0076ersion" is version
		"a known key written with an escape":    {map[string]string{"version": "", "\\u0076ersion": "8"}, func(m *Manifest) bool { return m.Version == 8 }},
		"an unknown key written with an escape": {map[string]string{"\\u006eext": "1"}, nil},
		"a surrogate pair in escapes":           {map[string]string{"note": `"\ud83d\ude00 \uD83D\uDE00"`}, nil},
		"U+FFFD written out":                    {map[string]string{"note": `"\ufffd"`}, nil},
		"nested 32 deep":                        {map[string]string{"next": strings.Repeat("[", maxDepth-1) + strings.Repeat("]", maxDepth-1)}, nil},
		// "A file entry with an unknown kind or form (and valid known keys) is skipped; the manifest stays valid"
		"a file of an unknown form":            {file(map[string]string{"form": `"mrs"`, "srs_version": ""}), func(m *Manifest) bool { return len(m.Files) == 0 }},
		"an unknown kind, another form's name": {file(map[string]string{"kind": `"allowed"`, "name": `"ads.txt"`}), func(m *Manifest) bool { return len(m.Files) == 0 }},
		"a skipped file beside a taken one":    {map[string]string{"files": "[" + fileJSON(nil) + "," + fileJSON(map[string]string{"kind": `"x"`, "name": `"x.srs"`}) + "]"}, func(m *Manifest) bool { return len(m.Files) == 1 }},
		"a file of an unknown kind":            {file(map[string]string{"kind": `"allowed"`}), func(m *Manifest) bool { return len(m.Files) == 0 }},
		"an unknown kind with a country":       {file(map[string]string{"kind": `"cdn2"`, "country": `"zz"`}), func(m *Manifest) bool { return len(m.Files) == 0 }},
		// the kinds and the forms
		"cdn as text": {file(map[string]string{"kind": `"cdn"`, "form": `"text"`, "name": `"cdn-testcdn.txt"`, "srs_version": ""}), func(m *Manifest) bool { return m.Files[0].Kind == KindCDN && m.Files[0].Tag == "cdn-testcdn" }},
		"a country":   {file(map[string]string{"kind": `"blocked"`, "country": `"zz"`, "name": `"zz-blocked.srs"`}), func(m *Manifest) bool { return m.Files[0].Country == "zz" && m.Files[0].Tag == "zz-blocked" }},
		"records":     {file(map[string]string{"form": `"entries"`, "name": `"zz.bank.entries.json"`, "srs_version": ""}), func(m *Manifest) bool { return m.Files[0].Tag == "zz.bank" && m.Files[0].Form == FormEntries }},
		"text":        {file(map[string]string{"form": `"text"`, "name": `"country-zz.txt"`, "kind": `"country"`, "srs_version": ""}), func(m *Manifest) bool { return m.Files[0].Tag == "country-zz" }},
		// a newer rule-set format does not void the manifest: "A client does not load a file newer than its core"
		// (CheckFile). the manifest holds 1 to 255 (the format decisions of 2026-12-05, 2), and a file over the core's version is only not available
		"srs_version 6":   {file(map[string]string{"srs_version": "6"}), func(m *Manifest) bool { return m.Files[0].SRSVersion == 6 }},
		"srs_version 255": {file(map[string]string{"srs_version": "255"}), func(m *Manifest) bool { return m.Files[0].SRSVersion == 255 }},
		"srs_version 1":   {file(map[string]string{"srs_version": "1"}), func(m *Manifest) bool { return m.Files[0].SRSVersion == 1 }},
		// a tag is read up to 128 bytes; a longer one is a file skipped, and the manifest stays valid
		"a tag of 128 bytes":                     {file(map[string]string{"name": `"` + strings.Repeat("a", 128) + `.srs"`}), func(m *Manifest) bool { return len(m.Files) == 1 && len(m.Files[0].Tag) == 128 }},
		"a tag of 129 bytes":                     {file(map[string]string{"name": `"` + strings.Repeat("a", 129) + `.srs"`}), func(m *Manifest) bool { return len(m.Files) == 0 }},
		"a tag of 129 bytes beside a taken file": {map[string]string{"files": "[" + fileJSON(nil) + "," + fileJSON(map[string]string{"name": `"` + strings.Repeat("a", 129) + `.srs"`}) + "]"}, func(m *Manifest) bool { return len(m.Files) == 1 }},
		"a tag of 129 bytes in records":          {file(map[string]string{"form": `"entries"`, "srs_version": "", "name": `"` + strings.Repeat("a", 129) + `.entries.json"`}), func(m *Manifest) bool { return len(m.Files) == 0 }},
		"a file of 32 MiB":                       {file(map[string]string{"size": "33554432"}), func(m *Manifest) bool { return m.Files[0].Size == MaxFileSize }},
		"an empty file":                          {file(map[string]string{"size": "0"}), nil},
	} {
		m, err := decodeManifest([]byte(manifestJSON(c.changes)))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if c.check != nil && !c.check(m) {
			t.Errorf("%s: %+v", name, m)
		}
	}
}

// "JSON's whitespace between tokens and before the value is taken"; after the value, no byte is
func TestWhitespace(t *testing.T) {
	spaced := "\n\t " + manifestJSON(nil)
	for _, token := range []string{",", ":", "[", "]", "{", "}"} {
		spaced = strings.ReplaceAll(spaced, token, " \r\n"+token+"\t ")
	}
	spaced = strings.TrimRight(spaced, " \t\r\n")
	m, err := decodeManifest([]byte(spaced))
	if err != nil || m.Version != 7 || len(m.Files) != 1 || m.Files[0].Name != "ads.srs" {
		t.Fatalf("white space before and between the tokens: %v (%+v)", err, m)
	}
	for _, after := range []string{" ", "\n", "\t", "\r", "\r\n"} {
		if _, err := decodeManifest([]byte(spaced + after)); !errors.Is(err, ErrFormat) || !strings.Contains(err.Error(), "after the value") {
			t.Errorf("%q after the value: %v", after, err)
		}
	}
	// other white space than JSON's four is none
	for _, before := range []string{"\v", "\f", "\u00a0", "\u2028", "\ufeff"} {
		if _, err := decodeManifest([]byte(before + manifestJSON(nil))); !errors.Is(err, ErrFormat) {
			t.Errorf("%q before the value: %v", before, err)
		}
	}
}

// every refusal of a manifest: each is ErrFormat and voids the whole manifest
func TestManifestRefused(t *testing.T) {
	file := func(changes map[string]string) string {
		return manifestJSON(map[string]string{"files": "[" + fileJSON(changes) + "]"})
	}
	good := manifestJSON(nil)
	// inside the object of the manifest, one array more than may nest
	deep := strings.Repeat("[", maxDepth) + strings.Repeat("]", maxDepth)
	cases := map[string]string{
		// one JSON value in UTF-8, and nothing after it
		"empty":                    "",
		"not JSON":                 "manifest",
		"cut short":                good[:len(good)-1],
		"an array":                 "[" + good + "]",
		"a string":                 `"manifest"`,
		"null":                     "null",
		"a second value after":     good + good,
		"bytes after":              good + "x",
		"a comma after":            good + ",",
		"a byte order mark before": "\xef\xbb\xbf" + good,
		"a NUL after":              good + "\x00",
		// "any byte after the top-level value (a final newline included)"
		"a line feed after the manifest": good + "\n",
		"a space after":                  good + " ",
		"a tab after":                    good + "\t",
		"CR LF after":                    good + "\r\n",
		"a comment":                      "//\n" + good,
		"a trailing comma":               strings.Replace(good, `,"version":7}`, `,"version":7,}`, 1),
		"single quotes":                  strings.ReplaceAll(good, `"`, `'`),
		"not UTF-8":                      manifestJSON(map[string]string{"note": "\"\xff\""}),
		"nested too deep":                manifestJSON(map[string]string{"next": deep}),
		"objects nested too deep":        manifestJSON(map[string]string{"next": strings.Repeat(`{"a":`, maxDepth) + "1" + strings.Repeat("}", maxDepth)}),

		// "a \u escape that is a lone surrogate"
		"a high surrogate alone":          manifestJSON(map[string]string{"note": `"\ud800"`}),
		"a low surrogate alone":           manifestJSON(map[string]string{"note": `"\udc00"`}),
		"a high surrogate and a letter":   manifestJSON(map[string]string{"note": `"\ud800a"`}),
		"a high surrogate and an escape":  manifestJSON(map[string]string{"note": `"\ud800\u0041"`}),
		"two high surrogates":             manifestJSON(map[string]string{"note": `"\ud800\ud800"`}),
		"the halves the wrong way round":  manifestJSON(map[string]string{"note": `"\udc00\ud800"`}),
		"a high surrogate at the end":     manifestJSON(map[string]string{"note": `"\ud83d\ude00\ud83d"`}),
		"a lone surrogate in a file":      file(map[string]string{"license": `"CC0\udfff"`}),
		"a lone surrogate in a key":       manifestJSON(map[string]string{"a\\ud800": "1"}),
		"a \\u escape of three digits":    manifestJSON(map[string]string{"note": `"\u12"`}),
		"a \\u escape that is not hex":    manifestJSON(map[string]string{"note": `"\u00zz"`}),
		"another escape":                  manifestJSON(map[string]string{"note": `"\x41"`}),
		"a control character in a string": manifestJSON(map[string]string{"note": "\"a\tb\""}),

		// one name twice in one object, at every level and whatever the name
		"version twice":                     strings.Replace(good, `"version":7`, `"version":7,"version":8`, 1),
		"version twice, the same":           strings.Replace(good, `"version":7`, `"version":7,"version":7`, 1),
		"epoch twice":                       strings.Replace(good, `"epoch":0`, `"epoch":1,"epoch":0`, 1),
		"files twice":                       strings.Replace(good, `"files":[`, `"files":[],"files":[`, 1),
		"a key twice, once escaped":         strings.Replace(good, `"version":7`, `"version":7,"\u0076ersion":8`, 1),
		"an unknown key twice":              manifestJSON(map[string]string{"next": `1,"next":2`}),
		"a key twice inside an unknown key": manifestJSON(map[string]string{"next": `{"a":{"b":1,"b":2}}`}),
		"a key twice in a file":             file(map[string]string{"size": `49,"size":50`}),
		"kind twice in a file":              file(map[string]string{"kind": `"ads","kind":"cdn"`}),
		"a key twice in a skipped file":     file(map[string]string{"kind": `"x"`, "note": `1,"note":2`}),
		"an unknown key twice in a file":    file(map[string]string{"note": `1,"note":2`}),

		// a key anywhere is [a-z][a-z0-9_]*, written as it is: a key in another case is not the known key, which
		// encoding/json would take it for, and is not an unknown key either
		"VERSION beside version":               manifestJSON(map[string]string{"VERSION": "9"}),
		"Version beside version":               manifestJSON(map[string]string{"Version": "7"}),
		"Epoch beside epoch":                   manifestJSON(map[string]string{"Epoch": "0"}),
		"Kind beside kind in a file":           file(map[string]string{"Kind": `"ads"`}),
		"Country beside nothing in a file":     file(map[string]string{"Country": `"zz"`}),
		"a key with a hyphen":                  manifestJSON(map[string]string{"next-key": "1"}),
		"a key that starts with a digit":       manifestJSON(map[string]string{"2x": "1"}),
		"a key that starts with an underscore": manifestJSON(map[string]string{"_x": "1"}),
		"an empty key":                         strings.Replace(good, `"version":7`, `"version":7,"":1`, 1),
		"a key with a space":                   manifestJSON(map[string]string{"next key": "1"}),
		"a key with a dot":                     manifestJSON(map[string]string{"a.b": "1"}),
		"a key outside ASCII":                  manifestJSON(map[string]string{"ключ": "1"}),
		"a key with a NUL":                     manifestJSON(map[string]string{"a\\u0000": "1"}),
		"a key outside the grammar, escaped":   manifestJSON(map[string]string{"\\u0045poch": "0"}),
		"an escaped key beside the key":        manifestJSON(map[string]string{"\\u0065poch": "0"}),
		"a bad key inside an unknown key":      manifestJSON(map[string]string{"next": `[{"a":{"B":1}}]`}),
		"a bad key in a file":                  file(map[string]string{"srs-version": "5"}),
		"a bad key in a skipped file":          file(map[string]string{"kind": `"x"`, "Note": "1"}),

		// a number anywhere is 0|[1-9][0-9]* and at most 2^53, in a key this reader does not know too
		"a fraction in an unknown key":        manifestJSON(map[string]string{"next": "2.5"}),
		"a negative number in an unknown key": manifestJSON(map[string]string{"next": "-3"}),
		"an exponent in an unknown key":       manifestJSON(map[string]string{"next": "1e9"}),
		"minus zero in an unknown key":        manifestJSON(map[string]string{"next": "-0"}),
		"2^53+1 in an unknown key":            manifestJSON(map[string]string{"next": "9007199254740993"}),
		"a fraction deep in an unknown key":   manifestJSON(map[string]string{"next": `{"a":[[1,{"b":0.5}]]}`}),
		"a fraction in a file":                file(map[string]string{"weight": "0.5"}),
		"a fraction in a skipped file":        file(map[string]string{"kind": `"x"`, "weight": "0.5"}),
		"a leading zero":                      manifestJSON(map[string]string{"version": "07"}),
		"zero twice":                          manifestJSON(map[string]string{"epoch": "00"}),
		"a plus sign":                         manifestJSON(map[string]string{"version": "+7"}),

		// v
		"no v":      manifestJSON(map[string]string{"v": ""}),
		"v 2":       manifestJSON(map[string]string{"v": "2"}),
		"v 0":       manifestJSON(map[string]string{"v": "0"}),
		"v as text": manifestJSON(map[string]string{"v": `"1"`}),
		"v 1.0":     manifestJSON(map[string]string{"v": "1.0"}),
		"v 1e0":     manifestJSON(map[string]string{"v": "1e0"}),
		"v true":    manifestJSON(map[string]string{"v": "true"}),
		"V for v":   manifestJSON(map[string]string{"v": "", "V": "1"}),

		// integers: plain decimal, at most 2^53, never through a float
		"no epoch":            manifestJSON(map[string]string{"epoch": ""}),
		"epoch -1":            manifestJSON(map[string]string{"epoch": "-1"}),
		"epoch -0":            manifestJSON(map[string]string{"epoch": "-0"}),
		"epoch 0.0":           manifestJSON(map[string]string{"epoch": "0.0"}),
		"epoch null":          manifestJSON(map[string]string{"epoch": "null"}),
		"epoch as text":       manifestJSON(map[string]string{"epoch": `"0"`}),
		"epoch 2^53+1":        manifestJSON(map[string]string{"epoch": "9007199254740993"}),
		"EPOCH for epoch":     manifestJSON(map[string]string{"epoch": "", "EPOCH": "0"}),
		"no version":          manifestJSON(map[string]string{"version": ""}),
		"version 0":           manifestJSON(map[string]string{"version": "0"}),
		"version -7":          manifestJSON(map[string]string{"version": "-7"}),
		"version 7.0":         manifestJSON(map[string]string{"version": "7.0"}),
		"version 7.5":         manifestJSON(map[string]string{"version": "7.5"}),
		"version 7e0":         manifestJSON(map[string]string{"version": "7e0"}),
		"version 7E2":         manifestJSON(map[string]string{"version": "7E2"}),
		"version as text":     manifestJSON(map[string]string{"version": `"7"`}),
		"version in an array": manifestJSON(map[string]string{"version": "[7]"}),
		// 2^53+1 is 2^53 as a float64: a reader that went through one would take it
		"version 2^53+1":          manifestJSON(map[string]string{"version": "9007199254740993"}),
		"version 2^53+2":          manifestJSON(map[string]string{"version": "9007199254740994"}),
		"version 2^63":            manifestJSON(map[string]string{"version": "9223372036854775808"}),
		"version 2^64":            manifestJSON(map[string]string{"version": "18446744073709551616"}),
		"version 2^64+7":          manifestJSON(map[string]string{"version": "18446744073709551623"}),
		"version of forty digits": manifestJSON(map[string]string{"version": strings.Repeat("9", 40)}),
		"Version for version":     manifestJSON(map[string]string{"version": "", "Version": "7"}),
		"no issued":               manifestJSON(map[string]string{"issued": ""}),
		"issued as text":          manifestJSON(map[string]string{"issued": `"2026-01-01"`}),
		"issued -1":               manifestJSON(map[string]string{"issued": "-1"}),
		"issued 2^53+1":           manifestJSON(map[string]string{"issued": "9007199254740993"}),

		// freshness_keys: "array of strings, always, non-empty"
		"no freshness keys":                 manifestJSON(map[string]string{"freshness_keys": ""}),
		"empty freshness keys":              manifestJSON(map[string]string{"freshness_keys": "[]"}),
		"freshness keys null":               manifestJSON(map[string]string{"freshness_keys": "null"}),
		"a freshness key alone":             manifestJSON(map[string]string{"freshness_keys": `"` + someKey + `"`}),
		"a number among the freshness keys": manifestJSON(map[string]string{"freshness_keys": `["` + someKey + `",1]`}),
		"a freshness key that is not one":   manifestJSON(map[string]string{"freshness_keys": `["RWQ"]`}),
		"an empty freshness key":            manifestJSON(map[string]string{"freshness_keys": `[""]`}),
		"a freshness key with a space":      manifestJSON(map[string]string{"freshness_keys": `["` + someKey + ` "]`}),
		"a freshness key with a line feed":  manifestJSON(map[string]string{"freshness_keys": `["` + someKey + `\n"]`}),
		"a freshness key with its comment":  manifestJSON(map[string]string{"freshness_keys": `["untrusted comment: x\n` + someKey + `"]`}),
		"a freshness key of another scheme": manifestJSON(map[string]string{"freshness_keys": `["` + "RXh" + someKey[3:] + `"]`}),
		"a freshness key cut":               manifestJSON(map[string]string{"freshness_keys": `["` + someKey[:52] + `"]`}),
		"a secret key":                      manifestJSON(map[string]string{"freshness_keys": `["` + strings.Repeat("A", 212) + `"]`}),

		// files: "array of objects, always"
		"no files":                             manifestJSON(map[string]string{"files": ""}),
		"files null":                           manifestJSON(map[string]string{"files": "null"}),
		"files an object":                      manifestJSON(map[string]string{"files": "{}"}),
		"a file a string":                      manifestJSON(map[string]string{"files": `["ads.srs"]`}),
		"a file null":                          manifestJSON(map[string]string{"files": `[null]`}),
		"a file an array":                      manifestJSON(map[string]string{"files": `[[]]`}),
		"two files of one name":                manifestJSON(map[string]string{"files": "[" + fileJSON(nil) + "," + fileJSON(map[string]string{"sha256": `"` + otherSHA + `"`}) + "]"}),
		"a skipped file of a taken one's name": manifestJSON(map[string]string{"files": "[" + fileJSON(nil) + "," + fileJSON(map[string]string{"kind": `"x"`}) + "]"}),
		"two skipped files of one name":        manifestJSON(map[string]string{"files": "[" + fileJSON(map[string]string{"kind": `"x"`}) + "," + fileJSON(map[string]string{"kind": `"y"`}) + "]"}),

		// "a file entry with an unknown kind or form (and valid known keys) is skipped": its known keys are held first
		"an unknown kind and nothing else":       manifestJSON(map[string]string{"files": `[{"kind":"x","form":"srs"}]`}),
		"an unknown form with a name of its own": file(map[string]string{"form": `"zip"`, "name": `"All Lists.ZIP"`, "srs_version": ""}),
		"an unknown form's suffix":               file(map[string]string{"form": `"mrs"`, "name": `"ads.mrs"`, "srs_version": ""}),
		"a skipped file with a bad size":         file(map[string]string{"kind": `"x"`, "size": `"big"`}),
		"a skipped file with a bad sha256":       file(map[string]string{"kind": `"x"`, "sha256": `"00"`}),
		"a skipped file with a bad country":      file(map[string]string{"kind": `"x"`, "country": `"ZZ"`}),
		"a skipped file with no license":         file(map[string]string{"kind": `"x"`, "license": ""}),
		"a skipped file over 32 MiB":             file(map[string]string{"kind": `"x"`, "size": "33554433"}),
		"an unknown form with srs_version":       file(map[string]string{"form": `"mrs"`}),
		"an unknown kind, srs, no srs_version":   file(map[string]string{"kind": `"x"`, "srs_version": ""}),

		// kind and form: strings, always; unknown ones skip the file, missing ones do not
		"no kind":                              file(map[string]string{"kind": ""}),
		"no form":                              file(map[string]string{"form": ""}),
		"kind a number":                        file(map[string]string{"kind": "1"}),
		"kind null":                            file(map[string]string{"kind": "null"}),
		"form null":                            file(map[string]string{"form": "null"}),
		"form an array":                        file(map[string]string{"form": `["srs"]`}),
		"no kind in a file of an unknown form": file(map[string]string{"kind": "", "form": `"zip"`}),

		// "A file with kind: cdn and form other than text, or with country, makes the whole manifest invalid"
		"cdn as srs":                file(map[string]string{"kind": `"cdn"`, "name": `"cdn-testcdn.srs"`}),
		"cdn as records":            file(map[string]string{"kind": `"cdn"`, "form": `"entries"`, "name": `"cdn-testcdn.entries.json"`, "srs_version": ""}),
		"cdn in an unknown form":    file(map[string]string{"kind": `"cdn"`, "form": `"mrs"`, "name": `"cdn-testcdn.txt"`, "srs_version": ""}),
		"cdn with a country":        file(map[string]string{"kind": `"cdn"`, "form": `"text"`, "name": `"cdn-testcdn.txt"`, "country": `"zz"`}),
		"cdn with an empty country": file(map[string]string{"kind": `"cdn"`, "form": `"text"`, "name": `"cdn-testcdn.txt"`, "country": `""`}),
		"cdn with a null country":   file(map[string]string{"kind": `"cdn"`, "form": `"text"`, "name": `"cdn-testcdn.txt"`, "country": `null`}),

		// the name: a tag plus exactly one of .srs, .txt, .entries.json, and the one of its form
		"no name":                             file(map[string]string{"name": ""}),
		"name a number":                       file(map[string]string{"name": "1"}),
		"an empty name":                       file(map[string]string{"name": `""`}),
		"a name with no suffix":               file(map[string]string{"name": `"ads"`}),
		"a suffix alone":                      file(map[string]string{"name": `".srs"`}),
		"another suffix":                      file(map[string]string{"name": `"ads.json"`}),
		"an upper-case letter":                file(map[string]string{"name": `"Ads.srs"`}),
		"an upper-case suffix":                file(map[string]string{"name": `"ads.SRS"`}),
		"an underscore":                       file(map[string]string{"name": `"ru_blocked.srs"`}),
		"a colon":                             file(map[string]string{"name": `"own:office.srs"`}),
		"a space":                             file(map[string]string{"name": `"ru blocked.srs"`}),
		"a slash":                             file(map[string]string{"name": `"ru/blocked.srs"`}),
		"a backslash":                         file(map[string]string{"name": `"ru\\blocked.srs"`}),
		"a path upwards":                      file(map[string]string{"name": `"../ads.srs"`}),
		"a dot first":                         file(map[string]string{"name": `".ads.srs"`}),
		"two dots inside":                     file(map[string]string{"name": `"ru..signal.srs"`}),
		"a dot before the suffix":             file(map[string]string{"name": `"ads..srs"`}),
		"a letter outside ASCII":              file(map[string]string{"name": `"рф-blocked.srs"`}),
		"a NUL":                               file(map[string]string{"name": `"ads\u0000.srs"`}),
		"a line feed after":                   file(map[string]string{"name": `"ads.srs\n"`}),
		"a tag ending in .srs":                file(map[string]string{"name": `"ads.srs.srs"`}),
		"a tag ending in .txt":                file(map[string]string{"name": `"ads.txt.srs"`}),
		"a tag ending in .entries":            file(map[string]string{"name": `"ads.entries.srs"`}),
		"records of a tag ending in .entries": file(map[string]string{"form": `"entries"`, "name": `"ads.entries.entries.json"`, "srs_version": ""}),
		"a text file's name for srs":          file(map[string]string{"name": `"ads.txt"`}),
		"the records' name for srs":           file(map[string]string{"name": `"ads.entries.json"`}),
		"an srs file's name for text":         file(map[string]string{"form": `"text"`, "srs_version": ""}),
		"an srs file's name for records":      file(map[string]string{"form": `"entries"`, "srs_version": ""}),

		// country: "ISO 3166-1 alpha-2, lower case", or absent
		"an upper-case country":   file(map[string]string{"country": `"ZZ"`}),
		"a country of one letter": file(map[string]string{"country": `"z"`}),
		"a country of three":      file(map[string]string{"country": `"zzz"`}),
		"a country of digits":     file(map[string]string{"country": `"12"`}),
		"an empty country":        file(map[string]string{"country": `""`}),
		"a null country":          file(map[string]string{"country": `null`}),
		"a country a number":      file(map[string]string{"country": `0`}),
		"two countries":           file(map[string]string{"country": `["zz"]`}),

		// license, sha256, size, srs_version
		"no license":                           file(map[string]string{"license": ""}),
		"license null":                         file(map[string]string{"license": "null"}),
		"no sha256":                            file(map[string]string{"sha256": ""}),
		"sha256 in upper case":                 file(map[string]string{"sha256": `"` + strings.ToUpper(someSHA) + `"`}),
		"sha256 of 63 digits":                  file(map[string]string{"sha256": `"` + someSHA[1:] + `"`}),
		"sha256 of 65 digits":                  file(map[string]string{"sha256": `"a` + someSHA + `"`}),
		"sha256 not hex":                       file(map[string]string{"sha256": `"g` + someSHA[1:] + `"`}),
		"sha256 with a prefix":                 file(map[string]string{"sha256": `"sha256:` + someSHA[7:] + `"`}),
		"sha256 a number":                      file(map[string]string{"sha256": "0"}),
		"no size":                              file(map[string]string{"size": ""}),
		"size as text":                         file(map[string]string{"size": `"49"`}),
		"size -1":                              file(map[string]string{"size": "-1"}),
		"size 49.0":                            file(map[string]string{"size": "49.0"}),
		"size 4.9e1":                           file(map[string]string{"size": "4.9e1"}),
		"size 2^53+1":                          file(map[string]string{"size": "9007199254740993"}),
		"size null":                            file(map[string]string{"size": "null"}),
		"no srs_version on srs":                file(map[string]string{"srs_version": ""}),
		"srs_version as text":                  file(map[string]string{"srs_version": `"5"`}),
		"srs_version 5.0":                      file(map[string]string{"srs_version": "5.0"}),
		"srs_version 256":                      file(map[string]string{"srs_version": "256"}),
		"srs_version 0":                        file(map[string]string{"srs_version": "0"}),
		"a tag of 129 bytes repeated":          manifestJSON(map[string]string{"files": "[" + fileJSON(map[string]string{"name": `"` + strings.Repeat("a", 129) + `.srs"`}) + "," + fileJSON(map[string]string{"name": `"` + strings.Repeat("a", 129) + `.srs"`}) + "]"}),
		"a tag of 129 bytes with a bad sha256": file(map[string]string{"name": `"` + strings.Repeat("a", 129) + `.srs"`, "sha256": `"x"`}),
		"srs_version -5":                       file(map[string]string{"srs_version": "-5"}),
		"srs_version null":                     file(map[string]string{"srs_version": "null"}),
		// "a file … whose size is above 32 MiB"; "a file of form: srs without srs_version, or another form with one"
		"a file over 32 MiB":                         file(map[string]string{"size": "33554433"}),
		"srs_version on a text file":                 file(map[string]string{"form": `"text"`, "name": `"ads.txt"`}),
		"srs_version on records":                     file(map[string]string{"form": `"entries"`, "name": `"ads.entries.json"`}),
		"srs_version of another type on a text file": file(map[string]string{"form": `"text"`, "name": `"ads.txt"`, "srs_version": `"five"`}),
		"srs_version null on a text file":            file(map[string]string{"form": `"text"`, "name": `"ads.txt"`, "srs_version": "null"}),
	}
	for name, raw := range cases {
		if raw == good {
			t.Errorf("%s: the case is the good manifest", name)
		}
		if m, err := decodeManifest([]byte(raw)); !errors.Is(err, ErrFormat) {
			t.Errorf("%s: %v (%+v)", name, err, m)
		}
	}
}

// a refused manifest is refused though a trusted key signed it, and bytes no trusted key signed do not reach the
// decoder: the same bytes answer ErrSignature without a signature and ErrFormat with one
func TestManifestSignedAndMalformed(t *testing.T) {
	lists := newSigner(t, 1)
	trust := Trust{Epoch: 0, Keys: []minisign.PublicKey{lists.key}}
	for name, raw := range map[string]string{
		"version twice": strings.Replace(manifestJSON(nil), `"version":7`, `"version":8,"version":7`, 1),
		"v 2":           manifestJSON(map[string]string{"v": "2"}),
		"cdn as srs":    manifestJSON(map[string]string{"files": "[" + fileJSON(map[string]string{"kind": `"cdn"`}) + "]"}),
		"not JSON":      "manifest",
	} {
		sig := lists.sign("ED", []byte(raw), manifestComment(0, 7))
		if _, err := VerifyManifest(trust, []byte(raw), []string{sig}, nil, Accepted{}); !errors.Is(err, ErrFormat) {
			t.Errorf("%s, signed: %v", name, err)
		}
		if _, err := VerifyManifest(trust, []byte(raw), []string{strings.Replace(sig, "m0.7", "m0.8", 1)}, nil, Accepted{}); errors.Is(err, ErrFormat) || err == nil {
			t.Errorf("%s, not signed: %v", name, err)
		}
	}
	// "one version, one manifest" is said of a manifest a lists key signed: bytes with the accepted number and no
	// signature that holds are a bad signature, not an event
	raw := []byte(manifestJSON(nil))
	accepted := Accepted{Version: 7, SHA256: otherSHA}
	stranger := newSigner(t, 9)
	for name, sigs := range map[string][]string{
		"no signature":           nil,
		"a stranger's signature": {stranger.sign("ED", raw, manifestComment(0, 7))},
		"another file's":         {lists.sign("ED", []byte("x"), manifestComment(0, 7))},
		"a legacy one":           {lists.sign("Ed", raw, manifestComment(0, 7))},
	} {
		_, err := VerifyManifest(trust, raw, sigs, nil, accepted)
		if !errors.Is(err, ErrSignature) || errors.Is(err, ErrOtherManifest) {
			t.Errorf("the accepted version with another hash, %s: %v", name, err)
		}
	}
	if _, err := VerifyManifest(trust, raw, []string{lists.sign("ED", raw, manifestComment(0, 7))}, nil, accepted); !errors.Is(err, ErrOtherManifest) {
		t.Errorf("the accepted version with another hash, signed: %v", err)
	}
	// nor is it one for a manifest of another epoch or under another version's comment
	if _, err := VerifyManifest(Trust{Epoch: 1, Keys: trust.Keys}, raw, []string{lists.sign("ED", raw, manifestComment(0, 7))}, nil, accepted); !errors.Is(err, ErrEpoch) || errors.Is(err, ErrOtherManifest) {
		t.Errorf("another epoch: %v", err)
	}
}

func TestTagsAndNames(t *testing.T) {
	for _, tag := range []string{"ads", "ru-blocked", "ru-inside-only", "ru.signal", "global.tracker", "country-ru", "cdn-testcdn", "a", "0", "-", "a.b.c", "srs", "txt", "entries", "x.json", "entries.json.x"} {
		if !ValidTag(tag) {
			t.Errorf("%q is a tag", tag)
		}
	}
	for _, tag := range []string{"", ".", "a.", ".a", "a..b", "A", "a_b", "a b", "a/b", "own:office", "a.srs", "a.txt", "a.entries", "a.b.srs", "é", "a\n", "a\x00"} {
		if ValidTag(tag) {
			t.Errorf("%q is not a tag", tag)
		}
	}
	for name, want := range map[string][2]string{
		"ads.srs":                {"ads", FormSRS},
		"ads.txt":                {"ads", FormText},
		"ads.entries.json":       {"ads", FormEntries},
		"ru.signal.entries.json": {"ru.signal", FormEntries},
		"x.json.srs":             {"x.json", FormSRS},
		"srs.srs":                {"srs", FormSRS},
		"entries.entries.json":   {"entries", FormEntries},
	} {
		if tag, form, ok := SplitName(name); !ok || tag != want[0] || form != want[1] {
			t.Errorf("%s: %q %q %v", name, tag, form, ok)
		}
	}
	for _, name := range []string{"", "ads", "ads.json", ".srs", ".entries.json", "ads.srs.txt", "ads.entries.txt", "ads.txt.entries.json", "manifest.json", "manifest.json.minisig", "timestamp.json", "ads.srs/", "Ads.srs"} {
		if tag, form, ok := SplitName(name); ok {
			t.Errorf("%s is read as %q in the form %q", name, tag, form)
		}
	}
}

func TestTimestampDecodes(t *testing.T) {
	for name, raw := range map[string]string{
		"as written":            timestampJSON(nil),
		"an unknown key":        timestampJSON(map[string]string{"next": `{"a":1}`}),
		"an unknown key inside": timestampJSON(map[string]string{"manifest": `{"sha256":"` + someSHA + `","version":7,"epoch":0}`}),
		"version 2^53":          timestampJSON(map[string]string{"manifest": `{"sha256":"` + someSHA + `","version":9007199254740992}`}),
	} {
		ts, err := decodeTimestamp([]byte(raw))
		if err != nil || ts.Epoch != 0 || ts.Signed != 1767225600 || ts.Expires != 1768435200 || ts.SHA256 != someSHA || ts.Version != 7 && name != "version 2^53" {
			t.Errorf("%s: %+v %v", name, ts, err)
		}
		if version, sha, err := PeekTimestamp([]byte(raw)); err != nil || version != ts.Version || sha != someSHA {
			t.Errorf("%s, peeked: %d %s %v", name, version, sha, err)
		}
	}
}

func TestTimestampRefused(t *testing.T) {
	good := timestampJSON(nil)
	named := func(changes map[string]string) string {
		return timestampJSON(map[string]string{"manifest": keyed(map[string]string{"sha256": `"` + someSHA + `"`, "version": "7"}, changes)})
	}
	for name, raw := range map[string]string{
		"empty":                "",
		"not JSON":             "timestamp",
		"an array":             "[" + good + "]",
		"bytes after":          good + "}",
		"a second value after": good + good,
		"not UTF-8":            timestampJSON(map[string]string{"note": "\"\xff\""}),
		"nested too deep":      timestampJSON(map[string]string{"next": strings.Repeat("[", maxDepth) + strings.Repeat("]", maxDepth)}),
		"a line feed after":    good + "\n",
		"a lone surrogate":     timestampJSON(map[string]string{"note": `"\udead"`}),
		"a leading zero":       timestampJSON(map[string]string{"epoch": "00"}),
		// "v ≠ 1"
		"no v":      timestampJSON(map[string]string{"v": ""}),
		"v 2":       timestampJSON(map[string]string{"v": "2"}),
		"v 0":       timestampJSON(map[string]string{"v": "0"}),
		"v as text": timestampJSON(map[string]string{"v": `"1"`}),
		"v 1.0":     timestampJSON(map[string]string{"v": "1.0"}),

		"no epoch":                     timestampJSON(map[string]string{"epoch": ""}),
		"epoch as text":                timestampJSON(map[string]string{"epoch": `"0"`}),
		"epoch null":                   timestampJSON(map[string]string{"epoch": "null"}),
		"epoch -1":                     timestampJSON(map[string]string{"epoch": "-1"}),
		"epoch 2^53+1":                 timestampJSON(map[string]string{"epoch": "9007199254740993"}),
		"Epoch for epoch":              timestampJSON(map[string]string{"epoch": "", "Epoch": "0"}),
		"Signed beside signed":         timestampJSON(map[string]string{"Signed": "1767225600"}),
		"a bad key":                    timestampJSON(map[string]string{"next-key": "1"}),
		"a bad key inside":             timestampJSON(map[string]string{"manifest": `{"sha256":"` + someSHA + `","version":7,"Epoch":0}`}),
		"a fraction in an unknown key": timestampJSON(map[string]string{"next": "0.5"}),
		"a byte order mark":            "\xef\xbb\xbf" + good,

		"signed twice":         strings.Replace(good, `"signed":1767225600`, `"signed":1767225600,"signed":1767225601`, 1),
		"expires twice":        strings.Replace(good, `"expires":1768435200`, `"expires":1768435200,"expires":1768435200`, 1),
		"manifest twice":       strings.Replace(good, `"manifest":`, `"manifest":{},"manifest":`, 1),
		"version twice":        named(map[string]string{"version": "7,\"version\":8"}),
		"sha256 twice":         named(map[string]string{"sha256": `"` + someSHA + `","sha256":"` + otherSHA + `"`}),
		"an unknown key twice": timestampJSON(map[string]string{"next": `1,"next":1`}),

		"no signed":          timestampJSON(map[string]string{"signed": ""}),
		"signed 0":           timestampJSON(map[string]string{"signed": "0"}),
		"signed -1":          timestampJSON(map[string]string{"signed": "-1"}),
		"signed as text":     timestampJSON(map[string]string{"signed": `"1767225600"`}),
		"signed as a date":   timestampJSON(map[string]string{"signed": `"2026-01-01T00:00:00Z"`}),
		"signed 1.7672256e9": timestampJSON(map[string]string{"signed": "1.7672256e9"}),
		"signed 2^53+1":      timestampJSON(map[string]string{"signed": "9007199254740993"}),
		"Signed for signed":  timestampJSON(map[string]string{"signed": "", "Signed": "1767225600"}),
		"no expires":         timestampJSON(map[string]string{"expires": ""}),
		"expires -1":         timestampJSON(map[string]string{"expires": "-1"}),
		"expires null":       timestampJSON(map[string]string{"expires": "null"}),
		"expires 1e10":       timestampJSON(map[string]string{"expires": "1e10"}),
		"expires 2^53+1":     timestampJSON(map[string]string{"expires": "9007199254740993"}),
		"expires 2^64":       timestampJSON(map[string]string{"expires": "18446744073709551616"}),

		"no manifest":          timestampJSON(map[string]string{"manifest": ""}),
		"manifest null":        timestampJSON(map[string]string{"manifest": "null"}),
		"manifest a number":    timestampJSON(map[string]string{"manifest": "7"}),
		"manifest a hash":      timestampJSON(map[string]string{"manifest": `"` + someSHA + `"`}),
		"manifest an array":    timestampJSON(map[string]string{"manifest": `[{"sha256":"` + someSHA + `","version":7}]`}),
		"no version":           named(map[string]string{"version": ""}),
		"version 0":            named(map[string]string{"version": "0"}),
		"version as text":      named(map[string]string{"version": `"7"`}),
		"version 7.0":          named(map[string]string{"version": "7.0"}),
		"version 2^53+1":       named(map[string]string{"version": "9007199254740993"}),
		"no sha256":            named(map[string]string{"sha256": ""}),
		"sha256 in upper case": named(map[string]string{"sha256": `"` + strings.ToUpper(someSHA) + `"`}),
		"sha256 cut":           named(map[string]string{"sha256": `"` + someSHA[:40] + `"`}),
		"sha256 null":          named(map[string]string{"sha256": "null"}),
		"SHA256 for sha256":    named(map[string]string{"sha256": "", "SHA256": `"` + someSHA + `"`}),
	} {
		if ts, err := decodeTimestamp([]byte(raw)); !errors.Is(err, ErrFormat) {
			t.Errorf("%s: %v (%+v)", name, err, ts)
		}
		if _, _, err := PeekTimestamp([]byte(raw)); !errors.Is(err, ErrFormat) {
			t.Errorf("%s, peeked: %v", name, err)
		}
	}
	// the limit of 4 KiB: at it, and a byte over
	pad := func(size int) []byte {
		raw := timestampJSON(map[string]string{"pad": `""`})
		return []byte(strings.Replace(raw, `"pad":""`, `"pad":"`+strings.Repeat("x", size-len(raw))+`"`, 1))
	}
	if _, _, err := PeekTimestamp(pad(MaxTimestampSize)); err != nil {
		t.Errorf("a timestamp of 4 KiB: %v", err)
	}
	if _, _, err := PeekTimestamp(pad(MaxTimestampSize + 1)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a timestamp of 4 KiB and a byte: %v", err)
	}
}

// the limits of FORMAT.md §7 on a manifest and its signature: at the limit taken, a byte over refused
func TestManifestLimits(t *testing.T) {
	lists := newSigner(t, 1)
	trust := Trust{Epoch: 0, Keys: []minisign.PublicKey{lists.key}}
	pad := func(size int) []byte {
		raw := manifestJSON(map[string]string{"pad": `""`})
		return []byte(strings.Replace(raw, `"pad":""`, `"pad":"`+strings.Repeat("x", size-len(raw))+`"`, 1))
	}
	at := pad(MaxManifestSize)
	if _, err := VerifyManifest(trust, at, []string{lists.sign("ED", at, manifestComment(0, 7))}, nil, Accepted{}); err != nil {
		t.Errorf("a manifest of 1 MiB: %v", err)
	}
	over := pad(MaxManifestSize + 1)
	if _, err := VerifyManifest(trust, over, []string{lists.sign("ED", over, manifestComment(0, 7))}, nil, Accepted{}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a manifest of 1 MiB and a byte: %v", err)
	}
	// a signature file padded to the limit in its untrusted comment, and a byte over
	raw := []byte(manifestJSON(nil))
	sig := lists.sign("ED", raw, manifestComment(0, 7))
	padded := func(size int) string {
		return strings.Replace(sig, "untrusted comment: ", "untrusted comment: "+strings.Repeat("x", size-len(sig)), 1)
	}
	if _, err := VerifyManifest(trust, raw, []string{padded(MaxSignatureSize)}, nil, Accepted{}); err != nil {
		t.Errorf("a signature of 4 KiB: %v", err)
	}
	if _, err := VerifyManifest(trust, raw, []string{padded(MaxSignatureSize + 1)}, nil, Accepted{}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a signature of 4 KiB and a byte: %v", err)
	}
	// the over-long one beside a good one does not spoil it
	if _, err := VerifyManifest(trust, raw, []string{padded(MaxSignatureSize + 1), sig}, nil, Accepted{}); err != nil {
		t.Errorf("a signature over the limit beside a good one: %v", err)
	}
}

// the signature file of a list is read strictly (libcore/minisign's VerifyPrehashed): what the app updates' check
// would pass is refused here
func TestSignatureFileStrict(t *testing.T) {
	lists := newSigner(t, 1)
	trust := Trust{Epoch: 0, Keys: []minisign.PublicKey{lists.key}}
	raw := []byte(manifestJSON(nil))
	sig := lists.sign("ED", raw, manifestComment(0, 7))
	for name, changed := range map[string]string{
		"Windows' line ends":      strings.ReplaceAll(sig, "\n", "\r\n"),
		"no line feed at the end": strings.TrimSuffix(sig, "\n"),
		"a line after":            sig + "\n",
		"a line before":           "\n" + sig,
	} {
		if _, err := VerifyManifest(trust, raw, []string{changed}, nil, Accepted{}); !errors.Is(err, ErrSignature) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCheckFileRefusals(t *testing.T) {
	// refused by what the manifest says of the file, before it is opened: the path leads nowhere
	nowhere := "testdata/no-such-file"
	if err := CheckFile(nowhere, File{Name: "big.srs", Form: FormSRS, SRSVersion: 5, Size: MaxFileSize + 1, SHA256: someSHA}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a file over 32 MiB: %v", err)
	}
	if err := CheckFile(nowhere, File{Name: "new.srs", Form: FormSRS, SRSVersion: 6, Size: 49, SHA256: someSHA}); !errors.Is(err, ErrSRSVersion) {
		t.Errorf("srs_version 6: %v", err)
	}
	if err := CheckFile(nowhere, File{Name: "new.srs", Form: FormSRS, SRSVersion: MaxVersion, Size: 49, SHA256: someSHA}); !errors.Is(err, ErrSRSVersion) {
		t.Errorf("srs_version 2^53: %v", err)
	}
	if err := CheckFile(nowhere, File{Name: "x.srs", Form: FormSRS, SRSVersion: 5, Size: -1, SHA256: someSHA}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("a negative size: %v", err)
	}
	// srs_version 5 and below is read; a text file has none
	r := serverVector(t)
	m, err := VerifyManifest(r.trust, r.manifestRaw, r.manifestSigs, nil, Accepted{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{"ads", "zz.bank"} {
		f, _ := m.Find(tag, FormSRS)
		for _, version := range []uint64{0, 1, 5} {
			f.SRSVersion = version
			if err := CheckFile(r.dir+"/"+f.Name, f); err != nil {
				t.Errorf("%s as srs_version %d: %v", f.Name, version, err)
			}
		}
		f.SRSVersion = 6
		if err := CheckFile(r.dir+"/"+f.Name, f); !errors.Is(err, ErrSRSVersion) {
			t.Errorf("%s as srs_version 6: %v", f.Name, err)
		}
	}
	// a directory is not a file of the manifest
	if err := CheckFile(r.dir, File{Name: "dir", Form: FormText, Size: 0, SHA256: someSHA}); err == nil {
		t.Error("a directory taken for a file")
	}
	// an empty file is a file: the manifest's hash of nothing
	empty := t.TempDir() + "/empty.txt"
	writeFile(t, empty, nil)
	if err := CheckFile(empty, File{Name: "empty.txt", Form: FormText, Size: 0, SHA256: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"}); err != nil {
		t.Errorf("an empty file: %v", err)
	}
	if err := CheckFile(empty, File{Name: "empty.txt", Form: FormText, Size: 0, SHA256: someSHA}); !errors.Is(err, ErrFileHash) {
		t.Errorf("an empty file under another hash: %v", err)
	}
	// the size is held first: a file of another size is not hashed (its hash here would pass)
	one := t.TempDir() + "/one.txt"
	writeFile(t, one, []byte("x"))
	if err := CheckFile(one, File{Name: "one.txt", Form: FormText, Size: 2, SHA256: "2d711642b726b04401627ca9fbac32f5c8530fb1903cc4db02258717921a4881"}); !errors.Is(err, ErrFileSize) {
		t.Errorf("a file of another size with the right hash: %v", err)
	}
}

func TestEntriesDecode(t *testing.T) {
	for name, raw := range map[string]string{
		"none":                      "[]",
		"one":                       "[" + entryJSON(nil) + "]",
		"two":                       "[" + entryJSON(nil) + "," + entryJSON(map[string]string{"id": `"shop"`}) + "]",
		"an unknown key":            "[" + entryJSON(map[string]string{"ios": `[{"bundle":"x"}]`}) + "]",
		"an unknown key inside":     "[" + entryJSON(map[string]string{"android": `[{"cert_sha256":["` + someSHA + `"],"package":"a.b","min_version":3}]`}) + "]",
		"no packages":               "[" + entryJSON(map[string]string{"android": "[]"}) + "]",
		"two certificates":          "[" + entryJSON(map[string]string{"android": `[{"cert_sha256":["` + someSHA + `","` + otherSHA + `"],"package":"a.b"}]`}) + "]",
		"whitespace":                " [\n" + entryJSON(nil) + "\n]",
		"id written with an escape": strings.Replace("["+entryJSON(nil)+"]", `"id":`, `"\u0069d":`, 1),
	} {
		entries, err := ParseEntries([]byte(raw))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for _, e := range entries {
			if e.Android == nil || e.CDN == nil || e.CIDR == nil || e.CNAME == nil || e.Suffixes == nil || e.Windows == nil {
				t.Errorf("%s: a nil array in %+v", name, e)
			}

		}
	}
	one := func(changes map[string]string) string { return "[" + entryJSON(changes) + "]" }
	app := func(changes map[string]string) string {
		return one(map[string]string{"android": "[" + keyed(map[string]string{"cert_sha256": `["` + someSHA + `"]`, "package": `"a.b"`}, changes) + "]"})
	}
	for name, raw := range map[string]string{
		"empty":                        "",
		"not JSON":                     "records",
		"an object":                    entryJSON(nil),
		"null":                         "null",
		"bytes after":                  one(nil) + "]",
		"a second array after":         one(nil) + one(nil),
		"a line feed after":            one(nil) + "\n",
		"a lone surrogate in a name":   one(map[string]string{"name": `"Bank \ud83d"`}),
		"id beside an escaped id":      one(map[string]string{"\\u0069d": `"shop"`}),
		"a number with a leading zero": one(map[string]string{"rank": "01"}),
		"nested too deep":              one(map[string]string{"next": strings.Repeat("[", maxDepth-1) + strings.Repeat("]", maxDepth-1)}),
		"not UTF-8":                    one(map[string]string{"name": "\"\xff\""}),
		"a record a string":            `["bank"]`,
		"a record null":                `[null]`,
		"ID beside id":                 one(map[string]string{"ID": `"other"`}),
		"Android beside android":       one(map[string]string{"Android": `[{"package":"evil.app"}]`}),
		"a bad key":                    one(map[string]string{"min-version": "1"}),
		"a bad key in a package":       app(map[string]string{"minVersion": "1"}),
		"a fraction in an unknown key": one(map[string]string{"weight": "0.5"}),
		"a negative number":            one(map[string]string{"rank": "-1"}),
		"a byte order mark":            "\xef\xbb\xbf" + one(nil),
		"id twice":                     one(map[string]string{"id": `"bank","id":"shop"`}),
		"android twice":                one(map[string]string{"android": `[],"android":[]`}),
		"package twice":                app(map[string]string{"package": `"a.b","package":"c.d"`}),
		"an unknown key twice":         one(map[string]string{"ios": `1,"ios":2`}),
		"no id":                        one(map[string]string{"id": ""}),
		"an empty id":                  one(map[string]string{"id": `""`}),
		"id a number":                  one(map[string]string{"id": "1"}),
		"no name":                      one(map[string]string{"name": ""}),
		"name null":                    one(map[string]string{"name": "null"}),
		"no android":                   one(map[string]string{"android": ""}),
		"android null":                 one(map[string]string{"android": "null"}),
		"android an object":            one(map[string]string{"android": "{}"}),
		"a package a string":           one(map[string]string{"android": `["a.b"]`}),
		"no package":                   app(map[string]string{"package": ""}),
		"an empty package":             app(map[string]string{"package": `""`}),
		"package null":                 app(map[string]string{"package": "null"}),
		"Package for package":          app(map[string]string{"package": "", "Package": `"a.b"`}),
		// "cert_sha256 … sorted, non-empty": a package without a certificate is any app of that name
		"no certificates":               app(map[string]string{"cert_sha256": ""}),
		"an empty list of certificates": app(map[string]string{"cert_sha256": "[]"}),
		"certificates null":             app(map[string]string{"cert_sha256": "null"}),
		"a certificate alone":           app(map[string]string{"cert_sha256": `"` + someSHA + `"`}),
		"a certificate in upper case":   app(map[string]string{"cert_sha256": `["` + strings.ToUpper(someSHA) + `"]`}),
		"a certificate with colons":     app(map[string]string{"cert_sha256": `["AA:BB:CC"]`}),
		"a certificate cut":             app(map[string]string{"cert_sha256": `["` + someSHA[:40] + `"]`}),
		"a certificate a number":        app(map[string]string{"cert_sha256": `[1]`}),
		"Cert_SHA256 for cert_sha256":   app(map[string]string{"cert_sha256": "", "Cert_SHA256": `["` + someSHA + `"]`}),
		"no cdn":                        one(map[string]string{"cdn": ""}),
		"cdn null":                      one(map[string]string{"cdn": "null"}),
		"no cidr":                       one(map[string]string{"cidr": ""}),
		"cidr a string":                 one(map[string]string{"cidr": `"192.0.2.0/24"`}),
		"no cname":                      one(map[string]string{"cname": ""}),
		"no suffixes":                   one(map[string]string{"suffixes": ""}),
		"a number among suffixes":       one(map[string]string{"suffixes": `["bank.example",1]`}),
		"null among suffixes":           one(map[string]string{"suffixes": `[null]`}),
		"no windows":                    one(map[string]string{"windows": ""}),
		"windows an object":             one(map[string]string{"windows": `{}`}),
		"the second record bad":         "[" + entryJSON(nil) + "," + entryJSON(map[string]string{"id": ""}) + "]",
	} {
		if entries, err := ParseEntries([]byte(raw)); !errors.Is(err, ErrFormat) {
			t.Errorf("%s: %v (%+v)", name, err, entries)
		}
	}
	if _, err := ParseEntries(make([]byte, MaxFileSize+1)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("records over 32 MiB: %v", err)
	}
}

// 2^53 and its neighbours, read as written: the integers never pass through a float64
func TestIntegersExact(t *testing.T) {
	for text, want := range map[string]uint64{
		"1": 1, "9007199254740991": 1<<53 - 1, "9007199254740992": 1 << 53, "4503599627370497": 1<<52 + 1,
	} {
		m, err := decodeManifest([]byte(manifestJSON(map[string]string{"version": text})))
		if err != nil || m.Version != want || fmt.Sprint(m.Version) != text {
			t.Errorf("version %s: %v %v", text, m, err)
		}
	}
}
