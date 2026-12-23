package nikorules

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"strings"
	"testing"
)

// The plan as the generators read it (Kotlin ConfigBuilder, Go nikoconf): the keys and their order are the contract.
const planFixture = `{"v":1,"node":"n1","manifest":1042,"rules":[` +
	`{"set":"ads","action":"block","relay":"","fallback":"","adaptive":false,"state":"ok","reason":"","do":"reject",` +
	`"tag":"rules:ads","path":"/data/rules/sets/ads.srs","kinds":1,"packages":[]},` +
	`{"set":"ru-inside-only","action":"relay","relay":"r1","fallback":"none","adaptive":false,"state":"ok","reason":"",` +
	`"do":"reject","tag":"rules:ru-inside-only","path":"/data/rules/sets/ru-inside-only.srs","kinds":3,` +
	`"packages":["ru.example.bank"]},` +
	`{"set":"cdn-example","action":"node","relay":"","fallback":"","adaptive":false,"state":"dropped","reason":"cdn",` +
	`"do":"none","tag":"","path":"","kinds":0,"packages":[]}]}`

var planValue = Plan{V: 1, Node: "n1", Manifest: 1042, Rules: []PlanRule{
	{Set: "ads", Action: ActionBlock, State: StateOK, Do: DoReject, Tag: "rules:ads",
		Path: "/data/rules/sets/ads.srs", Kinds: 1, Packages: []string{}},
	{Set: "ru-inside-only", Action: ActionRelay, Relay: "r1", Fallback: FallbackNone, State: StateOK, Do: DoReject,
		Tag: "rules:ru-inside-only", Path: "/data/rules/sets/ru-inside-only.srs", Kinds: 3,
		Packages: []string{"ru.example.bank"}},
	{Set: "cdn-example", Action: ActionNode, State: StateDropped, Reason: ReasonCDN, Do: DoNone, Packages: []string{}},
}}

// The status as the Android screen, nikoctl and the desktop window read it.
const statusFixture = `{"active":true,"epoch":1,` +
	`"manifest":{"version":1042,"issued":1767225600,"source":"node"},` +
	`"freshness":{"state":"confirmed","signed":1767225600,"expires":1768435200,"reference":true},` +
	`"check":{"last_ok":1767225700,"last_try":1767225800,"failures":1},` +
	`"alarms":[{"code":"node-serves-old-lists","node":"n1","detail":"the node serves 1041, GitHub has 1042"}],` +
	`"nodes":{"n1":{"preset":"ru","rules":[` +
	`{"set":"ru-blocked","action":"node","relay":"","fallback":"","adaptive":false,"state":"waiting","reason":"",` +
	`"do":"none","tag":"rules:ru-blocked","path":"","kinds":0,"packages":[]}]}}}`

var statusValue = Status{
	Active:    true,
	Epoch:     1,
	Manifest:  StatusManifest{Version: 1042, Issued: 1767225600, Source: SourceNode},
	Freshness: StatusFreshness{State: FreshnessConfirmed, Signed: 1767225600, Expires: 1768435200, Reference: true},
	Check:     StatusCheck{LastOK: 1767225700, LastTry: 1767225800, Failures: 1},
	Alarms:    []Alarm{{Code: AlarmNodeServesOldLists, Node: "n1", Detail: "the node serves 1041, GitHub has 1042"}},
	Nodes: map[string]NodeStatus{"n1": {Preset: "ru", Rules: []PlanRule{
		{Set: "ru-blocked", Action: ActionNode, State: StateWaiting, Do: DoNone, Tag: "rules:ru-blocked",
			Packages: []string{}},
	}}},
}

// The subscription's field as rules-v1 §5 writes it.
const fieldFixture = `{"v":1,"preset":"ru",` +
	`"timestamp":{"signed":1767225600,"path":"/rules/v1/t/1767225600.json","sig":"/rules/v1/t/1767225600.json.minisig"},` +
	`"manifest":{"version":1042,"sha256":"aa","path":"/rules/v1/m/1042.json","sig":"/rules/v1/m/1042.json.minisig"},` +
	`"sets":[{"tag":"ads","sha256":"bb","size":90211,"path":"/rules/v1/bb.srs"},` +
	`{"tag":"own:office","sha256":"cc","size":1180,"path":"/rules/v1/cc.txt","own":true}],` +
	`"enforce":[{"set":"ads","action":"block"},` +
	`{"set":"ru-inside-only","action":"relay","relay":"r1","fallback":"none"},` +
	`{"set":"own:office","action":"direct"}]}`

var fieldValue = Field{V: 1, Preset: "ru",
	Timestamp: &FieldTimestamp{Signed: 1767225600, Path: "/rules/v1/t/1767225600.json", Sig: "/rules/v1/t/1767225600.json.minisig"},
	Manifest:  &FieldManifest{Version: 1042, SHA256: "aa", Path: "/rules/v1/m/1042.json", Sig: "/rules/v1/m/1042.json.minisig"},
	Sets: []FieldSet{
		{Tag: "ads", SHA256: "bb", Size: 90211, Path: "/rules/v1/bb.srs"},
		{Tag: "own:office", SHA256: "cc", Size: 1180, Path: "/rules/v1/cc.txt", Own: true},
	},
	Enforce: []EnforceRule{
		{Set: "ads", Action: ActionBlock},
		{Set: "ru-inside-only", Action: ActionRelay, Relay: "r1", Fallback: FallbackNone},
		{Set: "own:office", Action: ActionDirect},
	},
}

// the value writes the fixture byte for byte, and the fixture reads back as the value
func roundTrip[T any](t *testing.T, name, fixture string, value T) {
	t.Helper()
	written, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if string(written) != fixture {
		t.Errorf("%s is written as\n%s\nwant\n%s", name, written, fixture)
	}
	var read T
	if err := json.Unmarshal([]byte(fixture), &read); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if !reflect.DeepEqual(read, value) {
		t.Errorf("%s is read as\n%+v\nwant\n%+v", name, read, value)
	}
}

func TestJSONRoundTrip(t *testing.T) {
	roundTrip(t, "the plan", planFixture, planValue)
	roundTrip(t, "the status", statusFixture, statusValue)
	roundTrip(t, "the field", fieldFixture, fieldValue)
}

// the package is a leaf: its files import the standard library, libcore's two verifiers of signatures and the hash they
// take, nothing else (libcore/ruleset imports nikoconf and the core; what needs them is given as a function)
func TestLeaf(t *testing.T) {
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		name := f.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range parsed.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			first, _, _ := strings.Cut(path, "/")
			if path == "libcore/minisign" || path == "libcore/nikosig" || path == "golang.org/x/crypto/blake2b" {
				continue
			}
			if strings.Contains(first, ".") || first == "libcore" {
				t.Errorf("%s imports %s", name, path)
			}
		}
	}
}

func TestManifestFind(t *testing.T) {
	m := &Manifest{Files: []File{
		{Name: "ads.srs", Tag: "ads", Form: FormSRS, Kind: KindAds},
		{Name: "ads.entries.json", Tag: "ads", Form: FormEntries, Kind: KindAds},
	}}
	if f, ok := m.Find("ads", FormEntries); !ok || f.Name != "ads.entries.json" {
		t.Errorf("%+v %v", f, ok)
	}
	if _, ok := m.Find("ads", FormText); ok {
		t.Error("a form the manifest does not have")
	}
	if _, ok := (*Manifest)(nil).Find("ads", FormSRS); ok {
		t.Error("no manifest")
	}
}
