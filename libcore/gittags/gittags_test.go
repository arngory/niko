package gittags

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"libcore/gittags/gittagstest"
)

func source(s *gittagstest.Server) Source {
	return Source{Client: s.Client(), Repository: s.Repository, GitBase: s.URL, RawBase: s.URL}
}

func names(tags []Tag) []string {
	var out []string
	for _, tag := range tags {
		out = append(out, tag.Name)
	}
	return out
}

func query(held Version, epochs ...uint64) Query {
	return Query{Prefix: "r", Epochs: epochs, Held: held}
}

func TestListV2(t *testing.T) {
	s := gittagstest.New(t)
	s.AddTag("r1.1", gittagstest.Commit(11), false)
	s.AddTag("r1.2", gittagstest.Commit(12), true) // annotated: the peeled commit is the release's
	s.AddTag("r1.10", gittagstest.Commit(20), false)
	s.AddTag("r2.1", gittagstest.Commit(21), false)
	s.AddTag("r3.1", gittagstest.Commit(31), false) // an epoch the reader does not take
	s.AddTag("m1.9", gittagstest.Commit(99), false) // another prefix
	s.Refs = append(s.Refs, gittagstest.Ref{Name: "refs/heads/r1.77", OID: gittagstest.Commit(77)})
	result, err := source(s).List(context.Background(), query(Version{1, 1}, 1, 2))
	if err != nil {
		t.Fatal(err)
	}
	if result.Protocol != 2 || len(result.Alarms) != 0 {
		t.Fatalf("%+v", result)
	}
	// the highest first, epochs before versions; r1.1 is the held one
	if got := strings.Join(names(result.Tags), " "); got != "r2.1 r1.10 r1.2" {
		t.Fatalf("%s", got)
	}
	if result.Tags[2].Commit != gittagstest.Commit(12) || result.Tags[2].Version != (Version{1, 2}) {
		t.Fatalf("the annotated tag is not read at its peeled commit: %+v", result.Tags[2])
	}
	// the request is the one of RELEASES.md §1.1: ls-refs, a delimiter, peel, a ref-prefix for each epoch, a flush
	want := "0014command=ls-refs\n0001" + "0009peel\n" + "001dref-prefix refs/tags/r1.\n" + "001dref-prefix refs/tags/r2.\n" + "0000"
	if got := s.LastV2Body(); got != want {
		t.Fatalf("the request %q, want %q", got, want)
	}
	if v2, v0, _ := s.Hits(); v2 != 1 || v0 != 0 {
		t.Fatalf("hits v2 %d v0 %d", v2, v0)
	}
}

func TestListV0AfterV2Failed(t *testing.T) {
	for name, fault := range map[string]gittagstest.Fault{
		"another status":       {Status: http.StatusBadRequest},
		"a server error":       {Status: http.StatusBadGateway},
		"not found":            {Status: http.StatusNotFound},
		"another Content-Type": {ContentType: "text/html"},
		"not pkt-lines":        {Body: []byte("<html>a portal</html>")},
		"cut before the flush": {Cut: true},
	} {
		s := gittagstest.New(t)
		s.V2 = fault
		s.AddTag("r1.1", gittagstest.Commit(11), false)
		s.AddTag("r1.2", gittagstest.Commit(12), true)
		s.AddTag("r2.5", gittagstest.Commit(25), false) // an epoch not taken: v0 lists it, the reader passes over it
		s.V0.Noise = 50
		result, err := source(s).List(context.Background(), query(Version{}, 1))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if result.Protocol != 0 || strings.Join(names(result.Tags), " ") != "r1.2 r1.1" || len(result.Alarms) != 0 {
			t.Errorf("%s: %+v", name, result)
		}
		if result.Tags[0].Commit != gittagstest.Commit(12) {
			t.Errorf("%s: v0's peeled line is not taken: %+v", name, result.Tags[0])
		}
		if v2, v0, _ := s.Hits(); v2 != 1 || v0 != 1 {
			t.Errorf("%s: hits v2 %d v0 %d", name, v2, v0)
		}
	}
}

