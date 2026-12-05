package nikorules

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	shaA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaD = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
)

func codes(warnings []Warning) []string {
	var out []string
	for _, w := range warnings {
		out = append(out, w.Code)
	}
	return out
}

// The field of rules-v1 §5 as the specification writes it, and as the node record keeps it (without white space).
func TestParseFieldExample(t *testing.T) {
	text := `{"v": 1, "preset": "ru",
  "timestamp": {"signed": 1767225600, "path": "/rules/v1/t/1767225600.json", "sig": "/rules/v1/t/1767225600.json.minisig"},
  "manifest": {"version": 1042, "sha256": "` + shaA + `", "path": "/rules/v1/m/1042.json", "sig": "/rules/v1/m/1042.json.352369B3BF839B6E.minisig"},
  "sets": [
    {"tag": "ads", "sha256": "` + shaA + `", "size": 90211, "path": "/rules/v1/` + shaA + `.srs"},
    {"tag": "own:office", "sha256": "` + shaD + `", "size": 1180, "path": "/rules/v1/` + shaD + `.txt", "own": true}],
  "enforce": [
    {"set": "ads", "action": "block"},
    {"set": "ru-inside-only", "action": "relay", "relay": "r1", "fallback": "none", "adaptive": false},
    {"set": "own:office", "action": "direct"}]}`
	want := &Field{V: 1, Preset: "ru",
		Timestamp: &FieldTimestamp{Signed: 1767225600, Path: "/rules/v1/t/1767225600.json", Sig: "/rules/v1/t/1767225600.json.minisig"},
		Manifest:  &FieldManifest{Version: 1042, SHA256: shaA, Path: "/rules/v1/m/1042.json", Sig: "/rules/v1/m/1042.json.352369B3BF839B6E.minisig"},
		Sets: []FieldSet{
			{Tag: "ads", SHA256: shaA, Size: 90211, Path: "/rules/v1/" + shaA + ".srs"},
			{Tag: "own:office", SHA256: shaD, Size: 1180, Path: "/rules/v1/" + shaD + ".txt", Own: true},
		},
		Enforce: []EnforceRule{
			{Set: "ads", Action: ActionBlock},
			{Set: "ru-inside-only", Action: ActionRelay, Relay: "r1", Fallback: FallbackNone},
			{Set: "own:office", Action: ActionDirect},
		},
	}
	compact := strings.NewReplacer("\n", "", " ", "").Replace(text)
	for _, input := range []string{text, compact} {
		got, warnings := ParseField([]byte(input))
		if !reflect.DeepEqual(got, want) || warnings != nil {
			t.Errorf("got %+v, warnings %+v", got, warnings)
		}
	}
	// the mirror off: the hint alone
	got, warnings := ParseField([]byte(`{"v":1,"preset":"ru"}`))
	if !reflect.DeepEqual(got, &Field{V: 1, Preset: "ru"}) || warnings != nil {
		t.Errorf("the preset alone: %+v, %+v", got, warnings)
	}
}

// No field, and the fields that are skipped whole: another v ("Неизвестную v клиент пропускает целиком"), which is
// anything but the integer 1 in the member "v"; not an object; over the bound.
func TestParseFieldSkippedWhole(t *testing.T) {
	for _, input := range []string{"", "  ", "null"} {
		if f, warnings := ParseField([]byte(input)); f != nil || warnings != nil {
			t.Errorf("%q: %+v, %+v", input, f, warnings)
		}
	}
	rest := `,"preset":"ru","enforce":[{"set":"ads","action":"block"}]}`
	for input, code := range map[string]string{
		`{"v":2` + rest:              WarnFieldVersion,
		`{"v":0` + rest:              WarnFieldVersion,
		`{"v":"1"` + rest:            WarnFieldVersion,
		`{"v":1.0` + rest:            WarnFieldVersion,
		`{"v":1e0` + rest:            WarnFieldVersion,
		`{"v":-1` + rest:             WarnFieldVersion,
		`{"v":true` + rest:           WarnFieldVersion,
		`{"v":[1]` + rest:            WarnFieldVersion,
		`{"v":null` + rest:           WarnFieldVersion,
		`{"V":1` + rest:              WarnFieldVersion,
		`{"preset":"ru"}`:            WarnFieldVersion,
		`{"v":18446744073709551617}`: WarnFieldVersion,
		`[{"v":1}]`:                  WarnFieldMalformed,
		`"v"`:                        WarnFieldMalformed,
		`7`:                          WarnFieldMalformed,
		`{"v":1`:                     WarnFieldMalformed,
		`{"v":1}{"v":1}`:             WarnFieldMalformed,
		`{"v":1,}`:                   WarnFieldMalformed,
		`{"v":01}`:                   WarnFieldMalformed,
		`{"v":1,"x":"` + strings.Repeat("a", MaxFieldSize) + `"}`: WarnFieldTooLarge,
	} {
		f, warnings := ParseField([]byte(input))
		if f != nil || len(warnings) != 1 || warnings[0].Code != code {
			t.Errorf("%.40q: %+v, %+v, want %s", input, f, warnings, code)
		}
	}
	// the bound itself is read
	most := `{"v":1,"x":"` + strings.Repeat("a", MaxFieldSize-len(`{"v":1,"x":""}`)) + `"}`
	if f, warnings := ParseField([]byte(most)); len(most) != MaxFieldSize || f == nil || warnings != nil {
		t.Errorf("a field of the bound: %+v, %+v", f, warnings)
	}
}

