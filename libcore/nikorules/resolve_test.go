package nikorules

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// goldenRules is shared/golden/rules from this package's directory: the tables of rules-v1 §5, §6.1, §6.2, §7.4 and
// §7.5 as cases, one directory each (shared/golden/rules/README.md names the paragraph of each):
//
//   - rules.json: the subscription's rules field as a node sends it;
//   - manifest.json: the client's own accepted manifest, in the keys of FORMAT.md §4 that the resolution reads (no
//     signature, no freshness keys: it stands for one already verified); none: the client has accepted no manifest;
//   - have.json: the sets whose files are on the disk and checked, each with the packages verified on this device;
//   - relays.json, in a few: what is known of the node's relays (RelayInfo);
//   - <tag>.entries.json, in one: the set's records, to show which of their packages were not verified;
//   - plan.json: the plan the field comes to, as the config generators read it;
//   - warnings.json: what ParseField did not take as written; none: nothing.
//
// The inputs are written by hand; plan.json and warnings.json are written here: a missing one is written and the test
// fails, to be checked against the specification and committed; NIKO_GOLDEN_UPDATE=1 writes them all anew.
const goldenRules = "../../shared/golden/rules"

// readGolden reads a case's input strictly: a key the test does not know is a slip of the case's.
func readGolden(t *testing.T, path string, into any) bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(into); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return true
}

// goldenManifest is the case's manifest.json as the Manifest a verified one is.
func goldenManifest(t *testing.T, path string) *Manifest {
	t.Helper()
	var raw struct {
		V       int    `json:"v"`
		Epoch   uint64 `json:"epoch"`
		Version uint64 `json:"version"`
		Issued  int64  `json:"issued"`
		Files   []struct {
			Name       string `json:"name"`
			Form       string `json:"form"`
			Kind       string `json:"kind"`
			Country    string `json:"country"`
			SHA256     string `json:"sha256"`
			Size       int64  `json:"size"`
			SRSVersion uint64 `json:"srs_version"`
			License    string `json:"license"`
		} `json:"files"`
	}
	if !readGolden(t, path, &raw) {
		return nil
	}
	m := &Manifest{Epoch: raw.Epoch, Version: raw.Version, Issued: raw.Issued}
	suffixes := map[string]string{FormSRS: ".srs", FormText: ".txt", FormEntries: ".entries.json"}
	for _, f := range raw.Files {
		tag, ok := strings.CutSuffix(f.Name, suffixes[f.Form])
		if suffixes[f.Form] == "" || !ok || !fieldTag(tag) {
			t.Fatalf("%s: the file %q of the form %q", path, f.Name, f.Form)
		}
		m.Files = append(m.Files, File{Name: f.Name, Tag: tag, Form: f.Form, Kind: f.Kind, Country: f.Country,
			License: f.License, SHA256: f.SHA256, Size: f.Size, SRSVersion: f.SRSVersion})
	}
	return m
}

func goldenHave(t *testing.T, path string) Have {
	t.Helper()
	var raw struct {
		Sets map[string]struct {
			Path     string   `json:"path"`
			Kinds    int      `json:"kinds"`
			Packages []string `json:"packages"`
		} `json:"sets"`
	}
	if !readGolden(t, path, &raw) {
		t.Fatalf("no %s", path)
	}
	have := Have{Sets: map[string]HaveSet{}}
	for tag, set := range raw.Sets {
		have.Sets[tag] = HaveSet{Path: set.Path, Kinds: set.Kinds, Packages: set.Packages}
	}
	return have
}

// planText is a plan as plan.json has it: the plan's JSON, a rule to a line.
func planText(t *testing.T, plan Plan) []byte {
	t.Helper()
	if plan.Rules == nil {
		return append(marshal(t, plan), '\n')
	}
	rules := plan.Rules
	plan.Rules = []PlanRule{}
	head := strings.TrimSuffix(string(marshal(t, plan)), "[]}")
	var out strings.Builder
	out.WriteString(head + "[")
	for i, rule := range rules {
		if i > 0 {
			out.WriteString(",")
		}
		out.WriteString("\n " + string(marshal(t, rule)))
	}
	out.WriteString("]}\n")
	return []byte(out.String())
}