func TestNoV0AfterLimits(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
		s := gittagstest.New(t)
		s.V2.Status = status
		s.AddTag("r1.1", gittagstest.Commit(11), false)
		_, err := source(s).List(context.Background(), query(Version{}, 1))
		if !errors.Is(err, ErrLimited) {
			t.Errorf("%d: %v", status, err)
		}
		if v2, v0, _ := s.Hits(); v2 != 1 || v0 != 0 {
			t.Errorf("%d: v0 was asked after the limits: v2 %d v0 %d", status, v2, v0)
		}
	}
	// a 403 of v0 itself is the same error
	s := gittagstest.New(t)
	s.V2.Status = http.StatusBadRequest
	s.V0.Status = http.StatusForbidden
	if _, err := source(s).List(context.Background(), query(Version{}, 1)); !errors.Is(err, ErrLimited) {
		t.Errorf("v0's 403: %v", err)
	}
}

func TestV0Alone(t *testing.T) {
	// both protocols failing is an error and not an empty list
	s := gittagstest.New(t)
	s.V2.Status = http.StatusBadRequest
	s.V0.Cut = true
	s.AddTag("r1.1", gittagstest.Commit(11), false)
	_, err := source(s).List(context.Background(), query(Version{}, 1))
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("a v0 list cut before its flush: %v", err)
	}
	// an empty repository
	s = gittagstest.New(t)
	s.V2.Status = http.StatusBadRequest
	result, err := source(s).List(context.Background(), query(Version{}, 1))
	if err != nil || len(result.Tags) != 0 || result.Protocol != 0 {
		t.Fatalf("%+v %v", result, err)
	}
	// v0 that answers v2's capabilities has not heard of what was asked
	s = gittagstest.New(t)
	s.V2.Status = http.StatusBadRequest
	s.V0.Body = []byte("001e# service=git-upload-pack\n0000000eversion 2\n0000")
	if _, err := source(s).List(context.Background(), query(Version{}, 1)); !errors.Is(err, ErrAnswer) {
		t.Fatalf("v2 to a v0 request: %v", err)
	}
}

// 4096 is the cap of the tags kept; the rest are counted, as one alarm line
func TestTheHighest4096(t *testing.T) {
	for _, protocol := range []int{2, 0} {
		s := gittagstest.New(t)
		if protocol == 0 {
			s.V2.Status = http.StatusBadRequest
		}
		const total = 5000
		// out of order, so that the highest are not the last ones
		for i := 0; i < total; i++ {
			n := (i*7919)%total + 1
			s.AddTag(fmt.Sprintf("r1.%d", n), gittagstest.Commit(n), i%3 == 0)
		}
		result, err := source(s).List(context.Background(), query(Version{1, 100}, 1))
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Tags) != 4096 || result.Tags[0].N != total || result.Tags[4095].N != total-4095 {
			t.Fatalf("protocol %d: %d tags, from %d to %d", protocol, len(result.Tags), result.Tags[0].N, result.Tags[len(result.Tags)-1].N)
		}
		for i, tag := range result.Tags {
			if tag.N != uint64(total-i) || tag.Commit != gittagstest.Commit(int(tag.N)) {
				t.Fatalf("protocol %d: tag %d is %+v", protocol, i, tag)
			}
		}
		// 5000 tags, 100 of them at or below the held version, 4096 kept: 804 only counted
		if len(result.Alarms) != 1 || result.Alarms[0] != "804 version tags below the 4096 highest not looked at" {
			t.Fatalf("protocol %d: %q", protocol, result.Alarms)
		}
	}
	// exactly 4096 above the held one: no alarm
	s := gittagstest.New(t)
	for n := 1; n <= 4096; n++ {
		s.AddTag(fmt.Sprintf("r1.%d", n), gittagstest.Commit(n), false)
	}
	result, err := source(s).List(context.Background(), query(Version{}, 1))
	if err != nil || len(result.Tags) != 4096 || len(result.Alarms) != 0 {
		t.Fatalf("%d tags, %q, %v", len(result.Tags), result.Alarms, err)
	}
}

