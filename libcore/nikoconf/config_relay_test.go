package nikoconf

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// openRelayInput is the golden case of an entry that takes a device without a proof, changed by edit.
func openRelayInput(t *testing.T, edit func(o map[string]any)) Input {
	t.Helper()
	raw, err := os.ReadFile("../../shared/golden/config/desktop-node-relay-open/input.json")
	if err != nil {
		t.Fatal(err)
	}
	var o map[string]any
	if err = json.Unmarshal(raw, &o); err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(o)
	}
	if raw, err = json.Marshal(o); err != nil {
		t.Fatal(err)
	}
	in := goldenInput(t, raw)
	in.Platform = PlatformLinux
	return in
}

func builtOutbounds(t *testing.T, in Input) (config map[string]any, tags []string) {
	t.Helper()
	result, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(result.Config, &config); err != nil {
		t.Fatal(err)
	}
	for _, o := range config["outbounds"].([]any) {
		if tag := o.(map[string]any)["tag"].(string); strings.HasPrefix(tag, "relay-entry") {
			tags = append(tags, tag)
		}
	}
	return config, tags
}

func relayIn(o map[string]any) map[string]any {
	return o["nodes"].([]any)[0].(map[string]any)["relays"].([]any)[0].(map[string]any)
}

// Where the entry cannot be used the config is the fallback's, to the letter.
func TestNoOpenEntryIsTheFallback(t *testing.T) {
	want, tags := builtOutbounds(t, openRelayInput(t, func(o map[string]any) {
		for _, rule := range o["enforce"].(map[string]any)["rules"].([]any) {
			delete(rule.(map[string]any), "relay")
		}
	}))
	if len(tags) != 0 {
		t.Fatal(tags)
	}
	for what, edit := range map[string]func(o map[string]any){
		"a proof is asked for": func(o map[string]any) { delete(relayIn(o)["local"].(map[string]any), "unattested") },
		"no entry":             func(o map[string]any) { delete(relayIn(o), "local") },
		"another relay":        func(o map[string]any) { relayIn(o)["id"] = "r2" },
		"a relay by name":      func(o map[string]any) { relayIn(o)["host"] = "relay.example" },
		"a relay with our own id": func(o map[string]any) {
			relayIn(o)["spa"].(map[string]any)["node_id"] = strings.Repeat("a", 8) + strings.Repeat("b", 8) + strings.Repeat("c", 8) + strings.Repeat("d", 8)
		},
		"a rule not in force": func(o map[string]any) {
			for _, rule := range o["enforce"].(map[string]any)["rules"].([]any) {
				rule.(map[string]any)["state"] = "dropped"
			}
		},
	} {
		if got, _ := builtOutbounds(t, openRelayInput(t, edit)); !reflect.DeepEqual(got, want) {
			t.Error(what, ": not the fallback's config")
		}
	}
	for _, mode := range []func(in *Input){func(in *Input) { in.ForTest = true }, func(in *Input) { in.ForExport = true }} {
		in := openRelayInput(t, nil)
		mode(&in)
		if _, tags := builtOutbounds(t, in); len(tags) != 0 {
			t.Error("a test or an export with an entry: ", tags)
		}
	}
}

// The user's JSON with outbounds of its own takes the build's list whole: what the rules name comes back.
func TestCustomOutboundsKeepTheEntry(t *testing.T) {
	plain, tags := builtOutbounds(t, openRelayInput(t, nil))
	if len(tags) != 4 {
		t.Fatal(tags)
	}
	config, kept := builtOutbounds(t, openRelayInput(t, func(o map[string]any) {
		o["settings"].(map[string]any)["globalCustomConfig"] = `{"outbounds":[{"type":"direct","tag":"proxy"},{"type":"block","tag":"relay-entry-1-open"}]}`
	}))
	if !slices.Equal(kept, tags) {
		t.Fatal(kept)
	}
	of := func(c map[string]any) (list []any) {
		for _, o := range c["outbounds"].([]any) {
			if strings.HasPrefix(o.(map[string]any)["tag"].(string), "relay-entry") {
				list = append(list, o)
			}
		}
		return list
	}
	if !reflect.DeepEqual(of(config), of(plain)) {
		t.Error("the entry's outbounds are not the build's")
	}
}