func TestFieldPath(t *testing.T) {
	for path, want := range map[string]bool{
		"/rules/v1/" + shaA + ".srs":                     true,
		"/rules/v1/t/1767225600.json":                    true,
		"/rules/v1/m/1042.json.minisig":                  true,
		"/rules/v1/m/1042.json.352369B3BF839B6E.minisig": true,
		"/rules/v1/a_b-c.D":                              true,
		"/rules/v1/":                                     false,
		"/rules/v1":                                      false,
		"":                                               false,
		"/rules/v2/x.srs":                                false,
		"/app/v1/x.apk":                                  false,
		"rules/v1/x.srs":                                 false,
		"//rules/v1/x.srs":                               false,
		"https://node.example/rules/v1/x.srs":            false,
		"//other.example/rules/v1/x.srs":                 false,
		"/rules/v1/../sub/v1":                            false,
		"/rules/v1/a/../b":                               false,
		"/rules/v1/a..b":                                 false,
		"/rules/v1/.":                                    false,
		"/rules/v1/./x.srs":                              false,
		"/rules/v1/m/.":                                  false,
		"/rules/v1/.x":                                   true,
		"/rules/v1//x.srs":                               false,
		"/rules/v1/a//b":                                 false,
		"/rules/v1/x/":                                   false,
		"/rules/v1/x.srs?a=1":                            false,
		"/rules/v1/x.srs#f":                              false,
		"/rules/v1/x%2e%2e/y":                            false,
		"/rules/v1/x y":                                  false,
		"/rules/v1/x\\y":                                 false,
		"/rules/v1/x@y":                                  false,
		"/rules/v1/x:y":                                  false,
		"/rules/v1/x\ny":                                 false,
		"/rules/v1/x\x00y":                               false,
		"/rules/v1/я":                                    false,
		"/rules/v1/" + strings.Repeat("a", MaxFieldPath-len("/rules/v1/")):   true,
		"/rules/v1/" + strings.Repeat("a", MaxFieldPath-len("/rules/v1/")+1): false,
	} {
		if got := fieldPath(path); got != want {
			t.Errorf("%.60q: %v, want %v", path, got, want)
		}
	}
}

func TestFieldTag(t *testing.T) {
	for tag, want := range map[string]bool{
		"ads": true, "ru-blocked": true, "ru.signal": true, "global.tracker": true, "country-ru": true, "a": true,
		"0-9": true, "ru.bank.cards": true,
		"": false, "Ads": false, "ru_blocked": false, ".ads": false, "ads.": false, "ru..bank": false,
		"ads.srs": false, "ads.txt": false, "ads.entries": false, "a/b": false, "own:office": false, "a b": false,
		"я": false, "..": false, "a\x00": false,
		strings.Repeat("a", maxFieldTag):   true,
		strings.Repeat("a", maxFieldTag+1): false,
	} {
		if got := fieldTag(tag); got != want {
			t.Errorf("%.40q: %v, want %v", tag, got, want)
		}
	}
}

