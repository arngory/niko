// Package gittagstest is a fake GitHub for the tests of gittags and of the readers built on it: a repository's refs
// served by git smart-HTTP (protocol v2's ls-refs and the v0 advertisement) and its files by commit, with the faults a
// test wants to see read: another status, another Content-Type, a list cut off, noise refs, a stream longer than a
// cap. It is test support: nothing in a build imports it.
package gittagstest

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"libcore/gittags/internal/insecure"
)

// Ref is a ref of the fake repository. Peeled, when set, is the commit of an annotated tag.
type Ref struct {
	Name, OID, Peeled string
}

// Fault is how one of the endpoints misbehaves; the zero value is an honest answer.
type Fault struct {
	// Status is another status than 200.
	Status int
	// ContentType is another Content-Type than git's.
	ContentType string
	// Body is this instead of the list, as it is.
	Body []byte
	// Cut leaves out the list's final flush (and is cut there).
	Cut bool
	// Noise is how many refs/pull/<n>/head refs the v0 advertisement carries before the others; NoiseBytes pads each
	// of them with a ref name of that many more bytes.
	Noise, NoiseBytes int
	// Chunked sends the answer with no Content-Length.
	Chunked bool
	// Delay holds the answer back, unless the request is given up first.
	Delay time.Duration
}

// Server is the fake. Set its fields before the first request, or hold the lock.
type Server struct {
	*httptest.Server
	Repository string
	Refs       []Ref
	// Files are the files by commit and name, as raw.githubusercontent.com serves them
	Files map[string]map[string][]byte
	// RawStatus answers the file "<commit>/<name>" with another status; RawRedirect redirects it to an address.
	RawStatus   map[string]int
	RawRedirect map[string]string

	V2, V0, Raw Fault

	mu sync.Mutex
	// HitsV2, HitsV0 and HitsRaw count the requests of each endpoint; LastV2 is the body of the last v2 request
	HitsV2, HitsV0, HitsRaw int
	LastV2                  []byte
	rawPaths                []string
}

// New starts a fake of the repository "arngory/niko-resolvers".
func New(t testing.TB) *Server {
	// the fake speaks http://; no other code can turn this on
	insecure.Allowed.Store(true)
	s := &Server{Repository: "arngory/niko-resolvers", Files: map[string]map[string][]byte{}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

// Hits is the counts of the requests, safely.
func (s *Server) Hits() (v2, v0, raw int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.HitsV2, s.HitsV0, s.HitsRaw
}

// RawRequests are the paths asked of the raw endpoint, in order: "/<repository>/<commit>/<name>".
func (s *Server) RawRequests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.rawPaths...)
}

// LastV2Body is the body of the last ls-refs request.
func (s *Server) LastV2Body() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.LastV2)
}

// Commit is a fake commit's SHA made of a number: 40 lower-case hex digits.
func Commit(n int) string {
	return fmt.Sprintf("%040x", n)
}

// AddTag adds the tag name ("r1.5") at the commit; annotated, the tag has an object of its own and the commit is
// the peeled one.
func (s *Server) AddTag(name, commit string, annotated bool) {
	ref := Ref{Name: "refs/tags/" + name, OID: commit}
	if annotated {
		ref.OID, ref.Peeled = Commit(0xa0000000+len(s.Refs)), commit
	}
	s.Refs = append(s.Refs, ref)
}

// Put sets a file of a commit.
func (s *Server) Put(commit, name string, data []byte) {
	if s.Files[commit] == nil {
		s.Files[commit] = map[string][]byte{}
	}
	s.Files[commit][name] = data
}

