package ruleset

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sagernet/sing-box/common/srs"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json/badoption"
)

// the server's signed vector (niko-routes testdata/vectors/basic/expected at the commit nikorules's README names)
const vectorDir = "../nikorules/testdata/vectors/basic/expected"

func writeSet(t *testing.T, version uint8, rules ...option.HeadlessRule) string {
	t.Helper()
	var b bytes.Buffer
	if err := srs.Write(&b, option.PlainRuleSet{Rules: rules}, version); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "set.srs")
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func defaultRule(r option.DefaultHeadlessRule) option.HeadlessRule {
	return option.HeadlessRule{Type: C.RuleTypeDefault, DefaultOptions: r}
}

var (
	names   = badoption.Listable[string]{"bank.example", "news.example"}
	subnets = badoption.Listable[string]{"192.0.2.0/24", "2001:db8::/32"}
)

func TestEnforcedWrittenIsTaken(t *testing.T) {
	for _, c := range []struct {
		name            string
		suffixes, cidrs []string
		kinds           int
	}{
		{"empty", nil, nil, 0},
		{"names", names, nil, int(HasDomain)},
		{"subnets", nil, subnets, int(HasIP)},
		{"both", names, subnets, int(HasDomain | HasIP)},
	} {
		t.Run(c.name, func(t *testing.T) {
			var b bytes.Buffer
			if err := WriteEnforced(&b, c.suffixes, c.cidrs); err != nil {
				t.Fatal(err)
			}
			if b.Bytes()[3] != EnforcedVersion {
				t.Fatalf("the format %d, want %d", b.Bytes()[3], EnforcedVersion)
			}
			path := filepath.Join(t.TempDir(), "own.srs")
			if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
			kinds, err := CheckEnforced(path)
			if err != nil || kinds != c.kinds {
				t.Fatalf("CheckEnforced = %d, %v; want %d", kinds, err, c.kinds)
			}
			read, err := srs.Read(bytes.NewReader(b.Bytes()), true)
			if err != nil {
				t.Fatal(err)
			}
			if c.kinds == 0 {
				if len(read.Options.Rules) != 0 {
					t.Fatalf("an empty set has %d rules", len(read.Options.Rules))
				}
				return
			}
			got := read.Options.Rules[0].DefaultOptions
			if strings.Join(got.DomainSuffix, ",") != strings.Join(c.suffixes, ",") || strings.Join(got.IPCIDR, ",") != strings.Join(c.cidrs, ",") {
				t.Fatalf("read back %v %v, want %v %v", got.DomainSuffix, got.IPCIDR, c.suffixes, c.cidrs)
			}
			if c.kinds&int(HasDomain) != 0 && (!got.DomainMatcher.Match("a.bank.example") || got.DomainMatcher.Match("evilbank.example")) {
				t.Fatal("a suffix does not match on the labels' boundary")
			}
		})
	}
}

// readText is a set's text form, read loosely: the store reads it strictly (nikorules parseText)
func readText(t *testing.T, path string) (suffixes, cidrs []string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		switch line := lines.Text(); {
		case strings.HasPrefix(line, "suffix:"):
			suffixes = append(suffixes, strings.TrimPrefix(line, "suffix:"))
		case strings.HasPrefix(line, "cidr:"):
			cidrs = append(cidrs, strings.TrimPrefix(line, "cidr:"))
		}
	}
	return suffixes, cidrs
}

// Every .srs of the server's vector is a set the check takes, of the kinds its text says; and the client's writer
// makes the same bytes of the text as the lists' builder made.
func TestEnforcedServerVector(t *testing.T) {
	sets, err := filepath.Glob(filepath.Join(vectorDir, "*.srs"))
	if err != nil || len(sets) == 0 {
		t.Fatalf("no .srs in %s: %v", vectorDir, err)
	}
	for _, path := range sets {
		t.Run(filepath.Base(path), func(t *testing.T) {
			suffixes, cidrs := readText(t, strings.TrimSuffix(path, ".srs")+".txt")
			want := 0
			if len(suffixes) > 0 {
				want |= int(HasDomain)
			}
			if len(cidrs) > 0 {
				want |= int(HasIP)
			}
			kinds, err := CheckEnforced(path)
			if err != nil || kinds != want {
				t.Fatalf("CheckEnforced = %d, %v; want %d", kinds, err, want)
			}
			var b bytes.Buffer
			if err := WriteEnforced(&b, suffixes, cidrs); err != nil {
				t.Fatal(err)
			}
			server, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(b.Bytes(), server) {
				t.Errorf("WriteEnforced of the text is not the server's .srs (%d and %d bytes)", b.Len(), len(server))
			}
		})
	}
}