// An integer is read by its digits, up to 2^53: the number after it is not that number, and nothing that is not a
// plain integer is one.
func TestFieldIntegersAreExact(t *testing.T) {
	manifest := func(version string) string {
		return `{"v":1,"manifest":{"version":` + version + `,"sha256":"` + shaA + `","path":"/rules/v1/m/1.json","sig":"/rules/v1/m/1.json.352369B3BF839B6E.minisig"}}`
	}
	for version, want := range map[string]uint64{
		"1": 1, "1042": 1042, "9007199254740991": 9007199254740991, "9007199254740992": 9007199254740992,
		"9007199254740993": 0, "18446744073709551615": 0, "18446744073709551616": 0, "0": 0, "-1": 0, "1.0": 0,
		"1e3": 0, "1E3": 0, `"1042"`: 0, "true": 0, "null": 0, "[1]": 0, "1042.5": 0,
	} {
		f, warnings := ParseField([]byte(manifest(version)))
		if f == nil {
			t.Fatalf("%s: no field", version)
		}
		if want == 0 {
			if f.Manifest != nil || !reflect.DeepEqual(codes(warnings), []string{WarnManifest}) {
				t.Errorf("%s: %+v, %+v", version, f.Manifest, warnings)
			}
		} else if f.Manifest == nil || f.Manifest.Version != want || warnings != nil {
			t.Errorf("%s: %+v, %+v", version, f.Manifest, warnings)
		}
	}
	set := func(size string) string {
		return `{"v":1,"sets":[{"tag":"ads","sha256":"` + shaA + `","size":` + size + `,"path":"/rules/v1/a.srs"}]}`
	}
	for size, want := range map[string]int64{
		"1": 1, "33554432": MaxFileSize, "33554433": 0, "0": 0, "-5": 0, "1.5": 0, `"90211"`: 0, "9007199254740993": 0,
	} {
		f, warnings := ParseField([]byte(set(size)))
		if want == 0 {
			if len(f.Sets) != 0 || !reflect.DeepEqual(codes(warnings), []string{WarnSet}) {
				t.Errorf("size %s: %+v, %+v", size, f.Sets, warnings)
			}
		} else if len(f.Sets) != 1 || f.Sets[0].Size != want || warnings != nil {
			t.Errorf("size %s: %+v, %+v", size, f.Sets, warnings)
		}
	}
}