func pkt(out *bytes.Buffer, text string) {
	fmt.Fprintf(out, "%04x%s", len(text)+4, text)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	base := "/" + s.Repository + ".git/"
	switch {
	case r.Method == http.MethodPost && r.URL.Path == base+"git-upload-pack":
		s.mu.Lock()
		s.HitsV2++
		s.mu.Unlock()
		s.v2(w, r)
	case r.Method == http.MethodGet && r.URL.Path == base+"info/refs" && r.URL.Query().Get("service") == "git-upload-pack":
		s.mu.Lock()
		s.HitsV0++
		s.mu.Unlock()
		s.v0(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/"+s.Repository+"/"):
		s.mu.Lock()
		s.HitsRaw++
		s.rawPaths = append(s.rawPaths, r.URL.Path)
		s.mu.Unlock()
		s.raw(w, r)
	default:
		http.NotFound(w, r)
	}
}

// answer writes the fault's version of an answer: status, type, length.
func (f Fault) answer(r *http.Request, w http.ResponseWriter, contentType string, write func(io.Writer)) {
	if f.Delay > 0 {
		select {
		case <-time.After(f.Delay):
		case <-r.Context().Done():
			return
		}
	}
	if f.Status != 0 {
		w.WriteHeader(f.Status)
		return
	}
	if f.ContentType != "" {
		contentType = f.ContentType
	}
	w.Header().Set("Content-Type", contentType)
	if f.Body != nil {
		w.Write(f.Body)
		return
	}
	if f.Chunked {
		write(w)
		return
	}
	var body bytes.Buffer
	write(&body)
	w.Header().Set("Content-Length", fmt.Sprint(body.Len()))
	w.Write(body.Bytes())
}

func (s *Server) v2(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.LastV2 = body
	s.mu.Unlock()
	if r.Header.Get("Git-Protocol") != "version=2" || r.Header.Get("Content-Type") != "application/x-git-upload-pack-request" {
		http.Error(w, "not a v2 request", http.StatusBadRequest)
		return
	}
	var prefixes []string
	for rest := body; len(rest) >= 4; {
		var n int
		fmt.Sscanf(string(rest[:4]), "%04x", &n)
		if n < 4 {
			rest = rest[4:]
			continue
		}
		if n > len(rest) {
			break
		}
		if prefix, ok := strings.CutPrefix(string(rest[4:n]), "ref-prefix "); ok {
			prefixes = append(prefixes, strings.TrimSuffix(prefix, "\n"))
		}
		rest = rest[n:]
	}
	s.V2.answer(r, w, "application/x-git-upload-pack-result", func(out io.Writer) {
		var b bytes.Buffer
		for _, ref := range s.Refs {
			match := len(prefixes) == 0
			for _, p := range prefixes {
				match = match || strings.HasPrefix(ref.Name, p)
			}
			if !match {
				continue
			}
			line := ref.OID + " " + ref.Name
			if ref.Peeled != "" {
				line += " peeled:" + ref.Peeled
			}
			pkt(&b, line+"\n")
		}
		if !s.V2.Cut {
			b.WriteString("0000")
		}
		out.Write(b.Bytes())
	})
}

func (s *Server) v0(w http.ResponseWriter, r *http.Request) {
	s.V0.answer(r, w, "application/x-git-upload-pack-advertisement", func(out io.Writer) {
		var b bytes.Buffer
		pkt(&b, "# service=git-upload-pack\n")
		b.WriteString("0000")
		first := true
		line := func(oid, name string) {
			text := oid + " " + name
			if first {
				text += "\x00multi_ack thin-pack side-band-64k ofs-delta agent=fake"
				first = false
			}
			pkt(&b, text+"\n")
		}
		if len(s.Refs) == 0 && s.V0.Noise == 0 {
			line(strings.Repeat("0", 40), "capabilities^{}")
		}
		line(Commit(1), "HEAD")
		line(Commit(1), "refs/heads/main")
		flush := func() {
			out.Write(b.Bytes())
			b.Reset()
		}
		for i := 0; i < s.V0.Noise; i++ {
			line(Commit(i+2), fmt.Sprintf("refs/pull/%d/head%s", i, strings.Repeat("x", s.V0.NoiseBytes)))
			if b.Len() > 1<<16 {
				flush()
			}
		}
		for _, ref := range s.Refs {
			line(ref.OID, ref.Name)
			if ref.Peeled != "" {
				line(ref.Peeled, ref.Name+"^{}")
			}
		}
		if !s.V0.Cut {
			b.WriteString("0000")
		}
		flush()
	})
}

func (s *Server) raw(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/"+s.Repository+"/")
	commit, name, _ := strings.Cut(rest, "/")
	if to := s.RawRedirect[rest]; to != "" {
		http.Redirect(w, r, to, http.StatusFound)
		return
	}
	if status := s.RawStatus[rest]; status != 0 {
		w.WriteHeader(status)
		return
	}
	data, ok := s.Files[commit][name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.Raw.answer(r, w, "text/plain; charset=utf-8", func(out io.Writer) { out.Write(data) })
}

// Strict turns the switch that lets a reader take an http:// address off for the test, as it is in every build: what
// New turned on, until the test ends.
func Strict(t testing.TB) {
	insecure.Allowed.Store(false)
	t.Cleanup(func() { insecure.Allowed.Store(true) })
}