func TestFalseNames(t *testing.T) {
	s := gittagstest.New(t)
	s.AddTag("r1.5", gittagstest.Commit(5), false)
	for _, name := range []string{"r1.08", "r1.x", "r1.", "r1.5.1", "r1.0", "r1.-3", "r1.9007199254740993", "r1.5-rc1",
		"r1.00", "r1.+4", "r1.1e3", "r1.07", "r1.1_"} {
		s.AddTag(name, gittagstest.Commit(1), false)
	}
	// not under a ref-prefix at all: no alarm, only bytes
	for _, name := range []string{"r01.5", "r10.5", "rx1.5", "r.5", "r1", "v1.5", "r2.08"} {
		s.AddTag(name, gittagstest.Commit(1), false)
	}
	s.AddTag("r1."+strings.Repeat("9", 300), gittagstest.Commit(1), false)
	for _, protocol := range []int{2, 0} {
		if protocol == 0 {
			s.V2.Status = http.StatusBadRequest
		}
		result, err := source(s).List(context.Background(), query(Version{}, 1))
		if err != nil {
			t.Fatal(err)
		}
		// the canonical one is not hidden by the false ones around it
		if strings.Join(names(result.Tags), " ") != "r1.5" {
			t.Fatalf("%v", names(result.Tags))
		}
		// 14 false names: 8 lines of their own and one line for the 6 others
		if len(result.Alarms) != 9 {
			t.Fatalf("protocol %d: %d alarms: %q", protocol, len(result.Alarms), result.Alarms)
		}
		if result.Alarms[0] != `a false tag name: "r1.08"` || result.Alarms[8] != "6 more false tag names" {
			t.Fatalf("protocol %d: %q", protocol, result.Alarms)
		}
	}
	// a ref name over 256 bytes is cut, and is not canonical
	s = gittagstest.New(t)
	long := "r1." + strings.Repeat("1", 300)
	s.AddTag(long, gittagstest.Commit(1), false)
	result, err := source(s).List(context.Background(), query(Version{}, 1))
	if err != nil || len(result.Tags) != 0 || len(result.Alarms) != 1 || result.Alarms[0] != fmt.Sprintf("a false tag name: %q", long[:256]) {
		t.Fatalf("%q %v", result.Alarms, err)
	}
}

func TestCapsOfTheAnswer(t *testing.T) {
	// v0 lists every ref of the repository: a stream of more than 64 MiB is read as far as the cap and no further,
	// and the check did not complete. Chunked: no length tells it beforehand
	s := gittagstest.New(t)
	s.V2.Status = http.StatusBadRequest
	s.AddTag("r1.1", gittagstest.Commit(11), false)
	s.V0.Noise, s.V0.NoiseBytes, s.V0.Chunked = 360000, 140, true // about 64 MiB and a half of refs/pull/<n>/head
	_, err := source(s).List(context.Background(), query(Version{}, 1))
	if !errors.Is(err, ErrIncomplete) || !errors.Is(err, ErrTooLarge) {
		t.Fatalf("an answer over 64 MiB: %v", err)
	}
	// by its length at once
	s = gittagstest.New(t)
	s.V2.Status = http.StatusBadRequest
	s.V0.Noise, s.V0.NoiseBytes = 100, 100
	q := query(Version{}, 1)
	q.Limits.MaxAnswer = 4096
	if _, err := source(s).List(context.Background(), q); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("an answer over the cap, by its length: %v", err)
	}
	// an answer of the cap's size is whole; one byte more is not
	s = gittagstest.New(t)
	s.AddTag("r1.1", gittagstest.Commit(11), false)
	s.V2.Chunked = true
	q.Limits.MaxAnswer = int64(len("0036" + gittagstest.Commit(11) + " refs/tags/r1.1\n" + "0000"))
	if result, err := source(s).List(context.Background(), q); err != nil || len(result.Tags) != 1 {
		t.Fatalf("an answer of exactly the cap: %+v %v", result, err)
	}
	q.Limits.MaxAnswer--
	s.V0.Status = http.StatusBadRequest // so that the failure of v2 shows
	if _, err := source(s).List(context.Background(), q); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("an answer of the cap and a byte: %v", err)
	}
	// v2 over its cap: no v0, which is longer still
	if v2, v0, _ := s.Hits(); v2 != 2 || v0 != 0 {
		t.Fatalf("v0 after v2's answer over the cap: v2 %d v0 %d", v2, v0)
	}
}