// What is wrong with one element leaves that element out, with a warning, and the rest stays.
func TestParseFieldLeavesOutWhatDoesNotRead(t *testing.T) {
	good := `{"tag":"ads","sha256":"` + shaA + `","size":90211,"path":"/rules/v1/a.srs"}`
	set := func(members string) string { return `{"v":1,"sets":[` + members + `,` + good + `]}` }
	for members, code := range map[string]string{
		`7`: WarnSet,
		`{"sha256":"` + shaA + `","size":1,"path":"/rules/v1/a.srs"}`:                             WarnSet,
		`{"tag":7,"sha256":"` + shaA + `","size":1,"path":"/rules/v1/a.srs"}`:                     WarnSet,
		`{"tag":"Ru","sha256":"` + shaA + `","size":1,"path":"/rules/v1/a.srs"}`:                  WarnSet,
		`{"tag":"ru.srs","sha256":"` + shaA + `","size":1,"path":"/rules/v1/a.srs"}`:              WarnSet,
		`{"tag":"ru","sha256":"` + strings.ToUpper(shaA) + `","size":1,"path":"/rules/v1/a.srs"}`: WarnSet,
		`{"tag":"ru","sha256":"aa","size":1,"path":"/rules/v1/a.srs"}`:                            WarnSet,
		`{"tag":"ru","sha256":"` + shaA + `","path":"/rules/v1/a.srs"}`:                           WarnSet,
		`{"tag":"ru","sha256":"` + shaA + `","size":1}`:                                           WarnSet,
		`{"tag":"ru","sha256":"` + shaA + `","size":1,"path":"/sub/v1"}`:                          WarnSet,
		`{"tag":"ru","sha256":"` + shaA + `","size":1,"path":"/rules/v1/a.srs","own":"true"}`:     WarnSet,
		`{"tag":"ru","sha256":"` + shaA + `","size":1,"path":"/rules/v1/a.srs","own":1}`:          WarnSet,
		// own and the prefix go together, either way
		`{"tag":"office","sha256":"` + shaA + `","size":1,"path":"/rules/v1/a.srs","own":true}`:      ReasonOwnTag,
		`{"tag":"own:office","sha256":"` + shaA + `","size":1,"path":"/rules/v1/a.srs"}`:             ReasonOwnTag,
		`{"tag":"own:office","sha256":"` + shaA + `","size":1,"path":"/rules/v1/a.srs","own":false}`: ReasonOwnTag,
		`{"tag":"own:Office","sha256":"` + shaA + `","size":1,"path":"/rules/v1/a.srs","own":true}`:  WarnSet,
		`{"tag":"own:","sha256":"` + shaA + `","size":1,"path":"/rules/v1/a.srs","own":true}`:        WarnSet,
		`{"tag":"own:own:x","sha256":"` + shaA + `","size":1,"path":"/rules/v1/a.srs","own":true}`:   WarnSet,
		`{"tag":"own:../x","sha256":"` + shaA + `","size":1,"path":"/rules/v1/a.srs","own":true}`:    WarnSet,
	} {
		f, warnings := ParseField([]byte(set(members)))
		if f == nil || len(f.Sets) != 1 || f.Sets[0].Tag != "ads" || !reflect.DeepEqual(codes(warnings), []string{code}) {
			t.Errorf("%.70s: %+v, %+v, want %s", members, f, warnings, code)
		}
	}
	// the same tag twice: the first stays
	f, warnings := ParseField([]byte(`{"v":1,"sets":[` + good + `,` + strings.Replace(good, "90211", "5", 1) + `]}`))
	if len(f.Sets) != 1 || f.Sets[0].Size != 90211 || !reflect.DeepEqual(codes(warnings), []string{WarnDuplicateSet}) {
		t.Errorf("a tag twice: %+v, %+v", f.Sets, warnings)
	}

	// an element of enforce[] that does not read stays in its place, with what of it reads: it is never applied, it
	// is shown, and a direct rule after it waits for it
	rule := func(members string) string {
		return `{"v":1,"enforce":[` + members + `,{"set":"country-ru","action":"direct"}]}`
	}
	manifest := &Manifest{Version: 1, Files: []File{
		{Name: "ads.srs", Tag: "ads", Form: FormSRS, Kind: KindAds},
		{Name: "country-ru.srs", Tag: "country-ru", Form: FormSRS, Kind: KindCountry},
	}}
	have := Have{Sets: map[string]HaveSet{"ads": {Path: "/data/ads.srs", Kinds: 1}, "country-ru": {Path: "/data/ru.srs", Kinds: 2}}}
	for members, want := range map[string]EnforceRule{
		`7`:                                    {},
		`[]`:                                   {},
		`null`:                                 {},
		`{"action":"block"}`:                   {Action: ActionBlock},
		`{"set":7,"action":"block"}`:           {Action: ActionBlock},
		`{"set":"a/b","action":"block"}`:       {Action: ActionBlock},
		`{"set":"a b","action":"node"}`:        {Action: ActionNode},
		`{"set":"own:","action":"block"}`:      {Set: "own:", Action: ActionBlock},
		`{"set":"Ads","action":"block"}`:       {Set: "Ads", Action: ActionBlock},
		`{"set":"own:Office","action":"node"}`: {Set: "own:Office", Action: ActionNode},
		`{"set":"` + strings.Repeat("a", maxFieldTag+1) + `","action":"block"}`: {Action: ActionBlock},
		`{"set":"ads"}`:                  {Set: "ads"},
		`{"set":"ads","action":7}`:       {Set: "ads"},
		`{"set":"ads","action":"Block"}`: {Set: "ads"},
		`{"set":"ads","action":""}`:      {Set: "ads"},
		`{"set":"ads","action":"a b"}`:   {Set: "ads"},
		`{"set":"ads","action":"` + strings.Repeat("a", maxFieldWord+1) + `"}`: {Set: "ads"},
		`{"Set":"ads","Action":"block"}`:                                       {},
	} {
		f, warnings := ParseField([]byte(rule(members)))
		if f == nil || !reflect.DeepEqual(f.Enforce, []EnforceRule{want, {Set: "country-ru", Action: ActionDirect}}) ||
			len(warnings) == 0 || slices.ContainsFunc(codes(warnings), func(code string) bool { return code != WarnRule }) {
			t.Errorf("%.60s: %+v, %+v", members, f, warnings)
			continue
		}
		plan := resolve(f, manifest, have, nil)
		if first, direct := plan.Rules[0], plan.Rules[1]; first.Do != DoNone || first.State == StateOK ||
			direct.Do != DoNone || direct.Reason != ReasonDirectWaits {
			t.Errorf("%.60s: %+v", members, plan.Rules)
		}
	}

	// a reference that does not read is left out, and the sets and the rules stay
	for members, code := range map[string]string{
		`"timestamp":7`: WarnTimestamp,
		`"timestamp":{"signed":0,"path":"/rules/v1/t/1.json","sig":"/rules/v1/t/1.json.minisig"}`:             WarnTimestamp,
		`"timestamp":{"signed":1,"path":"/t/1.json","sig":"/rules/v1/t/1.json.minisig"}`:                      WarnTimestamp,
		`"timestamp":{"signed":1,"path":"/rules/v1/t/1.json","sig":"https://x.example/rules/v1/t/1.minisig"}`: WarnTimestamp,
		`"timestamp":{"signed":1,"path":"/rules/v1/t/1.json"}`:                                                WarnTimestamp,
		`"manifest":[]`: WarnManifest,
		`"manifest":{"version":1,"sha256":"x","path":"/rules/v1/m/1.json","sig":"/rules/v1/m/1.json.minisig"}`:     WarnManifest,
		`"manifest":{"version":1,"sha256":"` + shaA + `","sig":"/rules/v1/m/1.json.minisig"}`:                      WarnManifest,
		`"manifest":{"version":1,"sha256":"` + shaA + `","path":"../m/1.json","sig":"/rules/v1/m/1.json.minisig"}`: WarnManifest,
		`"sets":{}`:    WarnSet,
		`"enforce":{}`: WarnRule,
	} {
		f, warnings := ParseField([]byte(`{"v":1,"preset":"ir",` + members + `}`))
		if f == nil || f.Preset != "ir" || f.Timestamp != nil || f.Manifest != nil ||
			!reflect.DeepEqual(codes(warnings), []string{code}) {
			t.Errorf("%.60s: %+v, %+v, want %s", members, f, warnings, code)
		}
	}
}