func warningsText(t *testing.T, warnings []Warning) []byte {
	t.Helper()
	var out strings.Builder
	out.WriteString("[")
	for i, w := range warnings {
		if i > 0 {
			out.WriteString(",")
		}
		out.WriteString("\n " + string(marshal(t, w)))
	}
	out.WriteString("]\n")
	return []byte(out.String())
}

func marshal(t *testing.T, v any) []byte {
	t.Helper()
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		t.Fatal(err)
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n"))
}

// checkGolden holds text to the case's file; a missing file is written, and with NIKO_GOLDEN_UPDATE=1 every one.
func checkGolden(t *testing.T, path string, text []byte) {
	t.Helper()
	want, err := os.ReadFile(path)
	switch {
	case os.Getenv("NIKO_GOLDEN_UPDATE") == "1":
		if err = os.WriteFile(path, text, 0o644); err != nil {
			t.Fatal(err)
		}
	case os.IsNotExist(err):
		if err = os.WriteFile(path, text, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Errorf("written, check and commit: %s", path)
	case err != nil:
		t.Fatal(err)
	case !bytes.Equal(want, text):
		t.Errorf("%s: now\n%s", path, text)
	}
}

func TestGoldenRules(t *testing.T) {
	cases, err := filepath.Glob(filepath.Join(goldenRules, "*", "rules.json"))
	if err != nil || len(cases) == 0 {
		t.Fatalf("no cases in %s: %v", goldenRules, err)
	}
	for _, path := range cases {
		dir := filepath.Dir(path)
		t.Run(filepath.Base(dir), func(t *testing.T) {
			rules, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			manifest := goldenManifest(t, filepath.Join(dir, "manifest.json"))
			have := goldenHave(t, filepath.Join(dir, "have.json"))
			var relays []RelayInfo
			readGolden(t, filepath.Join(dir, "relays.json"), &relays)

			field, warnings := ParseField(rules)
			// as Resolve, but for Active: no field, no rules
			plan := Plan{}
			if field != nil {
				plan = resolve(field, manifest, have, relays)
			}
			text := planText(t, plan)
			checkGolden(t, filepath.Join(dir, "plan.json"), text)
			// the file is the plan's JSON: read back, the same plan
			var back Plan
			if err = json.Unmarshal(text, &back); err != nil || !reflect.DeepEqual(back, plan) {
				t.Errorf("plan.json reads back as %+v (%v)", back, err)
			}
			if len(warnings) > 0 {
				checkGolden(t, filepath.Join(dir, "warnings.json"), warningsText(t, warnings))
			} else if _, err = os.Stat(filepath.Join(dir, "warnings.json")); err == nil {
				t.Error("warnings.json for a field that reads without a warning")
			}

			// a rule applies with a file of have, and with no package but have's
			for _, rule := range plan.Rules {
				set, ok := have.Sets[rule.Set]
				if rule.Do != DoNone && (!ok || rule.Path != set.Path || rule.State != StateOK) {
					t.Errorf("%s %s is applied without its file", rule.Action, rule.Set)
				}
				for _, name := range rule.Packages {
					if !slices.Contains(set.Packages, name) {
						t.Errorf("%s %s: the package %s is not one of have's", rule.Action, rule.Set, name)
					}
				}
			}
			// the records' packages that were not verified on this device are in no rule
			records, _ := filepath.Glob(filepath.Join(dir, "*.entries.json"))
			for _, file := range records {
				tag := strings.TrimSuffix(filepath.Base(file), ".entries.json")
				var entries []Entry
				if !readGolden(t, file, &entries) {
					t.Fatal(file)
				}
				named, left := 0, 0
				for _, entry := range entries {
					for _, app := range entry.Android {
						named++
						if slices.Contains(have.Sets[tag].Packages, app.Package) {
							continue
						}
						left++
						for _, rule := range plan.Rules {
							if slices.Contains(rule.Packages, app.Package) {
								t.Errorf("%s: the package %s was not verified and is in the plan", tag, app.Package)
							}
						}
					}
				}
				if named == 0 || left == 0 {
					t.Errorf("%s: the case shows nothing: %d packages named, %d not verified", file, named, left)
				}
			}
		})
	}
}

// While Active is false Resolve answers the zero plan, whatever the field: the generators write what they wrote
// before. With no field it does so always.
func TestResolveIsInertUntilActive(t *testing.T) {
	field, _ := ParseField([]byte(`{"v":1,"enforce":[{"set":"ads","action":"block"}]}`))
	if field == nil || len(field.Enforce) != 1 {
		t.Fatalf("the field: %+v", field)
	}
	manifest := &Manifest{Version: 7, Files: []File{{Name: "ads.srs", Tag: "ads", Form: FormSRS, Kind: KindAds}}}
	have := Have{Sets: map[string]HaveSet{"ads": {Path: "/data/rules/sets/ads.srs", Kinds: 1}}}
	if plan := resolve(field, manifest, have, nil); len(plan.Rules) != 1 || plan.Rules[0].Do != DoReject || plan.Manifest != 7 {
		t.Fatalf("the plan: %+v", plan)
	}
	if plan := Resolve(nil, manifest, have, nil); !reflect.DeepEqual(plan, Plan{}) {
		t.Errorf("no field: %+v", plan)
	}
	if plan := Resolve(field, manifest, have, nil); !Active && !reflect.DeepEqual(plan, Plan{}) {
		t.Errorf("not active: %+v", plan)
	}
}

// The order of §7.5 over every pair of rules: a direct rule is applied only when every rule before it that is not a
// direct one is; and nothing a rule does depends on a rule after it.
func TestDirectNeverPassesAnEarlierRule(t *testing.T) {
	manifest := &Manifest{Version: 1, Files: []File{
		{Name: "a.srs", Tag: "a", Form: FormSRS, Kind: KindBlocked},
		{Name: "b.srs", Tag: "b", Form: FormSRS, Kind: KindInsideOnly},
		{Name: "c.txt", Tag: "c", Form: FormText, Kind: KindCDN},
	}}
	sets := []string{"a", "b", "c", "gone", "own:x", "own:a", "own:gone"}
	actions := []string{ActionBlock, ActionNode, ActionRelay, ActionDirect, "mirror"}
	field := &Field{V: 1, Sets: []FieldSet{{Tag: "own:x", Own: true}, {Tag: "own:a", Own: true}}}
	var all []EnforceRule
	for _, set := range sets {
		for _, action := range actions {
			all = append(all, EnforceRule{Set: set, Action: action})
		}
	}
	for _, onDisk := range [][]string{nil, {"a"}, {"a", "b", "own:x"}} {
		have := Have{Sets: map[string]HaveSet{}}
		for _, tag := range onDisk {
			have.Sets[tag] = HaveSet{Path: "/data/" + strings.TrimPrefix(tag, OwnPrefix) + ".srs", Kinds: 1}
		}
		for _, first := range all {
			for _, second := range all {
				field.Enforce = []EnforceRule{first, second}
				plan := resolve(field, manifest, have, nil)
				alone := resolve(&Field{V: 1, Sets: field.Sets, Enforce: []EnforceRule{first}}, manifest, have, nil)
				if !reflect.DeepEqual(plan.Rules[0], alone.Rules[0]) {
					t.Fatalf("%+v changes with %+v after it", first, second)
				}
				a, b := plan.Rules[0], plan.Rules[1]
				if b.Do == DoDirect && first.Action != ActionDirect && a.State != StateOK {
					t.Fatalf("%+v is applied past %+v (%s)", second, first, a.State)
				}
				for _, rule := range plan.Rules {
					if rule.Do != DoNone && (rule.State != StateOK || rule.Path == "" || rule.Kinds == 0) {
						t.Fatalf("%+v: do %s in the state %s", rule, rule.Do, rule.State)
					}
				}
			}
		}
	}
}