func TestRedirects(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("elsewhere")) }))
	defer other.Close()
	s := gittagstest.New(t)
	s.AddTag("r1.1", gittagstest.Commit(11), false)
	// GitHub moves a renamed repository on its own host; a redirect off the host, or of the POST, is refused
	moved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer moved.Close()
	src := Source{Client: moved.Client(), Repository: s.Repository, GitBase: moved.URL, RawBase: moved.URL}
	if _, err := src.List(context.Background(), query(Version{}, 1)); !errors.Is(err, ErrAnswer) {
		t.Fatalf("a redirect off the host: %v", err)
	}
	if _, err := src.Raw(context.Background(), gittagstest.Commit(1), "resolvers.json", 100); !errors.Is(err, ErrAnswer) {
		t.Fatalf("a redirect off the host, of a file: %v", err)
	}
}

func TestRaw(t *testing.T) {
	s := gittagstest.New(t)
	commit := gittagstest.Commit(7)
	s.Put(commit, "manifest.json", []byte(`{"v":1}`))
	s.Put(commit, "big.json", make([]byte, 5000))
	src := source(s)
	ctx := context.Background()
	if got, err := src.Raw(ctx, commit, "manifest.json", 100); err != nil || string(got) != `{"v":1}` {
		t.Fatalf("%q %v", got, err)
	}
	if got, err := src.Raw(ctx, commit, "manifest.json", 7); err != nil || len(got) != 7 {
		t.Fatalf("a file of exactly the cap: %q %v", got, err)
	}
	if _, err := src.Raw(ctx, commit, "manifest.json", 6); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("a file a byte over: %v", err)
	}
	if _, err := src.Raw(ctx, commit, "big.json", 1000); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("a long file: %v", err)
	}
	// without a length, only the cap and a byte is read
	s.Raw.Chunked = true
	if _, err := src.Raw(ctx, commit, "big.json", 1000); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("a long file, chunked: %v", err)
	}
	if _, err := src.Raw(ctx, commit, "nothing.json", 100); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a missing file: %v", err)
	}
	for _, commit := range []string{"r1.5", "", strings.Repeat("A", 40), strings.Repeat("a", 39)} {
		if _, err := src.Raw(ctx, commit, "manifest.json", 100); !errors.Is(err, ErrAnswer) {
			t.Errorf("the commit %q: %v", commit, err)
		}
	}
	for _, name := range []string{"", "../x", "a/../b", "a b", "a?b", "/x", "x/"} {
		if _, err := src.Raw(ctx, commit, name, 100); err == nil {
			t.Errorf("the name %q", name)
		}
	}
	// the address is by the commit's SHA
	if address, _ := src.RawURL(commit, "manifest.json"); address != s.URL+"/arngory/niko-resolvers/"+commit+"/manifest.json" {
		t.Fatal(address)
	}
	if address, _ := (Source{Repository: "arngory/niko-resolvers"}).RawURL(commit, "manifest.json"); !strings.HasPrefix(address, "https://raw.githubusercontent.com/arngory/niko-resolvers/") {
		t.Fatal(address)
	}
}