// The manifest's reference: sig is the signature the node verified, in the per-key form of the manifest's own path
// and no other (rules-v1 §5). The plain <path>.minisig, which no reader looks for and a node does not serve, is not
// taken, with a warning, and nor is anything else; the reference stands without a sig, since the client derives
// <path>.<KEYID>.minisig for the keys it trusts and fetches nothing by sig.
func TestParseFieldManifestSig(t *testing.T) {
	const path = "/rules/v1/m/1042.json"
	for sig, want := range map[string]string{
		`,"sig":"` + path + `.352369B3BF839B6E.minisig"`: path + ".352369B3BF839B6E.minisig",
		`,"sig":"` + path + `.2B1864395E91D0CF.minisig"`: path + ".2B1864395E91D0CF.minisig",
		``:                              "",
		`,"sig":"` + path + `.minisig"`: "warn",
		`,"sig":"` + path + `.352369b3bf839b6e.minisig"`:                  "warn",
		`,"sig":"` + path + `.352369B3BF839B6.minisig"`:                   "warn",
		`,"sig":"` + path + `.352369B3BF839B6E0.minisig"`:                 "warn",
		`,"sig":"` + path + `.352369B3BF839B6G.minisig"`:                  "warn",
		`,"sig":"` + path + `.352369B3BF839B6E.sig"`:                      "warn",
		`,"sig":"` + path + `.352369B3BF839B6E.minisig.minisig"`:          "warn",
		`,"sig":"/rules/v1/m/1043.json.352369B3BF839B6E.minisig"`:         "warn",
		`,"sig":"/rules/v1/m/../m/1042.json.352369B3BF839B6E.minisig"`:    "warn",
		`,"sig":"https://x.example` + path + `.352369B3BF839B6E.minisig"`: "warn",
		`,"sig":""`:   "warn",
		`,"sig":null`: "warn",
		`,"sig":7`:    "warn",
	} {
		f, warnings := ParseField([]byte(`{"v":1,"manifest":{"version":1042,"sha256":"` + shaA + `","path":"` + path + `"` + sig + `}}`))
		var codesWant []string
		if want == "warn" {
			want, codesWant = "", []string{WarnManifest}
		}
		reference := &FieldManifest{Version: 1042, SHA256: shaA, Path: path, Sig: want}
		if f == nil || !reflect.DeepEqual(f.Manifest, reference) || !reflect.DeepEqual(codes(warnings), codesWant) {
			t.Errorf("%s: %+v, %+v", sig, f, warnings)
		}
	}
}

