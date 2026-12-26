package ruleset

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"libcore/nikoconf"
	"libcore/nikofmt"

	"github.com/sagernet/sing-box/common/srs"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json/badoption"
)

// srsOf is a binary rule-set of these rules, for tests.
func srsOf(t testing.TB, rules ...option.DefaultHeadlessRule) []byte {
	t.Helper()
	var buf bytes.Buffer
	var set option.PlainRuleSet
	for _, rule := range rules {
		set.Rules = append(set.Rules, option.HeadlessRule{Type: C.RuleTypeDefault, DefaultOptions: rule})
	}
	if err := srs.Write(&buf, set, C.RuleSetVersionCurrent); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// inDNSRules builds the config of one rule, a direct one with the item in its domains, over sets: whether a DNS rule
// names the item, and the path of its rule_set.
func inDNSRules(t *testing.T, item string, sets nikoconf.RuleSets) (bool, string) {
	t.Helper()
	bean, err := nikofmt.ParseLink("ss://YWVzLTEyOC1nY206cGFzc3dvcmQ@198.51.100.10:8388#node", nikofmt.DefaultSettings)
	if err != nil {
		t.Fatal(err)
	}
	bean.InitializeDefaultValues()
	built, err := nikoconf.Build(nikoconf.Input{
		Platform: nikoconf.PlatformAndroid,
		Profile:  1,
		Profiles: []nikoconf.Profile{{ID: 1, Group: 1, Order: 1, Bean: bean}},
		Groups:   []nikoconf.Group{{ID: 1, UserOrder: 1, FrontProxy: -1, LandingProxy: -1}},
		Settings: nikoconf.DefaultSettings(),
		RuleSets: sets,
		Rules:    []nikoconf.Rule{{ID: 1, Name: "list", Enabled: true, UserOrder: 1, Domains: item, Outbound: -1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		DNS struct {
			Rules []map[string]any `json:"rules"`
		} `json:"dns"`
		Route struct {
			RuleSet []map[string]any `json:"rule_set"`
		} `json:"route"`
	}
	if err = json.Unmarshal(built.Config, &config); err != nil {
		t.Fatal(err)
	}
	named := false
	for _, rule := range config.DNS.Rules {
		switch tags := rule["rule_set"].(type) {
		case string:
			named = named || tags == item
		case []any:
			for _, tag := range tags {
				named = named || tag == item
			}
		}
	}
	path := ""
	for _, set := range config.Route.RuleSet {
		if set["tag"] == item {
			path, _ = set["path"].(string)
		}
	}
	return named, path
}

// A list a DNS rule takes, updated to one it can not (its subnets in a rule of their own): the running core, which
// reads the file again where it changes and keeps its DNS rules as built, would send every name to the direct
// resolver. So the update waits beside the file (pending); the next build takes the set by the pending version's
// kinds, in no DNS rule, its rule_set still the file's path; once that build's core runs the pending version replaces
// the file (Taken.Promote) — not where that build may have the set in a DNS rule (it took the file in use). Unfit to
// fit, fit to fit and unfit to unfit replace the file as before; a newer download drops a pending one.
func TestDownloadPending(t *testing.T) {
	fit := srsOf(t, option.DefaultHeadlessRule{DomainSuffix: badoption.Listable[string]{"example.org"}})
	fitToo := srsOf(t, option.DefaultHeadlessRule{DomainSuffix: badoption.Listable[string]{"example.net"}})
	apart := srsOf(t, option.DefaultHeadlessRule{DomainSuffix: badoption.Listable[string]{"example.org"}},
		option.DefaultHeadlessRule{IPCIDR: badoption.Listable[string]{"192.0.2.0/24"}})
	apartToo := srsOf(t, option.DefaultHeadlessRule{DomainSuffix: badoption.Listable[string]{"example.net"}},
		option.DefaultHeadlessRule{IPCIDR: badoption.Listable[string]{"198.51.100.0/24"}})
	var mu sync.Mutex
	var answer []byte
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Write(answer)
	}))
	defer server.Close()
	client := &Client{Transport: server.Client().Transport}
	files := Files{Dir: t.TempDir()}
	item := "srs:" + server.URL + "/list.srs"
	file := files.file(item)
	download := func(body []byte) int {
		t.Helper()
		mu.Lock()
		answer = body
		mu.Unlock()
		kinds, err := files.Download(context.Background(), client, item)
		if err != nil {
			t.Fatal(err)
		}
		return kinds
	}
	holds := func(want []byte, pending []byte) {
		t.Helper()
		if got, _ := os.ReadFile(file); !bytes.Equal(got, want) {
			t.Fatal("not the file in use expected")
		}
		got, err := os.ReadFile(pendingFile(file))
		if pending == nil && !os.IsNotExist(err) || pending != nil && !bytes.Equal(got, pending) {
			t.Fatalf("the pending version: %d bytes, %v", len(got), err)
		}
		if info := files.Stat(item); info.Pending != (pending != nil) {
			t.Fatalf("%+v", info)
		}
	}

	// fit, in the DNS rule
	download(fit)
	holds(fit, nil)
	if named, path := inDNSRules(t, item, &Taken{Files: files}); !named || path != file {
		t.Fatalf("fit: in a DNS rule %v, %q", named, path)
	}
	// updated to one that is not: the file stays, the update waits; the next build takes the set out of the DNS
	// rule by the pending version's kinds, from the file's path
	if kinds := download(apart); kinds&int(NotForDNS) == 0 {
		t.Fatalf("kinds %d", kinds)
	}
	holds(fit, apart)
	if k, ok := files.liveKinds(item, false); !ok || !fitForDNS(k) {
		t.Fatalf("the file's kinds %d", k)
	}
	if k, ok := files.Kinds(item, false); !ok || fitForDNS(k) {
		t.Fatalf("the next build's kinds %d", k)
	}
	// fresh by the pending version: not fetched again
	if results := files.Update(context.Background(), client, []string{item}, time.Hour, time.Now()); len(results) != 0 {
		t.Fatalf("fetched again: %v", results)
	}
	// a pending version is the file's: kept with it, gone with it
	files.RemoveUnused([]string{item}, nil, time.Now())
	holds(fit, apart)
	taken := &Taken{Files: files}
	if named, path := inDNSRules(t, item, taken); named || path != file {
		t.Fatalf("pending: in a DNS rule %v, %q", named, path)
	}
	// promoted once that build's core runs: the file is the pending version now, with its kinds
	if promoted := taken.Promote(); len(promoted) != 1 || promoted[0] != item {
		t.Fatalf("promoted %v", promoted)
	}
	holds(apart, nil)
	if k, ok := files.Kinds(item, false); !ok || fitForDNS(k) {
		t.Fatalf("promoted kinds %d", k)
	}
	if named, _ := inDNSRules(t, item, &Taken{Files: files}); named {
		t.Fatal("promoted: in a DNS rule")
	}

	// unfit to unfit, unfit to fit, fit to fit: in place
	download(apartToo)
	holds(apartToo, nil)
	download(fit)
	holds(fit, nil)
	download(fitToo)
	holds(fitToo, nil)

	// a build that took the file in use promotes nothing that came after it
	before := &Taken{Files: files}
	inDNSRules(t, item, before)
	download(apart)
	holds(fitToo, apart)
	if promoted := before.Promote(); len(promoted) != 0 {
		t.Fatalf("promoted where the build may have the set in a DNS rule: %v", promoted)
	}
	holds(fitToo, apart)
	// one that took a pending version has the set in no DNS rule: a newer pending version goes in place as well (any
	// is one a DNS rule can not take)
	took := &Taken{Files: files}
	inDNSRules(t, item, took)
	download(apartToo)
	holds(fitToo, apartToo)
	if promoted := took.Promote(); len(promoted) != 1 {
		t.Fatalf("promoted %v", promoted)
	}
	holds(apartToo, nil)
	// a newer download a DNS rule takes replaces the file, and a pending version goes
	download(fit)
	download(apart)
	holds(fit, apart)
	download(fitToo)
	holds(fitToo, nil)
	if _, err := os.Stat(kindsFile(pendingFile(file))); !os.IsNotExist(err) {
		t.Fatalf("the pending kinds left: %v", err)
	}
	files.RemoveUnused(nil, nil, time.Now())
	if entries, _ := os.ReadDir(files.Dir); len(entries) != 0 {
		t.Fatalf("left behind: %v", entries)
	}
}
