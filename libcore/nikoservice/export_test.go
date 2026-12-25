package nikoservice

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"libcore/nikopb"

	"google.golang.org/grpc/codes"
)

// A profile's config as a file: its outbound and the user's rules, none of the app's own secrets; and none of a
// raycontrol node's rows, whichever way one would come into it.
func TestExportConfig(t *testing.T) {
	w := newWatched(t)
	alice := asUser("1000")
	stream, err := w.client.Import(alice, &nikopb.ImportRequest{GroupId: 1, Input: &nikopb.ImportInput{Text: socksLink}})
	id := lastOf(t, stream, err).Ids[0]
	const password = "test-password-of-the-port"
	if _, err = w.client.UpdateSettings(alice, &nikopb.SettingsUpdate{Settings: &nikopb.Settings{MixedPassword: password},
		Fields: []string{"mixed_password"}}); err != nil {
		t.Fatal(err)
	}
	got, err := w.client.ExportConfig(alice, &nikopb.ProfileId{Id: id})
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Outbounds []struct{ Type, Server, Password string }
		Inbounds  []map[string]any
	}
	if err = json.Unmarshal([]byte(got.Config), &config); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, o := range config.Outbounds {
		found = found || o.Type == "socks" && o.Server == "198.51.100.40" && o.Password == "fake-pass"
	}
	if !found || !strings.Contains(got.Config, "\n  \"outbounds\"") {
		t.Error("no outbound of the profile, or not indented: ", got.Config)
	}
	if strings.Contains(got.Config, "nikokey") {
		t.Error("a node's key reference: ", got.Config)
	}
	if len(config.Inbounds) == 0 || strings.Contains(got.Config, password) || !strings.Contains(got.Config, "not exported") {
		t.Error("the local port's login: ", config.Inbounds)
	}

	if _, err = w.client.ExportConfig(alice, &nikopb.ProfileId{}); code(err) != codes.NotFound {
		t.Error("no id is not the selected profile: ", err)
	}
	if _, err = w.client.ExportConfig(alice, &nikopb.ProfileId{Id: 999}); code(err) != codes.NotFound {
		t.Error(err)
	}
	if _, err = w.client.ExportConfig(asUser("1001"), &nikopb.ProfileId{Id: id}); code(err) != codes.NotFound {
		t.Error("another user's profile: ", err)
	}
	row := w.others()[0]
	if _, err = w.client.ExportConfig(alice, &nikopb.ProfileId{Id: row}); code(err) != codes.FailedPrecondition {
		t.Error("a node's row: ", err)
	}
	rule, err := w.client.SaveRule(alice, &nikopb.Rule{Name: "to the node", Enabled: true, Domains: "domain:example.org", Outbound: row})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.client.ExportConfig(alice, &nikopb.ProfileId{Id: id}); code(err) != codes.FailedPrecondition {
		t.Error("a rule to a node's row: ", err)
	}
	rule.Enabled = false
	if _, err = w.client.SaveRule(alice, rule); err != nil {
		t.Fatal(err)
	}
	if _, err = w.client.ExportConfig(alice, &nikopb.ProfileId{Id: id}); err != nil {
		t.Error("the rule is off: ", err)
	}

	// a whole config of the user's own, as the core reads one: with a comment and a trailing comma
	whole := "{\n  // mine\n  \"outbounds\": [{\"type\": \"direct\"},],\n}"
	custom, err := w.client.SaveProfile(alice, &nikopb.Profile{GroupId: 1, Type: "config",
		BeanJson: `{"type":0,"config":` + strconv.Quote(whole) + `}`})
	if err != nil {
		t.Fatal(err)
	}
	if got, err = w.client.ExportConfig(alice, &nikopb.ProfileId{Id: custom.Id}); err != nil || got.Config != whole {
		t.Error("a custom config: ", got, err)
	}
}
