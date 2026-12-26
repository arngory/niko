package ruleset

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"libcore/nikoconf"

	"github.com/sagernet/sing-box/common/srs"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json/badoption"
)

// SRS is a binary rule-set of one rule, for tests.
func SRS(t testing.TB, rule option.DefaultHeadlessRule) []byte {
	t.Helper()
	var buf bytes.Buffer
	set := option.PlainRuleSet{Rules: []option.HeadlessRule{{Type: C.RuleTypeDefault, DefaultOptions: rule}}}
	if err := srs.Write(&buf, set, C.RuleSetVersionCurrent); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// A list served over https: downloaded, checked, kept with its kinds; what a build asks of it (Path, Kinds, Stat);
// fetched again only once it is older than the age asked; a failed download keeps the file there was, and its error
// names no address (a list's may hold a token).
func TestDownload(t *testing.T) {
	domains := SRS(t, option.DefaultHeadlessRule{DomainSuffix: badoption.Listable[string]{"example.org"}})
	var answer []byte
	status, hits := http.StatusOK, 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(status)
		w.Write(answer)
	}))
	defer server.Close()
	client := &Client{Transport: server.Client().Transport}
	files := Files{Dir: filepath.Join(t.TempDir(), "rulesets")}
	item := "srs:" + server.URL + "/geosite-x.srs?token=fake-token"

	answer = domains
	kinds, err := files.Download(context.Background(), client, item)
	if err != nil || kinds != int(HasDomain|DNSChecked) {
		t.Fatalf("%d %v", kinds, err)
	}
	path := files.Path(item)
	if path != filepath.Join(files.Dir, nikoconf.RuleSetFileName(item)) {
		t.Fatalf("path %q", path)
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, domains) {
		t.Fatal("not the list")
	}
	if k, ok := files.Kinds(item, false); !ok || k != int(HasDomain|DNSChecked) {
		t.Fatalf("kinds %d %v", k, ok)
	}
	if info := files.Stat(item); info.Size != int64(len(domains)) || !info.KindsKnown {
		t.Fatalf("%+v", info)
	}
	// a kinds file older than its file is not about it: checked again with check, unknown without
	os.Chtimes(kindsFile(path), time.Now().Add(-time.Hour), time.Now().Add(-time.Hour))
	if _, ok := files.Kinds(item, false); ok {
		t.Fatal("a stale kinds file taken")
	}
	if k, ok := files.Kinds(item, true); !ok || k != int(HasDomain|DNSChecked) {
		t.Fatalf("checked again: %d %v", k, ok)
	}

	// fresh: not fetched; older than the age: fetched
	now := time.Now()
	if results := files.Update(context.Background(), client, []string{item}, time.Hour, now); len(results) != 0 || hits != 1 {
		t.Fatalf("%v, %d fetches", results, hits)
	}
	if results := files.Update(context.Background(), client, []string{item, item}, time.Hour, now.Add(2*time.Hour)); len(results) != 1 || results[item] != nil || hits != 2 {
		t.Fatalf("%v, %d fetches", results, hits)
	}

	// failures: the file stays
	for name, serve := range map[string]func(){
		"a status":      func() { status, answer = http.StatusNotFound, []byte("no") },
		"not a list":    func() { status, answer = http.StatusOK, []byte("<html>a captive portal</html>") },
		"a broken list": func() { status, answer = http.StatusOK, append([]byte("SRS\x01"), bytes.Repeat([]byte{1}, 64)...) },
	} {
		serve()
		_, err := files.Download(context.Background(), client, item)
		if err == nil {
			t.Fatalf("%s: downloaded", name)
		}
		if strings.Contains(err.Error(), "fake-token") || strings.Contains(err.Error(), server.URL) {
			t.Fatalf("%s: the error names the address: %v", name, err)
		}
		if got, _ := os.ReadFile(path); !bytes.Equal(got, domains) {
			t.Fatalf("%s: the file replaced", name)
		}
	}
	// no server: no address in the error either
	server.Close()
	if _, err = files.Download(context.Background(), client, item); err == nil || strings.Contains(err.Error(), "fake-token") {
		t.Fatalf("no server: %v", err)
	}
	// only https
	if _, err = files.Download(context.Background(), client, "srs:http://lists.example.com/x.srs"); !errors.Is(err, ErrNotHTTPS) {
		t.Fatalf("http: %v", err)
	}
	if results := files.Update(context.Background(), client, []string{"srs:http://lists.example.com/x.srs"}, 0, now); !errors.Is(results["srs:http://lists.example.com/x.srs"], ErrNotHTTPS) {
		t.Fatalf("%v", results)
	}
	if entries, _ := os.ReadDir(files.Dir); len(entries) != 2 {
		t.Fatalf("left behind: %v", entries)
	}
}

