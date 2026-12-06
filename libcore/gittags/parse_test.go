package gittags

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"libcore/gittags/gittagstest"
	"libcore/gittags/internal/insecure"
)

func reader(text string) *pktReader {
	return &pktReader{r: bufio.NewReader(strings.NewReader(text))}
}

func TestPktLengths(t *testing.T) {
	// the special packets, data, and the longest line git writes
	for text, kind := range map[string]int{"0000": pktFlush, "0001": pktDelim, "0002": pktEnd, "0008abcd": pktData, "0004": pktData} {
		if got, _, err := reader(text).next(); err != nil || got != kind {
			t.Errorf("%q: %d %v", text, got, err)
		}
	}
	long := fmt.Sprintf("%04x%s", maxPktLine, strings.Repeat("a", maxPktLine-4))
	if kind, data, err := reader(long).next(); err != nil || kind != pktData || len(data) != maxPktLine-4 {
		t.Errorf("the longest line: %d %d %v", kind, len(data), err)
	}
	for name, text := range map[string]string{
		"a length of 3":           "0003",
		"a length over the limit": fmt.Sprintf("%04x%s", maxPktLine+1, strings.Repeat("a", maxPktLine)),
		"ffff":                    "ffff",
		"not hex":                 "zzzz",
		"a sign":                  "+008abcd",
		"a space":                 " 008abcd",
		"a line cut short":        "0010abc",
		"the length cut":          "00",
		"a long line cut short":   fmt.Sprintf("%04x%s", maxPktLine, strings.Repeat("a", 1000)),
		"a length of 3, upper":    "000F",
	} {
		kind, _, err := reader(text).next()
		if name == "a length of 3, upper" {
			// 000F is a line of 15 bytes with nothing after it: cut
			if !errors.Is(err, ErrIncomplete) {
				t.Errorf("%s: %d %v", name, kind, err)
			}
			continue
		}
		if err == nil || !errors.Is(err, ErrAnswer) && !errors.Is(err, ErrIncomplete) {
			t.Errorf("%s: %d %v", name, kind, err)
		}
	}
	// the end of the body before a flush is not whole
	if _, _, err := reader("").next(); !errors.Is(err, ErrIncomplete) {
		t.Errorf("an empty body: %v", err)
	}
}

// lists through v0 with a hand-written body: v2 refused, so that v0's reading is what is judged
func v0Body(t *testing.T, lines ...string) (Result, error) {
	t.Helper()
	var body bytes.Buffer
	writePkt(&body, "# service=git-upload-pack\n")
	body.WriteString("0000")
	for _, line := range lines {
		writePkt(&body, line+"\n")
	}
	body.WriteString("0000")
	s := gittagstest.New(t)
	s.V2.Status = http.StatusBadRequest
	s.V0.Body = body.Bytes()
	return source(s).List(context.Background(), query(Version{}, 1))
}