// A node's own sets (the spec's owner, 2026-12-05): text the client builds a rule-set from, so the item's path is
// /rules/v1/<its sha256>.txt and nothing else; the tag own:[a-z0-9][a-z0-9-]{0,31}; an empty one is a set; each up
// to 256 KiB; 16 of them and 1 MiB in all, or none of them.
func TestParseFieldOwnSets(t *testing.T) {
	item := func(tag, sha string, size int, path string) string {
		if path == "" {
			path = "/rules/v1/" + sha + ".txt"
		}
		return `{"tag":"` + tag + `","own":true,"sha256":"` + sha + `","size":` + strconv.Itoa(size) + `,"path":"` + path + `"}`
	}
	list := `{"tag":"ads","sha256":"` + shaA + `","size":90211,"path":"/rules/v1/` + shaA + `.srs"}`
	parse := func(items ...string) (*Field, []string) {
		f, warnings := ParseField([]byte(`{"v":1,"sets":[` + strings.Join(append(items, list), ",") + `]}`))
		if f == nil {
			t.Fatal("no field")
		}
		return f, codes(warnings)
	}
	// one that reads, an empty one among them
	for _, good := range []string{
		item("own:office", shaD, 1180, ""), item("own:office", shaD, 0, ""), item("own:office", shaD, MaxOwnSetSize, ""),
		item("own:0", shaD, 1, ""), item("own:a-b-", shaD, 1, ""), item("own:"+strings.Repeat("n", 32), shaD, 1, ""),
	} {
		if f, warnings := parse(good); len(f.Sets) != 2 || !f.Sets[0].Own || warnings != nil {
			t.Errorf("%.60s: %+v, %+v", good, f.Sets, warnings)
		}
	}
	// one that does not: left out, the lists' set stays
	for bad, code := range map[string]string{
		item("own:Office", shaD, 1, ""):                                                    WarnSet,
		item("own:-office", shaD, 1, ""):                                                   WarnSet,
		item("own:a.b", shaD, 1, ""):                                                       WarnSet,
		item("own:a_b", shaD, 1, ""):                                                       WarnSet,
		item("own:a:b", shaD, 1, ""):                                                       WarnSet,
		item("own:", shaD, 1, ""):                                                          WarnSet,
		item("own:"+strings.Repeat("n", 33), shaD, 1, ""):                                  WarnSet,
		item("own:office", shaD, MaxOwnSetSize+1, ""):                                      WarnOwnLimit,
		item("own:office", shaD, 1, "/rules/v1/"+shaD+".srs"):                              WarnSet,
		item("own:office", shaD, 1, "/rules/v1/"+shaA+".txt"):                              WarnSet,
		item("own:office", shaD, 1, "/rules/v1/own/"+shaD+".txt"):                          WarnSet,
		item("own:office", shaD, 1, "/rules/v1/"+shaD+".txt.txt"):                          WarnSet,
		item("own:office", shaD, 1, "/rules/v1/"+shaD):                                     WarnSet,
		item("office", shaD, 1, ""):                                                        ReasonOwnTag,
		strings.Replace(item("own:office", shaD, 1, ""), `"own":true,`, ``, 1):             ReasonOwnTag,
		strings.Replace(item("own:office", shaD, 1, ""), `"own":true,`, `"own":false,`, 1): ReasonOwnTag,
		// a set of the lists is never of no bytes
		strings.Replace(list, `"size":90211`, `"size":0`, 1): WarnSet,
	} {
		f, warnings := parse(bad)
		if len(f.Sets) != 1 || f.Sets[0].Tag != "ads" || !reflect.DeepEqual(warnings, []string{code}) {
			t.Errorf("%.70s: %+v, %+v, want %s", bad, f.Sets, warnings, code)
		}
	}
	// 16 are taken, of 17 none; the lists' sets stay either way
	var many []string
	for i := 0; i < MaxOwnSets; i++ {
		many = append(many, item("own:s"+strconv.Itoa(i), shaD, 100, ""))
	}
	if f, warnings := parse(many...); len(f.Sets) != MaxOwnSets+1 || warnings != nil {
		t.Errorf("%d own sets: %d sets, %+v", MaxOwnSets, len(f.Sets), warnings)
	}
	many = append(many, item("own:one-more", shaD, 100, ""))
	if f, warnings := parse(many...); len(f.Sets) != 1 || f.Sets[0].Tag != "ads" || !reflect.DeepEqual(warnings, []string{WarnOwnLimit}) {
		t.Errorf("%d own sets: %+v, %+v", MaxOwnSets+1, f.Sets, warnings)
	}
	// 1 MiB in all is taken, a byte more is not; one left out for itself is not counted
	four := []string{item("own:a", shaD, MaxOwnSetSize, ""), item("own:b", shaD, MaxOwnSetSize, ""),
		item("own:c", shaD, MaxOwnSetSize, ""), item("own:d", shaD, MaxOwnSetSize, "")}
	if f, warnings := parse(four...); len(f.Sets) != 5 || warnings != nil {
		t.Errorf("1 MiB of own sets: %d sets, %+v", len(f.Sets), warnings)
	}
	if f, warnings := parse(append(four, item("own:e", shaD, MaxOwnSetSize+1, ""))...); len(f.Sets) != 5 ||
		!reflect.DeepEqual(warnings, []string{WarnOwnLimit}) {
		t.Errorf("1 MiB and one too large: %d sets, %+v", len(f.Sets), warnings)
	}
	if f, warnings := parse(append(four, item("own:e", shaD, 1, ""))...); len(f.Sets) != 1 ||
		!reflect.DeepEqual(warnings, []string{WarnOwnLimit}) {
		t.Errorf("1 MiB and a byte: %+v, %+v", f.Sets, warnings)
	}
}