func TestEnforcedRefused(t *testing.T) {
	for _, c := range []struct {
		name    string
		version uint8
		rules   []option.HeadlessRule
	}{
		// the generators' finding: a rule of subnets alone beside one of names takes every name in a DNS rule
		{"names and subnets in two rules", EnforcedVersion, []option.HeadlessRule{
			defaultRule(option.DefaultHeadlessRule{DomainSuffix: names}),
			defaultRule(option.DefaultHeadlessRule{IPCIDR: subnets}),
		}},
		{"two rules of names", EnforcedVersion, []option.HeadlessRule{
			defaultRule(option.DefaultHeadlessRule{DomainSuffix: names}),
			defaultRule(option.DefaultHeadlessRule{Domain: names}),
		}},
		{"query_type", EnforcedVersion, []option.HeadlessRule{
			defaultRule(option.DefaultHeadlessRule{DomainSuffix: names, QueryType: badoption.Listable[option.DNSQueryType]{1}}),
		}},
		{"query_type alone", EnforcedVersion, []option.HeadlessRule{
			defaultRule(option.DefaultHeadlessRule{QueryType: badoption.Listable[option.DNSQueryType]{28}}),
		}},
		{"invert", EnforcedVersion, []option.HeadlessRule{
			defaultRule(option.DefaultHeadlessRule{DomainSuffix: names, Invert: true}),
		}},
		{"package_name", EnforcedVersion, []option.HeadlessRule{
			defaultRule(option.DefaultHeadlessRule{DomainSuffix: names, PackageName: badoption.Listable[string]{"example.bank"}}),
		}},
		{"package_name alone", EnforcedVersion, []option.HeadlessRule{
			defaultRule(option.DefaultHeadlessRule{PackageName: badoption.Listable[string]{"example.bank"}}),
		}},
		{"domain_keyword", EnforcedVersion, []option.HeadlessRule{
			defaultRule(option.DefaultHeadlessRule{DomainKeyword: badoption.Listable[string]{"bank"}}),
		}},
		{"port", EnforcedVersion, []option.HeadlessRule{
			defaultRule(option.DefaultHeadlessRule{IPCIDR: subnets, Port: badoption.Listable[uint16]{443}}),
		}},
		{"source_ip_cidr", EnforcedVersion, []option.HeadlessRule{
			defaultRule(option.DefaultHeadlessRule{SourceIPCIDR: subnets}),
		}},
		{"network", EnforcedVersion, []option.HeadlessRule{
			defaultRule(option.DefaultHeadlessRule{IPCIDR: subnets, Network: badoption.Listable[string]{"tcp"}}),
		}},
		// a default rule with no item would match everything
		{"a rule of nothing", EnforcedVersion, []option.HeadlessRule{defaultRule(option.DefaultHeadlessRule{})}},
		{"logical", EnforcedVersion, []option.HeadlessRule{{Type: C.RuleTypeLogical, LogicalOptions: option.LogicalHeadlessRule{
			Mode:  C.LogicalTypeOr,
			Rules: []option.HeadlessRule{defaultRule(option.DefaultHeadlessRule{DomainSuffix: names})},
		}}}},
		{"a newer format", 6, []option.HeadlessRule{defaultRule(option.DefaultHeadlessRule{DomainSuffix: names})}},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := writeSet(t, c.version, c.rules...)
			if kinds, err := CheckEnforced(path); err == nil {
				t.Fatalf("taken, kinds %d", kinds)
			}
		})
	}
	t.Run("not a rule-set", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "x.srs")
		if err := os.WriteFile(path, []byte("suffix:bank.example\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := CheckEnforced(path); err == nil {
			t.Fatal("taken")
		}
	})
	t.Run("too large", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "x.srs")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, MaxSize+1); err != nil {
			t.Fatal(err)
		}
		if _, err := CheckEnforced(path); err == nil {
			t.Fatal("taken")
		}
	})
}