func TestPeeledLines(t *testing.T) {
	a, b, c := gittagstest.Commit(1), gittagstest.Commit(2), gittagstest.Commit(3)
	// an annotated tag, and the peeled line of a ref that is not under a ref-prefix (a tag of another name), passed over
	result, err := v0Body(t,
		a+" refs/tags/v1.0\x00multi_ack", b+" refs/tags/v1.0^{}", a+" refs/tags/r1.5", c+" refs/tags/r1.5^{}", a+" refs/tags/r1.6")
	if err != nil || len(result.Tags) != 2 || result.Tags[1].Commit != c || result.Tags[0].Commit != a {
		t.Fatalf("%+v %v", result, err)
	}
	for name, lines := range map[string][]string{
		"a peeled line with no ref before it": {a + " refs/tags/r1.5^{}"},
		"a peeled line of another ref":        {a + " refs/tags/r1.5", c + " refs/tags/r1.6^{}"},
		"a peeled line of a ref before":       {a + " refs/tags/r1.5", a + " refs/tags/r1.6", c + " refs/tags/r1.5^{}"},
		"two peeled lines":                    {a + " refs/tags/r1.5", c + " refs/tags/r1.5^{}", b + " refs/tags/r1.5^{}"},
		"a peeled line that is no object":     {a + " refs/tags/r1.5", "xyz refs/tags/r1.5^{}"},
		"a ref with no object":                {"refs/tags/r1.5"},
		"an object of upper case":             {strings.ToUpper(gittagstest.Commit(0xabcdef)) + " refs/tags/r1.5"},
	} {
		if _, err := v0Body(t, lines...); !errors.Is(err, ErrAnswer) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// v2: a peeled attribute is of its own line, and only an object is one
	s := gittagstest.New(t)
	s.V2.Body = []byte(fmt.Sprintf("%04x%s0000", 4+len(a)+len(" refs/tags/r1.5 peeled:")+3, a+" refs/tags/r1.5 peeled:xyz\n"))
	s.V0.Status = http.StatusBadRequest
	if _, err := source(s).List(context.Background(), query(Version{}, 1)); err == nil {
		t.Error("a peeled attribute that is no object")
	}
}

// a redirect of the POST, to the same host, is refused whatever its status: only a GET is followed
func TestRedirectOfThePOST(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusSeeOther, http.StatusMovedPermanently, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		s := gittagstest.New(t)
		s.AddTag("r1.1", gittagstest.Commit(11), false)
		hits := 0
		mux := http.NewServeMux()
		mux.HandleFunc("/moved/", func(w http.ResponseWriter, r *http.Request) { hits++; w.WriteHeader(http.StatusOK) })
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				http.Redirect(w, r, "/moved/git-upload-pack", status)
				return
			}
			// the v0 fallback goes to the fake itself
			proxy := httptest.NewRecorder()
			s.Config.Handler.ServeHTTP(proxy, r)
			for k, v := range proxy.Header() {
				w.Header()[k] = v
			}
			w.WriteHeader(proxy.Code)
			w.Write(proxy.Body.Bytes())
		})
		front := httptest.NewServer(mux)
		src := Source{Client: front.Client(), Repository: s.Repository, GitBase: front.URL, RawBase: front.URL}
		result, err := src.List(context.Background(), query(Version{}, 1))
		front.Close()
		// v2's redirect is refused as an answer that is not as asked, and v0 is read
		if err != nil || result.Protocol != 0 || len(result.Tags) != 1 || hits != 0 {
			t.Errorf("%d: %+v %v, %d hits on the target", status, result, err, hits)
		}
	}
}

func TestHTTPIsNotTaken(t *testing.T) {
	s := gittagstest.New(t)
	s.AddTag("r1.1", gittagstest.Commit(11), false)
	src := source(s)
	if _, err := src.List(context.Background(), query(Version{}, 1)); err != nil {
		t.Fatal(err)
	}
	insecure.Allowed.Store(false)
	defer insecure.Allowed.Store(true)
	if _, err := src.List(context.Background(), query(Version{}, 1)); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("http:// with the switch off: %v", err)
	}
	if _, err := src.Raw(context.Background(), gittagstest.Commit(1), "manifest.json", 10); err == nil {
		t.Fatal("a file over http://")
	}
	for _, base := range []string{"ftp://github.com", "//github.com", "github.com", "https://", "https://user@github.com", "https://github.com/?x=1"} {
		if _, err := (Source{Client: s.Client(), Repository: s.Repository, GitBase: base}).List(context.Background(), query(Version{}, 1)); err == nil {
			t.Errorf("the base %q", base)
		}
	}
	// the defaults are https
	if err := (Source{Client: s.Client(), Repository: s.Repository}).validate(); err != nil {
		t.Fatal(err)
	}
}

// a RoundTripper may leave Response.Request empty
type noRequest struct{ http.RoundTripper }

func (n noRequest) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := n.RoundTripper.RoundTrip(r)
	if response != nil {
		response.Request = nil
	}
	return response, err
}

func TestNoRequestInTheResponse(t *testing.T) {
	s := gittagstest.New(t)
	s.AddTag("r1.1", gittagstest.Commit(11), false)
	s.Put(gittagstest.Commit(11), "manifest.json", []byte("{}"))
	client := *s.Client()
	client.Transport = noRequest{client.Transport}
	src := Source{Client: &client, Repository: s.Repository, GitBase: s.URL, RawBase: s.URL}
	if result, err := src.List(context.Background(), query(Version{}, 1)); err != nil || len(result.Tags) != 1 || result.Protocol != 2 {
		t.Fatalf("v2: %+v %v", result, err)
	}
	s.V2.Status = http.StatusBadRequest
	if result, err := src.List(context.Background(), query(Version{}, 1)); err != nil || len(result.Tags) != 1 || result.Protocol != 0 {
		t.Fatalf("v0: %+v %v", result, err)
	}
	if got, err := src.Raw(context.Background(), gittagstest.Commit(11), "manifest.json", 10); err != nil || string(got) != "{}" {
		t.Fatalf("%q %v", got, err)
	}
	// a wrong Content-Type is an error that names the request, not a crash
	s.V0.ContentType = "text/html"
	if _, err := src.List(context.Background(), query(Version{}, 1)); !errors.Is(err, ErrAnswer) {
		t.Fatalf("%v", err)
	}
}