// The preset is a hint of ru, cn or ir: another code is none, and no warning.
func TestParseFieldPreset(t *testing.T) {
	for preset, want := range map[string]string{
		`"ru"`: "ru", `"cn"`: "cn", `"ir"`: "ir", `"us"`: "", `"RU"`: "", `""`: "", `7`: "", `null`: "", `["ru"]`: "",
	} {
		f, warnings := ParseField([]byte(`{"v":1,"preset":` + preset + `}`))
		if f == nil || f.Preset != want || warnings != nil {
			t.Errorf("%s: %+v, %+v", preset, f, warnings)
		}
	}
}

// A rule keeps an action this client does not know; relay, fallback and adaptive are the action relay's alone.
func TestParseFieldRules(t *testing.T) {
	f, warnings := ParseField([]byte(`{"v":1,"later":[1,{"x":null}],"enforce":[
		{"set":"ads","action":"mirror","relay":"r1","fallback":"node","adaptive":true},
		{"set":"ads","action":"block","relay":"r1","fallback":"node","adaptive":true,"later":7},
		{"set":"ru-inside-only","action":"relay","relay":"r1"},
		{"set":"ru-inside-only","action":"relay","relay":"r1","fallback":"node","adaptive":true},
		{"set":"ru-inside-only","action":"relay","relay":"r1","fallback":"direct","adaptive":"true"},
		{"set":"ru-inside-only","action":"relay","relay":"r1","fallback":"NODE","adaptive":1},
		{"set":"ru-inside-only","action":"relay","relay":"r1","fallback":["node"]},
		{"set":"own:office","action":"direct"},
		{"set":"ru-inside-only","action":"relay","relay":"реле 1","fallback":"node"}]}`))
	want := []EnforceRule{
		{Set: "ads", Action: "mirror"},
		{Set: "ads", Action: ActionBlock},
		{Set: "ru-inside-only", Action: ActionRelay, Relay: "r1", Fallback: FallbackNone},
		{Set: "ru-inside-only", Action: ActionRelay, Relay: "r1", Fallback: FallbackNode, Adaptive: true},
		{Set: "ru-inside-only", Action: ActionRelay, Relay: "r1", Fallback: FallbackNone},
		{Set: "ru-inside-only", Action: ActionRelay, Relay: "r1", Fallback: FallbackNone},
		{Set: "ru-inside-only", Action: ActionRelay, Relay: "r1", Fallback: FallbackNone},
		{Set: "own:office", Action: ActionDirect},
		{Set: "ru-inside-only", Action: ActionRelay, Relay: "реле 1", Fallback: FallbackNode},
	}
	if f == nil || !reflect.DeepEqual(f.Enforce, want) || warnings != nil {
		t.Errorf("got %+v, %+v", f, warnings)
	}
	// a relay rule that names no relay stays, to fall back: left out, its traffic would go by the user's rules
	for _, relay := range []string{``, `"relay":7,`, `"relay":"",`, `"relay":"a\u0000b",`, `"relay":"a‮b",`,
		`"relay":"` + strings.Repeat("r", maxFieldWord+1) + `",`} {
		f, warnings := ParseField([]byte(`{"v":1,"enforce":[{"set":"ru-inside-only","action":"relay",` + relay + `"fallback":"node"}]}`))
		want := []EnforceRule{{Set: "ru-inside-only", Action: ActionRelay, Fallback: FallbackNode}}
		if f == nil || !reflect.DeepEqual(f.Enforce, want) || !reflect.DeepEqual(codes(warnings), []string{WarnRule}) {
			t.Errorf("%.30s: %+v, %+v", relay, f, warnings)
		}
	}
}