func TestNoClientNoDial(t *testing.T) {
	if _, err := (Source{Repository: "arngory/niko-resolvers"}).List(context.Background(), query(Version{}, 1)); err == nil {
		t.Fatal("a listing with no client")
	}
	if _, err := (Source{Repository: "arngory/niko-resolvers"}).Raw(context.Background(), gittagstest.Commit(1), "x", 1); err == nil {
		t.Fatal("a file with no client")
	}
	for _, repository := range []string{"", "x", "a/b/c", "a/b c"} {
		if _, err := (Source{Client: http.DefaultClient, Repository: repository}).List(context.Background(), query(Version{}, 1)); err == nil {
			t.Errorf("the repository %q", repository)
		}
	}
	// no epoch to read, no request
	s := gittagstest.New(t)
	if result, err := source(s).List(context.Background(), query(Version{})); err != nil || len(result.Tags) != 0 {
		t.Fatalf("%+v %v", result, err)
	}
	if v2, v0, _ := s.Hits(); v2+v0 != 0 {
		t.Fatal("a request for no epoch")
	}
	for _, prefix := range []string{"", "r/", "r ", "r^"} {
		q := query(Version{}, 1)
		q.Prefix = prefix
		if _, err := source(s).List(context.Background(), q); err == nil {
			t.Errorf("the prefix %q", prefix)
		}
	}
}

func TestStopsWithTheContext(t *testing.T) {
	s := gittagstest.New(t)
	s.V2.Status = http.StatusBadRequest
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := source(s).List(ctx, query(Version{}, 1)); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	if _, v0, _ := s.Hits(); v0 != 0 {
		t.Fatal("v0 after the context was done")
	}
}

func TestVersionOrder(t *testing.T) {
	for _, c := range []struct {
		a, b Version
		less bool
	}{{Version{1, 5}, Version{1, 6}, true}, {Version{1, 6}, Version{1, 5}, false}, {Version{1, 5}, Version{1, 5}, false},
		{Version{1, 900}, Version{2, 1}, true}, {Version{2, 1}, Version{1, 900}, false}, {Version{0, 0}, Version{0, 1}, true}} {
		if c.a.Less(c.b) != c.less {
			t.Errorf("%v < %v", c.a, c.b)
		}
	}
}

// other refs by name (rules-v1's freshness branch) and the answer's Date, for the readers that need them
func TestNamedRefsAndDate(t *testing.T) {
	for _, protocol := range []int{2, 0} {
		s := gittagstest.New(t)
		if protocol == 0 {
			s.V2.Status = http.StatusBadRequest
		}
		s.AddTag("r1.1", gittagstest.Commit(11), false)
		s.Refs = append(s.Refs,
			gittagstest.Ref{Name: "refs/heads/timestamp-e1", OID: gittagstest.Commit(500)},
			gittagstest.Ref{Name: "refs/heads/timestamp-e2", OID: gittagstest.Commit(501)},
			gittagstest.Ref{Name: "refs/heads/timestamp-e1-old", OID: gittagstest.Commit(502)})
		q := query(Version{}, 1)
		q.Refs = []string{"refs/heads/timestamp-e1", "refs/heads/not-there"}
		result, err := source(s).List(context.Background(), q)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Refs) != 1 || result.Refs["refs/heads/timestamp-e1"] != gittagstest.Commit(500) || len(result.Tags) != 1 {
			t.Fatalf("protocol %d: %+v", protocol, result)
		}
		if result.Date.IsZero() || result.Protocol != protocol {
			t.Fatalf("protocol %d: %+v", protocol, result)
		}
		if protocol == 2 && !strings.Contains(s.LastV2Body(), "ref-prefix refs/heads/timestamp-e1\n") {
			t.Fatalf("%q", s.LastV2Body())
		}
		// only refs of that name: the branch alone needs no epoch
		q = Query{Prefix: "r", Refs: []string{"refs/heads/timestamp-e1"}}
		if result, err := source(s).List(context.Background(), q); err != nil || len(result.Tags) != 0 || len(result.Refs) != 1 {
			t.Fatalf("%+v %v", result, err)
		}
	}
	if _, err := source(gittagstest.New(t)).List(context.Background(), Query{Prefix: "r", Epochs: []uint64{1}, Refs: []string{"heads/x"}}); err == nil {
		t.Fatal("a ref that is not a full name")
	}
}
