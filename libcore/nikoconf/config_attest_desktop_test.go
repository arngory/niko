package nikoconf

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// app-attest-client.md §8 on a computer: a node that lets no unproven device in keeps its naive profiles out of the
// group's automatic choice; a group of nothing else keeps them, and a node that lets unproven ones in keeps them too.
func TestDesktopAttestUrltest(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(goldenConfigs, "desktop-linux-attest-urltest", "input.json"))
	if err != nil {
		t.Fatal(err)
	}
	members := func(raw []byte) []any {
		t.Helper()
		result, err := Build(goldenInput(t, raw))
		if err != nil {
			t.Fatal(err)
		}
		var config struct {
			Outbounds []map[string]any `json:"outbounds"`
		}
		if err := json.Unmarshal([]byte(result.Config), &config); err != nil {
			t.Fatal(err)
		}
		for _, o := range config.Outbounds {
			if o["type"] == "urltest" {
				return o["outbounds"].([]any)
			}
		}
		t.Fatal("no urltest")
		return nil
	}
	edit := func(f func(in map[string]any)) []byte {
		var in map[string]any
		if err := json.Unmarshal(raw, &in); err != nil {
			t.Fatal(err)
		}
		f(in)
		out, _ := json.Marshal(in)
		return out
	}
	if got := members(raw); !reflect.DeepEqual(got, []any{"g-1"}) {
		t.Errorf("deny: members %v, want the ss profile alone", got)
	}
	// a phone proves itself: both
	android := edit(func(in map[string]any) { delete(in, "platform") })
	if got := members(android); !reflect.DeepEqual(got, []any{"g-1", "g-2"}) {
		t.Errorf("android: members %v, want both", got)
	}
	allow := edit(func(in map[string]any) {
		in["nodes"].([]any)[0].(map[string]any)["attest"].(map[string]any)["unattested"] = "allow"
	})
	if got := members(allow); len(got) != 2 {
		t.Errorf("allow: members %v, want both", got)
	}
	naiveOnly := edit(func(in map[string]any) {
		in["profiles"] = in["profiles"].([]any)[1:]
		in["profile"] = 2
	})
	if got := members(naiveOnly); !reflect.DeepEqual(got, []any{"g-2"}) {
		t.Errorf("naive alone: members %v, want it kept", got)
	}
	// the naive one the group's chosen and a rule's outbound: out of the choice, yet built, and the rule keeps it
	named := edit(func(in map[string]any) {
		in["profile"] = 2
		in["rules"] = []any{map[string]any{"id": 1, "name": "x", "enabled": true, "userOrder": 1,
			"domains": "domain:x.example", "outbound": 2}}
	})
	if got := members(named); !reflect.DeepEqual(got, []any{"g-1"}) {
		t.Errorf("chosen: members %v, want the ss profile alone", got)
	}
	result, err := Build(goldenInput(t, named))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Warnings) > 0 || !strings.Contains(string(result.Config), `"outbound":"g-2"`) && !strings.Contains(string(result.Config), `"outbound": "g-2"`) {
		t.Errorf("the rule lost its outbound: warnings %q", result.Warnings)
	}
}