// sets[] and enforce[] are read up to their bounds; the rest is left out with one warning each.
func TestParseFieldBounds(t *testing.T) {
	var sets, rules []string
	for i := 0; i <= MaxFieldSets; i++ {
		sets = append(sets, `{"tag":"s`+strconv.Itoa(i)+`","sha256":"`+shaA+`","size":1,"path":"/rules/v1/a.srs"}`)
	}
	for i := 0; i <= MaxFieldRules; i++ {
		rules = append(rules, `{"set":"s`+strconv.Itoa(i)+`","action":"block"}`)
	}
	text := `{"v":1,"sets":[` + strings.Join(sets, ",") + `],"enforce":[` + strings.Join(rules, ",") + `]}`
	if len(text) > MaxFieldSize {
		t.Fatalf("the field of the test is %d bytes", len(text))
	}
	f, warnings := ParseField([]byte(text))
	if f == nil || len(f.Sets) != MaxFieldSets || len(f.Enforce) != MaxFieldRules ||
		!reflect.DeepEqual(codes(warnings), []string{WarnTooMany, WarnTooMany}) {
		t.Fatalf("%d sets, %d rules, %+v", len(f.Sets), len(f.Enforce), warnings)
	}
	// the first ones, in order
	if f.Sets[MaxFieldSets-1].Tag != "s"+strconv.Itoa(MaxFieldSets-1) || f.Enforce[0].Set != "s0" ||
		f.Enforce[MaxFieldRules-1].Set != "s"+strconv.Itoa(MaxFieldRules-1) {
		t.Errorf("not the first ones: %+v … %+v", f.Enforce[0], f.Enforce[MaxFieldRules-1])
	}
	// a field of the bounds fits the record's bound with the specification's own paths and hashes
	sets, rules = nil, nil
	for i := 0; i < MaxFieldSets; i++ {
		tag := "ru.service-" + strconv.Itoa(1000+i)
		sets = append(sets, `{"tag":"`+tag+`","sha256":"`+shaA+`","size":412345,"path":"/rules/v1/`+shaA+`.srs"}`)
		rules = append(rules, `{"set":"`+tag+`","action":"relay","relay":"r1","fallback":"none","adaptive":false}`)
	}
	text = `{"v":1,"sets":[` + strings.Join(sets, ",") + `],"enforce":[` + strings.Join(rules, ",") + `]}`
	if f, warnings := ParseField([]byte(text)); len(text) > MaxFieldSize || f == nil || len(f.Sets) != MaxFieldSets || warnings != nil {
		t.Errorf("a field of %d sets and rules: %d bytes, %+v", MaxFieldSets, len(text), warnings)
	}
}

// Nothing a node writes makes the parser fail: it answers a field or none.
func FuzzParseField(f *testing.F) {
	for _, seed := range []string{
		`{"v":1,"preset":"ru"}`, `{"v":2}`, `[]`, `{"v":1,"sets":[{"tag":"own:x","own":true}],"enforce":[{"set":"x","action":"relay"}]}`,
		`{"v":1,"manifest":{"version":9007199254740992}}`, `{"v":1,"timestamp":null,"sets":null,"enforce":[null]}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		field, _ := ParseField(data)
		if field == nil {
			return
		}
		if field.V != SchemaVersion || len(field.Sets) > MaxFieldSets || len(field.Enforce) > MaxFieldRules {
			t.Fatalf("%+v", field)
		}
		for _, set := range field.Sets {
			if !fieldPath(set.Path) || set.Own != strings.HasPrefix(set.Tag, OwnPrefix) || set.Size > MaxFileSize ||
				set.Size < 1 && !set.Own || set.Own && (set.Size > MaxOwnSetSize || set.Path != FieldPathPrefix+set.SHA256+".txt") {
				t.Fatalf("%+v", set)
			}
		}
		plan := resolve(field, nil, Have{}, nil)
		if len(plan.Rules) != len(field.Enforce) {
			t.Fatalf("%d rules of %d", len(plan.Rules), len(field.Enforce))
		}
	})
}
