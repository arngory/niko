package nikoresolvers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"libcore/gittags"
	"libcore/gittags/gittagstest"
)

func checker(s *gittagstest.Server, keys Keys) Checker {
	return Checker{Client: s.Client(), Keys: keys, Repository: s.Repository, GitBase: s.URL, RawBase: s.URL}
}

// commitOf is the fake commit of a release.
func commitOf(epoch, version uint64) string {
	return gittagstest.Commit(int(epoch)*1000000 + int(version))
}

// publish puts a release's tag and its three files, the signature under the name of the key's file, on the server.
func publish(s *gittagstest.Server, k testKey, f files) {
	epoch, version, _ := ParseTag(f.tag)
	commit := commitOf(epoch, version)
	s.AddTag(f.tag, commit, version%2 == 0) // annotated, and lightweight
	s.Put(commit, "manifest.json", f.manifest)
	s.Put(commit, SignatureName(k.pub), f.signature)
	s.Put(commit, "resolvers.json", f.resolvers)
}

func manifestRequests(s *gittagstest.Server) (n int) {
	for _, path := range s.RawRequests() {
		if strings.HasSuffix(path, "/manifest.json") {
			n++
		}
	}
	return n
}

func TestCheckTakesTheHighest(t *testing.T) {
	epoch0(t)
	s := gittagstest.New(t)
	for v := uint64(1); v <= 3; v++ {
		publish(s, key0, release(key0, 0, v, goodList()))
	}
	out, err := checker(s, testKeys).Check(context.Background(), Held{})
	if err != nil {
		t.Fatal(err)
	}
	r := out.Release
	if r == nil || r.Tag != "r0.3" || r.Commit != commitOf(0, 3) || out.Protocol != 2 || len(out.Alarms) != 0 || len(r.List.Entries) != 6 {
		t.Fatalf("%+v", out)
	}
	// the files of one release only, by the commit's SHA, never by the tag's name
	want := []string{"manifest.json", SignatureName(key0.pub), "resolvers.json"}
	paths := s.RawRequests()
	if len(paths) != 3 {
		t.Fatalf("%q", paths)
	}
	for i, name := range want {
		if paths[i] != "/arngory/niko-resolvers/"+commitOf(0, 3)+"/"+name {
			t.Errorf("%q", paths)
		}
	}
	// the held floor decides what is above it
	if out, err := checker(s, testKeys).Check(context.Background(), r.Held()); err != nil || out.Release != nil {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestCheckPassesOverWhatIsRefused(t *testing.T) {
	epoch0(t)
	list := goodList()
	s := gittagstest.New(t)
	publish(s, key0, release(key0, 0, 1, list))
	publish(s, key0, release(key0, 0, 2, list))
	// above them, each wrong in a way of its own, and the check goes on to the next
	bad := map[uint64]files{
		3: {tag: "r0.3", manifest: release(key0, 0, 3, list).manifest, signature: key0.signature("ED", release(key0, 0, 3, list).manifest, "niko-resolvers manifest r0.4"), resolvers: list},
		4: {tag: "r0.4", manifest: release(key0, 0, 4, list).manifest, signature: key0.signature("Ed", release(key0, 0, 4, list).manifest, "niko-resolvers manifest r0.4"), resolvers: list},
		// the tag r0.5 holds version 4's manifest, signed with r0.5's comment
		5: withManifest(key0, "r0.5", manifestText(list, "version", "4"), list),
	}
	for _, f := range bad {
		publish(s, key0, f)
	}
	// r0.6: a list that is not the manifest's
	f6 := release(key0, 0, 6, list)
	f6.resolvers = append([]byte(nil), list...)
	f6.resolvers[10] ^= 1
	publish(s, key0, f6)
	out, err := checker(s, testKeys).Check(context.Background(), Held{})
	if err != nil {
		t.Fatal(err)
	}
	// the 4 highest are r0.6, r0.5, r0.4, r0.3: none is acceptable, and the check says why of each; r0.2, which is
	// good, is the fifth and not looked at
	if out.Release != nil || len(out.Alarms) != 4 {
		t.Fatalf("%+v", out)
	}
	for i, want := range []string{"r0.6: ", "r0.5: ", "r0.4: ", "r0.3: "} {
		if !strings.HasPrefix(out.Alarms[i], want) {
			t.Errorf("alarm %d: %q", i, out.Alarms[i])
		}
	}
	for i, words := range []string{"SHA-256", "epoch 0, version 4", "legacy", "another trusted comment"} {
		if !strings.Contains(out.Alarms[i], words) {
			t.Errorf("alarm %d: %q, want %q", i, out.Alarms[i], words)
		}
	}
	if n := manifestRequests(s); n != 4 {
		t.Errorf("%d manifests fetched, the cap is 4", n)
	}
	// with r0.3 to r0.5 refused and nothing above them, the check reaches r0.2: three alarms, and it is the release
	s2 := gittagstest.New(t)
	publish(s2, key0, release(key0, 0, 1, list))
	publish(s2, key0, release(key0, 0, 2, list))
	publish(s2, key0, bad[3])
	publish(s2, key0, bad[4])
	publish(s2, key0, bad[5])
	out, err = checker(s2, testKeys).Check(context.Background(), Held{})
	if err != nil || out.Release == nil || out.Release.Tag != "r0.2" || len(out.Alarms) != 3 {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestFalseTagsAboveNeverHideTheRelease(t *testing.T) {
	epoch0(t)
	list := goodList()
	s := gittagstest.New(t)
	publish(s, key0, release(key0, 0, 8, list))
	// the false names: leading zero, a suffix, a branch-like name
	for _, name := range []string{"r0.09", "r0.9x", "r0.10-rc", "r0.0"} {
		s.AddTag(name, gittagstest.Commit(1), false)
	}
	out, err := checker(s, testKeys).Check(context.Background(), Held{})
	if err != nil || out.Release == nil || out.Release.Tag != "r0.8" {
		t.Fatalf("%+v %v", out, err)
	}
	if len(out.Alarms) != 4 || !strings.Contains(out.Alarms[0], `"r0.09"`) {
		t.Fatalf("%q", out.Alarms)
	}
	// only the real tag's files were asked for
	if n := manifestRequests(s); n != 1 {
		t.Errorf("%d manifests", n)
	}
}

func TestCheckNothingAboveHeld(t *testing.T) {
	epoch0(t)
	list := goodList()
	s := gittagstest.New(t)
	for v := uint64(1); v <= 5; v++ {
		publish(s, key0, release(key0, 0, v, list))
	}
	held := release(key0, 0, 5, list)
	// with only the version held, no request for a file at all: nothing is above it
	out, err := checker(s, testKeys).Check(context.Background(), Held{Epoch: 0, Version: 5})
	if err != nil || out.Release != nil || len(out.Events) != 0 || len(s.RawRequests()) != 0 {
		t.Fatalf("%+v %v %q", out, err, s.RawRequests())
	}
	// with its hash too, the held version's manifest is looked at once (one version, one manifest): it is the same
	out, err = checker(s, testKeys).Check(context.Background(), Held{Epoch: 0, Version: 5, ManifestSHA256: held.manifestSHA256})
	if err != nil || out.Release != nil || len(out.Events) != 0 || len(out.Alarms) != 0 {
		t.Fatalf("%+v %v", out, err)
	}
	if paths := s.RawRequests(); len(paths) != 1 || !strings.HasSuffix(paths[0], "/"+commitOf(0, 5)+"/manifest.json") {
		t.Fatalf("%q", paths)
	}
	// and when it is another one, it is refused and is an event: the held list stays, nothing is installed
	out, err = checker(s, testKeys).Check(context.Background(), Held{Epoch: 0, Version: 5, ManifestSHA256: SHA256Hex([]byte("another"))})
	if err != nil || out.Release != nil || len(out.Events) != 1 || len(out.Alarms) != 1 ||
		!strings.Contains(out.Events[0], "r0.5") || !strings.Contains(out.Events[0], "another manifest") {
		t.Fatalf("%+v %v", out, err)
	}
	// a request for it that fails is no event, and the check is not failed by it
	s.Raw.Status = http.StatusBadGateway
	out, err = checker(s, testKeys).Check(context.Background(), Held{Epoch: 0, Version: 5, ManifestSHA256: SHA256Hex([]byte("another"))})
	if err != nil || len(out.Events) != 0 || len(out.Alarms) != 1 {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestVersionsAtOrBelowHeldAreNotFetched(t *testing.T) {
	epoch0(t)
	list := goodList()
	s := gittagstest.New(t)
	for v := uint64(1); v <= 4; v++ {
		publish(s, key0, release(key0, 0, v, list))
	}
	publish(s, key0, release(key0, 0, 6, list))
	out, err := checker(s, testKeys).Check(context.Background(), Held{Epoch: 0, Version: 4})
	if err != nil || out.Release == nil || out.Release.Tag != "r0.6" {
		t.Fatalf("%+v %v", out, err)
	}
	if n := manifestRequests(s); n != 1 {
		t.Errorf("%d manifests", n)
	}
}

func TestEpochs(t *testing.T) {
	epoch0(t)
	list := goodList()
	s := gittagstest.New(t)
	publish(s, key0, release(key0, 0, 90, list))
	publish(s, key1, release(key1, 1, 1, list))
	publish(s, key1, release(key1, 1, 2, list))
	// an epoch with no key in the table is not asked for, and so is not read, whatever tags it has
	s.AddTag("r2.5", gittagstest.Commit(5), false)
	// a higher epoch supersedes any release of a lower one, however high its version
	out, err := checker(s, testKeys).Check(context.Background(), Held{Epoch: 0, Version: 89})
	if err != nil || out.Release == nil || out.Release.Tag != "r1.2" {
		t.Fatalf("%+v %v", out, err)
	}
	body := s.LastV2Body()
	if !strings.Contains(body, "ref-prefix refs/tags/r0.\n") || !strings.Contains(body, "ref-prefix refs/tags/r1.\n") || strings.Contains(body, "r2.") {
		t.Fatalf("%q", body)
	}
	// it never goes back: in epoch 1 the epoch 0 is not asked for at all
	out, err = checker(s, testKeys).Check(context.Background(), Held{Epoch: 1, Version: 1})
	if err != nil || out.Release == nil || out.Release.Tag != "r1.2" {
		t.Fatalf("%+v %v", out, err)
	}
	if body := s.LastV2Body(); strings.Contains(body, "r0.") {
		t.Fatalf("%q", body)
	}
	// with epoch 0 only in the table (a build with no key for 1), the tags of epoch 1 are not asked for
	out, err = checker(s, onlyEpoch).Check(context.Background(), Held{})
	if err != nil || out.Release == nil || out.Release.Tag != "r0.90" {
		t.Fatalf("%+v %v", out, err)
	}
	if body := s.LastV2Body(); strings.Contains(body, "r1.") {
		t.Fatalf("%q", body)
	}
	// a held epoch above every key of the table: nothing to read
	if _, err := checker(s, onlyEpoch).Check(context.Background(), Held{Epoch: 1}); !errors.Is(err, ErrEpoch) {
		t.Fatalf("%v", err)
	}
	// a build: no key for epoch 0 at all
	build, _ := BuildKeys()
	if _, err := checker(s, Keys{0: {{Minisign: key0.pub}}}).Check(context.Background(), Held{}); err != nil {
		t.Fatal(err)
	}
	lowestEpoch = 1
	if _, err := checker(s, Keys{0: {{Minisign: key0.pub}}}).Check(context.Background(), Held{}); !errors.Is(err, ErrEpoch) {
		t.Fatalf("%v", err)
	}
	if got := build.Epochs(0); len(got) != 1 || got[0] != 1 {
		t.Fatalf("%v", got)
	}
}

func TestV2ThenV0AndTheLimits(t *testing.T) {
	epoch0(t)
	list := goodList()
	s := gittagstest.New(t)
	publish(s, key0, release(key0, 0, 1, list))
	s.V2.Status = http.StatusBadRequest
	s.V0.Noise = 100
	out, err := checker(s, testKeys).Check(context.Background(), Held{})
	if err != nil || out.Release == nil || out.Protocol != 0 {
		t.Fatalf("%+v %v", out, err)
	}
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
		s := gittagstest.New(t)
		publish(s, key0, release(key0, 0, 1, list))
		s.V2.Status = status
		out, err := checker(s, testKeys).Check(context.Background(), Held{})
		if !errors.Is(err, gittags.ErrLimited) || out.Release != nil {
			t.Fatalf("%d: %+v %v", status, out, err)
		}
		if _, v0, _ := s.Hits(); v0 != 0 {
			t.Fatalf("%d: v0 after the limits", status)
		}
	}
}

func TestTheHighest4096(t *testing.T) {
	epoch0(t)
	list := goodList()
	s := gittagstest.New(t)
	publish(s, key0, release(key0, 0, 4100, list))
	for v := 1; v < 4100; v++ {
		s.AddTag(fmt.Sprintf("r0.%d", v), gittagstest.Commit(v), false)
	}
	out, err := checker(s, testKeys).Check(context.Background(), Held{})
	if err != nil || out.Release == nil || out.Release.Tag != "r0.4100" {
		t.Fatalf("%+v %v", out, err)
	}
	if len(out.Alarms) != 1 || out.Alarms[0] != "4 version tags below the 4096 highest not looked at" {
		t.Fatalf("%q", out.Alarms)
	}
}

func TestFilesThatAreNotThere(t *testing.T) {
	epoch0(t)
	list := goodList()
	f1, f2 := release(key0, 0, 1, list), release(key0, 0, 2, list)
	for name, c := range map[string]struct {
		damage func(s *gittagstest.Server)
		words  string
	}{
		"no signature file": {func(s *gittagstest.Server) { delete(s.Files[commitOf(0, 2)], SignatureName(key0.pub)) }, "no manifest.json."},
		"no manifest":       {func(s *gittagstest.Server) { delete(s.Files[commitOf(0, 2)], "manifest.json") }, "HTTP 404"},
		"no list":           {func(s *gittagstest.Server) { delete(s.Files[commitOf(0, 2)], "resolvers.json") }, "HTTP 404"},
		"a signature of a key's other name": {func(s *gittagstest.Server) {
			s.Files[commitOf(0, 2)]["manifest.json.minisig"] = s.Files[commitOf(0, 2)][SignatureName(key0.pub)]
			delete(s.Files[commitOf(0, 2)], SignatureName(key0.pub))
		}, "no manifest.json."},
		"a manifest over 4 KiB": {func(s *gittagstest.Server) {
			s.Files[commitOf(0, 2)]["manifest.json"] = append([]byte(nil), make([]byte, MaxManifestSize+1)...)
		}, "limit"},
		"a list longer than the manifest says": {func(s *gittagstest.Server) {
			s.Files[commitOf(0, 2)]["resolvers.json"] = append(append([]byte(nil), list...), ' ')
		}, "over"},
	} {
		s := gittagstest.New(t)
		publish(s, key0, f1)
		publish(s, key0, f2)
		c.damage(s)
		out, err := checker(s, testKeys).Check(context.Background(), Held{})
		// the damaged tag is an alarm and the one below it is taken
		if err != nil || out.Release == nil || out.Release.Tag != "r0.1" || len(out.Alarms) != 1 || !strings.Contains(out.Alarms[0], c.words) {
			t.Errorf("%s: %+v %v", name, out, err)
		}
	}
	// GitHub failing is a check that did not complete, never a tag passed over for the one below
	s := gittagstest.New(t)
	publish(s, key0, f1)
	publish(s, key0, f2)
	s.Raw.Status = http.StatusBadGateway
	out, err := checker(s, testKeys).Check(context.Background(), Held{})
	if !errors.Is(err, gittags.ErrUnavailable) || out.Release != nil {
		t.Errorf("%+v %v", out, err)
	}
	s.Raw.Status = http.StatusTooManyRequests
	if _, err := checker(s, testKeys).Check(context.Background(), Held{}); !errors.Is(err, gittags.ErrLimited) {
		t.Errorf("%v", err)
	}
}

func TestNoClientNoCheck(t *testing.T) {
	epoch0(t)
	if _, err := (Checker{Keys: testKeys}).Check(context.Background(), Held{}); err == nil {
		t.Fatal("a check with no client")
	}
}

func TestOneTagsFilesNeverHideAGoodOneBelow(t *testing.T) {
	epoch0(t)
	list := goodList()
	setup := func() *gittagstest.Server {
		s := gittagstest.New(t)
		publish(s, key0, release(key0, 0, 1, list))
		publish(s, key0, release(key0, 0, 2, list))
		return s
	}
	// an answer that is not what was asked for a file of the highest tag is that tag's alarm
	for _, status := range []int{http.StatusBadRequest, http.StatusGone, http.StatusUnavailableForLegalReasons, http.StatusTeapot} {
		for _, name := range []string{"manifest.json", SignatureName(key0.pub), "resolvers.json"} {
			s := setup()
			s.RawStatus = map[string]int{commitOf(0, 2) + "/" + name: status}
			out, err := checker(s, testKeys).Check(context.Background(), Held{})
			if err != nil || out.Release == nil || out.Release.Tag != "r0.1" || len(out.Alarms) != 1 || !strings.HasPrefix(out.Alarms[0], "r0.2: ") {
				t.Errorf("%d %s: %+v %v", status, name, out, err)
			}
		}
	}
	// a redirect off the host too
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("{}")) }))
	defer other.Close()
	s := setup()
	s.RawRedirect = map[string]string{commitOf(0, 2) + "/manifest.json": other.URL + "/manifest.json"}
	out, err := checker(s, testKeys).Check(context.Background(), Held{})
	if err != nil || out.Release == nil || out.Release.Tag != "r0.1" || len(out.Alarms) != 1 {
		t.Errorf("a redirect off the host: %+v %v", out, err)
	}
	// GitHub's limits and its 5xx are not of the tag: the check did not complete
	for status, kind := range map[int]error{http.StatusForbidden: gittags.ErrLimited, http.StatusTooManyRequests: gittags.ErrLimited,
		http.StatusInternalServerError: gittags.ErrUnavailable, http.StatusBadGateway: gittags.ErrUnavailable} {
		s := setup()
		s.RawStatus = map[string]int{commitOf(0, 2) + "/manifest.json": status}
		out, err := checker(s, testKeys).Check(context.Background(), Held{})
		if !errors.Is(err, kind) || out.Release != nil {
			t.Errorf("%d: %+v %v", status, out, err)
		}
	}
}

func TestTheEmbeddedSnapshotIsTheFloor(t *testing.T) {
	epoch0(t)
	list := goodList()
	s := gittagstest.New(t)
	for v := uint64(1); v <= 4; v++ {
		publish(s, key0, release(key0, 0, v, list))
	}
	c := checker(s, testKeys)
	c.Embedded = Held{Epoch: 0, Version: 4}
	// nothing held, and r0.4 is the snapshot: nothing is above it, and no file of r0.1 … r0.3 is fetched
	out, err := c.Check(context.Background(), Held{})
	if err != nil || out.Release != nil || len(s.RawRequests()) != 0 {
		t.Fatalf("%+v %v %q", out, err, s.RawRequests())
	}
	// a held release below the snapshot is raised to it
	if out, err := c.Check(context.Background(), Held{Epoch: 0, Version: 2}); err != nil || out.Release != nil || len(s.RawRequests()) != 0 {
		t.Fatalf("%+v %v", out, err)
	}
	publish(s, key0, release(key0, 0, 5, list))
	if out, err := c.Check(context.Background(), Held{Epoch: 0, Version: 2}); err != nil || out.Release == nil || out.Release.Tag != "r0.5" {
		t.Fatalf("%+v %v", out, err)
	}
	// the snapshot's epoch is the floor's: a release of a lower epoch is never taken
	c.Embedded = Held{Epoch: 1, Version: 1}
	if _, err := c.Check(context.Background(), Held{}); err != nil {
		t.Fatal(err)
	}
	if body := s.LastV2Body(); strings.Contains(body, "r0.") {
		t.Fatalf("%q", body)
	}
	// and the snapshot's hash makes the event possible with nothing held
	c.Embedded = Held{Epoch: 0, Version: 5, ManifestSHA256: SHA256Hex([]byte("another"))}
	if out, err := c.Check(context.Background(), Held{}); err != nil || len(out.Events) != 1 {
		t.Fatalf("%+v %v", out, err)
	}
	for name, c := range map[string]struct{ a, b, want Held }{
		"a higher version":   {Held{0, 3, "a"}, Held{0, 5, "b"}, Held{0, 5, "b"}},
		"a lower one":        {Held{0, 5, "a"}, Held{0, 3, "b"}, Held{0, 5, "a"}},
		"a higher epoch":     {Held{0, 50, "a"}, Held{1, 1, "b"}, Held{1, 1, "b"}},
		"the same version":   {Held{0, 5, "a"}, Held{0, 5, "b"}, Held{0, 5, "a"}},
		"the hash it lacked": {Held{0, 5, ""}, Held{0, 5, "b"}, Held{0, 5, "b"}},
		"nothing":            {Held{}, Held{}, Held{}},
	} {
		if got := c.a.Higher(c.b); got != c.want {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestTheCheckHasADeadline(t *testing.T) {
	epoch0(t)
	if DefaultCheckTimeout != 2*time.Minute {
		t.Fatal(DefaultCheckTimeout)
	}
	slow := func(edit func(s *gittagstest.Server)) *gittagstest.Server {
		s := gittagstest.New(t)
		publish(s, key0, release(key0, 0, 1, goodList()))
		edit(s)
		return s
	}
	c := Checker{Keys: testKeys, Timeout: 100 * time.Millisecond}
	for name, s := range map[string]*gittagstest.Server{
		"the list": slow(func(s *gittagstest.Server) { s.V2.Delay, s.V0.Delay = 5*time.Second, 5*time.Second }),
		// a server that answers the list and then stalls on the files
		"the files": slow(func(s *gittagstest.Server) { s.Raw.Delay = 5 * time.Second }),
	} {
		c.Client, c.Repository, c.GitBase, c.RawBase = s.Client(), s.Repository, s.URL, s.URL
		start := time.Now()
		if _, err := c.Check(context.Background(), Held{}); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
			t.Fatalf("%s: %v after %v", name, err, time.Since(start))
		}
	}
	s := slow(func(s *gittagstest.Server) { s.Raw.Delay = 5 * time.Second })
	c.Client, c.Repository, c.GitBase, c.RawBase = s.Client(), s.Repository, s.URL, s.URL
	// a caller's own deadline, shorter, holds
	c.Timeout = time.Minute
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := c.Check(ctx, Held{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%v", err)
	}
	// and an address that is not https is refused outside the tests
	gittagstest.Strict(t)
	if _, err := checker(s, testKeys).Check(context.Background(), Held{}); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("%v", err)
	}
}

func TestFetchTakesOneTagWhateverIsHeld(t *testing.T) {
	epoch0(t)
	s := gittagstest.New(t)
	for v := uint64(1); v <= 3; v++ {
		publish(s, key0, release(key0, 0, v, goodList()))
	}
	r, err := checker(s, testKeys).Fetch(context.Background(), "r0.2")
	if err != nil || r.Tag != "r0.2" || r.Commit != commitOf(0, 2) {
		t.Fatalf("%+v %v", r, err)
	}
	for _, name := range []string{"r0.9", "r0.02", "main", "r5.1"} {
		if r, err := checker(s, testKeys).Fetch(context.Background(), name); err == nil || r != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a false tag's files are refused as a check refuses them
	s2 := gittagstest.New(t)
	bad := release(key0, 0, 1, goodList())
	bad.signature = otherKey.sign(bad.manifest, bad.tag)
	publish(s2, key0, bad)
	if _, err := checker(s2, testKeys).Fetch(context.Background(), "r0.1"); !errors.Is(err, ErrSignature) {
		t.Fatalf("%v", err)
	}
}
