package libcore

import (
	"context"
	"testing"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter/certificate"
	"github.com/sagernet/sing-box/option"
)

// The set stays on the rule of its checked apps alone: a rule of custom JSON or of a shared config that tags another
// app (a browser by its package, any flow by route-options, an inverted or logical rule, apps beside the set's)
// loses it, and the config still starts.
func TestNekoAttestAppSets(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx = box.Context(ctx,
		nekoboxAndroidInboundRegistry(), nekoboxAndroidOutboundRegistry(), nekoboxAndroidEndpointRegistry(),
		nekoboxAndroidDNSTransportRegistry(nil), nekoboxAndroidServiceRegistry(), certificate.NewRegistry(),
	)
	config := `{"route":{"rules":[
		{"user_id":[10150],"outbound":"proxy","niko_app_set":"ru-inside-only"},
		{"user_id":[10150,10151],"outbound":"proxy","niko_app_set":"ru-inside-only"},
		{"user_id":[10161],"outbound":"proxy","niko_app_set":"ru-inside-only"},
		{"package_name":["org.mozilla.firefox"],"outbound":"proxy","niko_app_set":"ru-inside-only"},
		{"action":"route-options","niko_app_set":"ru-inside-only"},
		{"user_id":[10150],"invert":true,"outbound":"proxy","niko_app_set":"ru-inside-only"},
		{"user_id":[10161],"outbound":"proxy","niko_app_set":"video"},
		{"type":"logical","mode":"or","rules":[{"user_id":[10150]}],"outbound":"proxy","niko_app_set":"ru-inside-only"},
		{"user_id":[10150],"outbound":"proxy","niko_app_set":"unknown"}
	]}}`
	want := []string{"ru-inside-only", "ru-inside-only", "", "", "", "", "video", "", ""}
	if err := SetAttestAppSets(`{"ru-inside-only":[10150,10151],"video":[10161]}`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { SetAttestAppSets("") })
	var options option.Options
	if err := options.UnmarshalJSONContext(ctx, []byte(config)); err != nil {
		t.Fatal(err)
	}
	attestAppSetsOf(&options)
	for i, rule := range options.Route.Rules {
		action := &rule.DefaultOptions.RuleAction
		if rule.Type == "logical" {
			action = &rule.LogicalOptions.RuleAction
		}
		if got := attestSetOf(action); got != want[i] {
			t.Errorf("rule %d: %q, want %q", i, got, want[i])
		}
	}
	// no sets named: none stays
	SetAttestAppSets("")
	var again option.Options
	if err := again.UnmarshalJSONContext(ctx, []byte(config)); err != nil {
		t.Fatal(err)
	}
	attestAppSetsOf(&again)
	for i, rule := range again.Route.Rules {
		if set := attestSetOf(&rule.DefaultOptions.RuleAction) + attestSetOf(&rule.LogicalOptions.RuleAction); set != "" {
			t.Errorf("no sets named, rule %d kept %q", i, set)
		}
	}
}