// A remote item ("rule-set:https://…", which the core used to fetch itself) is the app's to download as an
// "srs:" one: into the same directory, under its URL's SHA-256 (never the URL's text, which may hold a token), the
// same file as an "srs:" item of that URL; checked and kept with its kinds, its format by its URL; fetched again by
// the same age. One over http is not the app's: refused, and an update passes it by (the core fetches it itself, as
// before). A list no rule names any more goes, a remote one as an "srs:" one.
func TestDownloadRemote(t *testing.T) {
	names := option.DefaultHeadlessRule{DomainSuffix: badoption.Listable[string]{"apart.example"}}
	nets := option.DefaultHeadlessRule{IPCIDR: badoption.Listable[string]{"192.0.2.0/25"}}
	var apart bytes.Buffer
	set := option.PlainRuleSet{Rules: []option.HeadlessRule{{Type: C.RuleTypeDefault, DefaultOptions: names},
		{Type: C.RuleTypeDefault, DefaultOptions: nets}}}
	if err := srs.Write(&apart, set, C.RuleSetVersionCurrent); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	hits := map[string]int{}
	fetched := func(path string) int {
		mu.Lock()
		defer mu.Unlock()
		return hits[path]
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		switch r.URL.Path {
		case "/apart.srs":
			w.Write(apart.Bytes())
		case "/names.json":
			w.Write([]byte(`{"version":2,"rules":[{"domain_suffix":["names.example"]}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	client := &Client{Transport: server.Client().Transport}
	files := Files{Dir: filepath.Join(t.TempDir(), "rulesets")}
	item := "rule-set:" + server.URL + "/apart.srs?token=fake-token"

	kinds, err := files.Download(context.Background(), client, item)
	if want := int(HasDomain | HasIP | NotForDNS | DNSChecked); err != nil || kinds != want {
		t.Fatalf("%d %v, not %d", kinds, err, want)
	}
	path := files.Path(item)
	if path != filepath.Join(files.Dir, nikoconf.RuleSetFileName(item)) {
		t.Fatalf("path %q", path)
	}
	digest := sha256.Sum256([]byte(server.URL + "/apart.srs?token=fake-token"))
	if filepath.Base(path) != hex.EncodeToString(digest[:16])+".srs" {
		t.Fatalf("the file is %s, not by its URL's SHA-256", filepath.Base(path))
	}
	if got, _ := os.ReadFile(path); !bytes.Equal(got, apart.Bytes()) {
		t.Fatal("not the list")
	}
	if k, ok := files.Kinds(item, false); !ok || k != kinds {
		t.Fatalf("kinds %d %v", k, ok)
	}
	// an "srs:" item of the URL is the same list: the same file, what it holds known
	same := "srs:" + server.URL + "/apart.srs?token=fake-token"
	if files.Path(same) != path {
		t.Fatalf("an srs: item of the URL: %q", files.Path(same))
	}
	if k, ok := files.Kinds(same, false); !ok || k != kinds {
		t.Fatalf("an srs: item's kinds %d %v", k, ok)
	}
	// JSON by its URL
	jsonItem := "rule-set:" + server.URL + "/names.json"
	if k, err := files.Download(context.Background(), client, jsonItem); err != nil || k != int(HasDomain|DNSChecked) {
		t.Fatalf("json: %d %v", k, err)
	}
	if filepath.Ext(files.Path(jsonItem)) != ".json" {
		t.Fatalf("json: %q", files.Path(jsonItem))
	}

	// fresh: not fetched; older than the age: fetched
	now := time.Now()
	if results := files.Update(context.Background(), client, []string{item, jsonItem}, time.Hour, now); len(results) != 0 ||
		fetched("/apart.srs") != 1 {
		t.Fatalf("%v, %d fetches", results, fetched("/apart.srs"))
	}
	if results := files.Update(context.Background(), client, []string{item}, time.Hour, now.Add(2*time.Hour)); len(results) != 1 ||
		results[item] != nil || fetched("/apart.srs") != 2 {
		t.Fatalf("%v, %d fetches", results, fetched("/apart.srs"))
	}
	// a failed download keeps the file there was, and names no address: no user, password or query of it
	for _, missing := range []string{"rule-set:" + server.URL + "/gone.srs?token=fake-token",
		"rule-set:" + strings.Replace(server.URL, "https://", "https://user:secret@", 1) + "/gone.srs#part"} {
		_, err := files.Download(context.Background(), client, missing)
		if err == nil || files.Path(missing) != "" {
			t.Fatalf("a missing list: %v", err)
		}
		for _, secret := range []string{"fake-token", "user", "secret", "part", server.URL} {
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("a missing list: the error names %q: %v", secret, err)
			}
		}
	}
	// nor where the server is not there to answer
	gone := httptest.NewTLSServer(http.NotFoundHandler())
	gone.Close()
	unreachable := "rule-set:" + strings.Replace(gone.URL, "https://", "https://user:secret@", 1) + "/x.srs?token=fake-token"
	if _, err := files.Download(context.Background(), client, unreachable); err == nil ||
		strings.Contains(err.Error(), "fake-token") || strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "user") {
		t.Fatalf("no server: %v", err)
	}

	// over http: not the app's
	plain := "rule-set:http://lists.example.com/x.srs"
	if _, err = files.Download(context.Background(), client, plain); !errors.Is(err, ErrNotHTTPS) {
		t.Fatalf("http: %v", err)
	}
	if results := files.Update(context.Background(), client, []string{plain}, 0, now); len(results) != 0 {
		t.Fatalf("http: %v", results)
	}

	// no rule names the JSON one any more: it goes, the other stays
	files.RemoveUnused([]string{item}, nil, now)
	if files.Path(item) == "" || files.Path(jsonItem) != "" {
		t.Fatalf("kept %q, gone %q", files.Path(item), files.Path(jsonItem))
	}
	if entries, _ := os.ReadDir(files.Dir); len(entries) != 2 {
		t.Fatalf("left behind: %v", entries)
	}
}

// What an earlier version's check kept beside a file says what the file holds, not how: with check the file is read
// anew and what this check finds is kept; without (an export) a set of domains and IP CIDRs is not for DNS, one of
// domains alone or IP CIDRs alone is what it was.
func TestKindsKeptBefore(t *testing.T) {
	files := Files{Dir: t.TempDir()}
	keep := func(item string, kinds int32, rules ...option.DefaultHeadlessRule) {
		t.Helper()
		var buf bytes.Buffer
		set := option.PlainRuleSet{}
		for _, rule := range rules {
			set.Rules = append(set.Rules, option.HeadlessRule{Type: C.RuleTypeDefault, DefaultOptions: rule})
		}
		if err := srs.Write(&buf, set, C.RuleSetVersionCurrent); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(files.file(item), buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(kindsFile(files.file(item)), []byte(strconv.Itoa(int(kinds))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	names := option.DefaultHeadlessRule{DomainSuffix: badoption.Listable[string]{"example.org"}}
	nets := option.DefaultHeadlessRule{IPCIDR: badoption.Listable[string]{"10.0.0.0/8"}}
	both := option.DefaultHeadlessRule{DomainSuffix: names.DomainSuffix, IPCIDR: nets.IPCIDR}
	rules := func(rules ...option.DefaultHeadlessRule) []option.DefaultHeadlessRule { return rules }
	const mixed = HasDomain | HasIP
	for name, c := range map[string]struct {
		rules     []option.DefaultHeadlessRule
		kept      int32
		unchecked int32
		checked   int32
	}{
		"domains":               {rules(names), HasDomain, HasDomain, HasDomain | DNSChecked},
		"IP CIDRs":              {rules(nets), HasIP, HasIP, HasIP | NotForDNS | DNSChecked},
		"both in one rule":      {rules(both), mixed, mixed | NotForDNS, mixed | DNSChecked},
		"each in a rule of its": {rules(names, nets), mixed, mixed | NotForDNS, mixed | NotForDNS | DNSChecked},
	} {
		item := "srs:https://lists.example.com/" + strings.ReplaceAll(name, " ", "-") + ".srs"
		keep(item, c.kept, c.rules...)
		if k, ok := files.Kinds(item, false); !ok || k != int(c.unchecked) {
			t.Errorf("%s, not read: %d %v, not %d", name, k, ok, c.unchecked)
		}
		// the window is told what it holds as before (Stat reads the kinds file as it is)
		if info := files.Stat(item); !info.KindsKnown || info.Kinds != int(c.kept) {
			t.Errorf("%s: %+v", name, info)
		}
		if k, ok := files.Kinds(item, true); !ok || k != int(c.checked) {
			t.Errorf("%s, read: %d %v, not %d", name, k, ok, c.checked)
		}
		// and kept: the next build does not read the file
		if data, _ := os.ReadFile(kindsFile(files.file(item))); string(data) != strconv.Itoa(int(c.checked)) {
			t.Errorf("%s: kept %q", name, data)
		}
		if k, ok := files.Kinds(item, false); !ok || k != int(c.checked) {
			t.Errorf("%s, kept: %d %v, not %d", name, k, ok, c.checked)
		}
	}
	// a file that does not load any more keeps what was kept of it, a set of both not for DNS
	item := "srs:https://lists.example.com/broken.srs"
	keep(item, HasDomain|HasIP, both)
	os.WriteFile(files.file(item), []byte("SRS\x01broken"), 0o600)
	os.Chtimes(kindsFile(files.file(item)), time.Now().Add(time.Minute), time.Now().Add(time.Minute))
	if k, ok := files.Kinds(item, true); !ok || k != int(HasDomain|HasIP|NotForDNS) {
		t.Errorf("a file that does not load: %d %v", k, ok)
	}
}

// What a hostile server may do bounds the download: a body said to be larger than a list may be is not read, one
// larger without saying so is cut, a server that goes quiet is left, a redirect to http is not followed. A remote
// item ("rule-set:") is bound as an "srs:" one.
func TestDownloadBounds(t *testing.T) {
	quiet := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/declared.srs":
			w.Header().Set("Content-Length", strconv.Itoa(MaxSize+1))
			w.Write([]byte("SRS"))
		case "/endless.srs":
			chunk := bytes.Repeat([]byte("S"), 1<<20)
			for i := 0; i <= MaxSize>>20+1; i++ {
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
		case "/quiet.srs":
			w.Write([]byte("SRS"))
			w.(http.Flusher).Flush()
			select {
			case <-quiet:
			case <-r.Context().Done():
			}
		case "/redirect.srs":
			http.Redirect(w, r, "http://lists.example.com/x.srs", http.StatusFound)
		}
	}))
	defer server.Close()
	defer close(quiet)
	client := &Client{Transport: server.Client().Transport, Idle: 300 * time.Millisecond}
	files := Files{Dir: t.TempDir()}
	for _, prefix := range []string{"srs:", "rule-set:"} {
		for _, name := range []string{"declared", "endless", "quiet", "redirect"} {
			item := prefix + server.URL + "/" + name + ".srs"
			start := time.Now()
			if _, err := files.Download(context.Background(), client, item); err == nil {
				t.Fatalf("%s: downloaded", item)
			} else if name == "redirect" && err.Error() != "a redirect from https to http refused (lists.example.com)" {
				// as libcore's client says it: the schemes and the host, not the address
				t.Fatalf("%s: %v", item, err)
			} else {
				t.Logf("%s: %v", item, err)
			}
			if time.Since(start) > 20*time.Second {
				t.Fatalf("%s: took %v", item, time.Since(start))
			}
			if files.Path(item) != "" {
				t.Fatalf("%s: a file kept", item)
			}
		}
	}
	if entries, _ := os.ReadDir(files.Dir); len(entries) != 0 {
		t.Fatalf("left behind: %v", entries)
	}
}

// LooksValid is RuleSetFiles.looksValid.
func TestLooksValid(t *testing.T) {
	for head, want := range map[string]bool{"SRS\x01": true, "SRS": false, "SR": false, " \n{": true, "[": false, "": false} {
		format := "binary"
		if !strings.HasPrefix(head, "S") {
			format = "source"
		}
		if LooksValid([]byte(head), format) != want {
			t.Errorf("%q %s", head, format)
		}
	}
}

// RemoveUnused removes the files no rule names, and downloads left half done an hour ago.
func TestRemoveUnused(t *testing.T) {
	dir := t.TempDir()
	files := Files{Dir: dir}
	kept, gone := "srs:https://a.example/kept.srs", "srs:https://a.example/gone.srs"
	for _, name := range []string{nikoconf.RuleSetFileName(kept), nikoconf.RuleSetFileName(kept) + ".kinds",
		nikoconf.RuleSetFileName(gone), nikoconf.RuleSetFileName(gone) + ".kinds", "old.tmp", "new.tmp"} {
		os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600)
	}
	old := time.Now().Add(-2 * time.Hour)
	os.Chtimes(filepath.Join(dir, "old.tmp"), old, old)
	files.RemoveUnused([]string{kept}, []byte(`{"path":"`+files.Dir+`/`+nikoconf.RuleSetFileName(gone)+`"}`), time.Now())
	if files.Path(gone) == "" {
		t.Fatal("a file of the config that is kept is gone")
	}
	files.RemoveUnused([]string{kept}, nil, time.Now())
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 3 || files.Path(kept) == "" || files.Path(gone) != "" {
		t.Fatalf("%v", names)
	}
}
