package nikorules

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"libcore/minisign"
)

// A fake GitHub: github.com and raw.githubusercontent.com as two TLS servers of the tests, reached through a dialer
// that sends each host's name to its server, under a CA of the tests.

// ghCA is a throwaway CA and a certificate under it for the names given
type ghCA struct {
	pool             *x509.CertPool
	certPEM, keyPEM  []byte // the CA's
	leaf             tls.Certificate
	leafPEM, leafKey []byte
}

func newGHCA(t testing.TB, names ...string) ghCA {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	caTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "nikorules test root"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leafTemplate := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: names[0]},
		DNSNames: names, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTemplate, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	caKeyDER, _ := x509.MarshalECPrivateKey(caKey)
	leafKeyDER, _ := x509.MarshalECPrivateKey(leafKey)
	return ghCA{
		pool:    pool,
		certPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		keyPEM:  pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: caKeyDER}),
		leaf:    tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey},
		leafPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
		leafKey: pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: leafKeyDER}),
	}
}

type ghRef struct{ name, oid, peeled string }

// quiet keeps the handshakes the tests make fail out of their output
var quiet = log.New(io.Discard, "", 0)

// fakeGitHub serves refs and files as GitHub does
type fakeGitHub struct {
	t  *testing.T
	mu sync.Mutex
	// refs is github.com's list, in its order
	refs []ghRef
	// files is what raw.githubusercontent.com serves, by "<commit>/<name>"
	files map[string][]byte
	// date is the Date of github.com's info/refs; empty: none
	date string
	// v2 answers protocol version 2 when it is asked for
	v2 bool
	// git and raw answer a request before the fake does, when they say so
	git, raw func(w http.ResponseWriter, r *http.Request) bool
	// log is "<host> <method> <path>" of every request; encodings the Accept-Encoding of each
	log       []string
	encodings []string
	dialed    []string
	ca        ghCA
	gitServer *httptest.Server
	rawServer *httptest.Server
}

const (
	// what raw.githubusercontent.com and an answer to ls-refs say as their Date: never a reference
	rawDate    = "Fri, 01 Jan 2099 00:00:00 GMT"
	lsRefsDate = "Thu, 01 Jan 2098 00:00:00 GMT"
	// github.com's Date in the tests: 2026-01-01 00:00:10
	gitDate = "Thu, 01 Jan 2026 00:00:10 GMT"
)

func newFakeGitHub(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{t: t, files: map[string][]byte{}, date: gitDate, v2: true,
		ca: newGHCA(t, gitHost, rawHost)}
	start := func(handler http.HandlerFunc) *httptest.Server {
		server := httptest.NewUnstartedServer(handler)
		server.Config.ErrorLog = quiet
		server.TLS = &tls.Config{Certificates: []tls.Certificate{f.ca.leaf}}
		server.StartTLS()
		t.Cleanup(server.Close)
		return server
	}
	f.gitServer = start(f.serveGit)
	f.rawServer = start(f.serveRaw)
	return f
}

// dial sends github.com and raw.githubusercontent.com to their servers, and nothing anywhere else
func (f *fakeGitHub) dial(ctx context.Context, network, address string) (net.Conn, error) {
	f.mu.Lock()
	f.dialed = append(f.dialed, address)
	f.mu.Unlock()
	var to string
	switch address {
	case gitHost + ":443":
		to = f.gitServer.Listener.Addr().String()
	case rawHost + ":443":
		to = f.rawServer.Listener.Addr().String()
	default:
		return nil, fmt.Errorf("the tests dial no %s", address)
	}
	return (&net.Dialer{}).DialContext(ctx, network, to)
}

// reader is the reader of the fake through the fake's own roots
func (f *fakeGitHub) reader() *GitHub {
	g := newGitHub(f.dial, f.ca.pool)
	f.t.Cleanup(g.CloseIdleConnections)
	return g
}

func (f *fakeGitHub) note(r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, r.Host+" "+r.Method+" "+r.URL.Path)
	f.encodings = append(f.encodings, r.Header.Get("Accept-Encoding"))
}

// fetched is the paths of raw.githubusercontent.com asked for, in order
func (f *fakeGitHub) fetched() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, entry := range f.log {
		if path, ok := strings.CutPrefix(entry, rawHost+" GET /"+GitHubRepository+"/"); ok {
			out = append(out, path)
		}
	}
	return out
}

func pktText(text string) string {
	return fmt.Sprintf("%04x%s", len(text)+4, text)
}

// advertisement is the v1 list of refs, as git's upload-pack writes it after the smart-HTTP header
func (f *fakeGitHub) advertisement() string {
	var out strings.Builder
	out.WriteString(pktText("# service=git-upload-pack\n") + "0000")
	if len(f.refs) == 0 {
		out.WriteString(pktText(strings.Repeat("0", 40) + " capabilities^{}\x00multi_ack object-format=sha1\n"))
	}
	for i, ref := range f.refs {
		line := ref.oid + " " + ref.name
		if i == 0 {
			line += "\x00multi_ack thin-pack side-band symref=HEAD:refs/heads/main object-format=sha1 agent=git/fake"
		}
		out.WriteString(pktText(line + "\n"))
		if ref.peeled != "" {
			out.WriteString(pktText(ref.peeled + " " + ref.name + "^{}\n"))
		}
	}
	out.WriteString("0000")
	return out.String()
}

func (f *fakeGitHub) serveGit(w http.ResponseWriter, r *http.Request) {
	f.note(r)
	if f.git != nil && f.git(w, r) {
		return
	}
	base := "/" + GitHubRepository + ".git"
	switch {
	case r.Method == http.MethodGet && r.URL.Path == base+"/info/refs" && r.URL.RawQuery == "service=git-upload-pack":
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		f.setDate(w, f.date)
		if f.v2 && strings.Contains(r.Header.Get("Git-Protocol"), "version=2") {
			fmt.Fprint(w, pktText("# service=git-upload-pack\n")+"0000"+pktText("version 2\n")+pktText("agent=git/fake\n")+
				pktText("ls-refs=unborn\n")+pktText("fetch=shallow wait-for-done filter\n")+pktText("server-option\n")+
				pktText("object-format=sha1\n")+"0000")
			return
		}
		fmt.Fprint(w, f.advertisement())
	case r.Method == http.MethodPost && r.URL.Path == base+"/git-upload-pack" && f.v2:
		if r.Header.Get("Git-Protocol") != "version=2" || r.Header.Get("Content-Type") != "application/x-git-upload-pack-request" {
			http.Error(w, "not a v2 request", http.StatusBadRequest)
			return
		}
		var request bytes.Buffer
		request.ReadFrom(r.Body)
		lines, err := pktLines(request.Bytes())
		if err != nil || len(lines) == 0 || !lines[0].is("command=ls-refs") {
			http.Error(w, "not ls-refs", http.StatusBadRequest)
			return
		}
		var prefixes []string
		peel := false
		for _, line := range lines {
			text := strings.TrimSuffix(string(line.data), "\n")
			if prefix, ok := strings.CutPrefix(text, "ref-prefix "); ok {
				prefixes = append(prefixes, prefix)
			}
			peel = peel || text == "peel"
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
		f.setDate(w, lsRefsDate)
		for _, ref := range f.refs {
			if !slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(ref.name, p) }) {
				continue
			}
			line := ref.oid + " " + ref.name
			if peel && ref.peeled != "" {
				line += " peeled:" + ref.peeled
			}
			fmt.Fprint(w, pktText(line+"\n"))
		}
		fmt.Fprint(w, "0000")
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeGitHub) serveRaw(w http.ResponseWriter, r *http.Request) {
	f.note(r)
	if f.raw != nil && f.raw(w, r) {
		return
	}
	f.setDate(w, rawDate)
	path, ok := strings.CutPrefix(r.URL.Path, "/"+GitHubRepository+"/")
	f.mu.Lock()
	data, found := f.files[path]
	f.mu.Unlock()
	if !ok || !found || r.Method != http.MethodGet {
		http.Error(w, "404: Not Found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write(data)
}

// setDate gives the answer its Date: none for "", or the text as it is
func (f *fakeGitHub) setDate(w http.ResponseWriter, date string) {
	if date == "" {
		w.Header()["Date"] = nil
		return
	}
	w.Header().Set("Date", date)
}

// commitOf is a commit's SHA made of a name
func commitOf(name string) string {
	sum := sha1.Sum([]byte(name))
	return hex.EncodeToString(sum[:])
}

func (f *fakeGitHub) setRef(name, oid, peeled string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.refs {
		if f.refs[i].name == name {
			f.refs[i] = ghRef{name, oid, peeled}
			return
		}
	}
	f.refs = append(f.refs, ghRef{name, oid, peeled})
}

func (f *fakeGitHub) put(commit, name string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[commit+"/"+name] = data
}

// ghLists is the lists' keys of a test: the lists key the build trusts, the freshness key its manifests name
type ghLists struct {
	lists, fresh signer
	trust        Trust
}

func newGHLists(t *testing.T) ghLists {
	lists, fresh := newSigner(t, 0x31), newSigner(t, 0x32)
	return ghLists{lists, fresh, Trust{Epoch: 1, Keys: []minisign.PublicKey{lists.key}}}
}

// release publishes version n of epoch 1 as the release job does: a commit with the manifest and its signature by
// the lists key, and a lightweight tag on it. by signs it (the lists key when nil).
func (f *fakeGitHub) release(l ghLists, n uint64, by *signer) *Manifest {
	f.t.Helper()
	key := l.lists
	if by != nil {
		key = *by
	}
	commit := commitOf(fmt.Sprintf("m1.%d", n))
	raw := ownManifest(1, n, l.fresh)
	f.put(commit, "manifest.json", raw)
	f.put(commit, "manifest.json."+KeyID(key.key)+".minisig", []byte(key.sign("ED", raw, manifestComment(1, n))))
	f.setRef(fmt.Sprintf("refs/tags/m1.%d", n), commit, "")
	m, err := decodeManifest(raw)
	if err != nil {
		f.t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	m.SHA256 = hex.EncodeToString(sum[:])
	return m
}

// timestamp commits a timestamp of m signed at a time to timestamp-e1, as the freshness job does
func (f *fakeGitHub) timestamp(l ghLists, m *Manifest, signed int64) {
	f.timestampRaw(l, ownTimestamp(m, signed), timestampComment(m.Epoch, m.Version, signed))
}

func (f *fakeGitHub) timestampRaw(l ghLists, raw []byte, comment string) {
	commit := commitOf("timestamp " + string(raw))
	f.put(commit, "timestamp.json", raw)
	f.put(commit, "timestamp.json.minisig", []byte(l.fresh.sign("ED", raw, comment)))
	f.setRef("refs/heads/timestamp-e1", commit, "")
}

// published is a fake with versions 1 … n released, the timestamp naming n, and some refs of other kinds
func published(t *testing.T, n uint64) (*fakeGitHub, ghLists, []*Manifest) {
	f := newFakeGitHub(t)
	l := newGHLists(t)
	f.setRef("HEAD", commitOf("main"), "")
	f.setRef("refs/heads/main", commitOf("main"), "")
	f.setRef("refs/pull/3/head", commitOf("pull 3"), "")
	var all []*Manifest
	for v := uint64(1); v <= n; v++ {
		all = append(all, f.release(l, v, nil))
	}
	f.timestamp(l, all[n-1], someSigned)
	return f, l, all
}

func TestGitHubRefsBothProtocols(t *testing.T) {
	f, _, _ := published(t, 3)
	// an annotated tag: the files are at the commit it peels to
	f.setRef("refs/tags/m1.4", commitOf("tag object m1.4"), commitOf("m1.4"))
	// a branch of a name with UTF-8 in it and tags of other epochs and kinds are passed over
	f.setRef("refs/heads/задача", commitOf("x"), "")
	f.setRef("refs/tags/m2.9", commitOf("m2.9"), "")
	f.setRef("refs/tags/m10.1", commitOf("m10.1"), "")
	f.setRef("refs/heads/m1.7", commitOf("branch m1.7"), "")
	f.setRef("refs/heads/timestamp-e10", commitOf("timestamp-e10"), "")
	want := map[string]string{"m1.1": commitOf("m1.1"), "m1.2": commitOf("m1.2"), "m1.3": commitOf("m1.3"),
		"m1.4": commitOf("m1.4")}
	for _, v1 := range []bool{false, true} {
		g := f.reader()
		g.v1 = v1
		refs, err := g.Refs(context.Background(), 1)
		if err != nil {
			t.Fatalf("v1 %v: %v", v1, err)
		}
		if wantProtocol := map[bool]int{false: 2, true: 1}[v1]; refs.Protocol != wantProtocol {
			t.Errorf("protocol %d, want %d", refs.Protocol, wantProtocol)
		}
		if fmt.Sprint(refs.Tags) != fmt.Sprint(want) {
			t.Errorf("v1 %v: tags %v, want %v", v1, refs.Tags, want)
		}
		if refs.Timestamp == "" || refs.Timestamp == commitOf("timestamp-e10") {
			t.Errorf("v1 %v: the timestamp branch is %q", v1, refs.Timestamp)
		}
		if !refs.Date.Equal(time.Date(2026, 1, 1, 0, 0, 10, 0, time.UTC)) {
			t.Errorf("v1 %v: the Date is %v, want github.com's info/refs", v1, refs.Date)
		}
		if commit, ok := refs.Commit(4); !ok || commit != commitOf("m1.4") {
			t.Errorf("v1 %v: version 4 is at %q", v1, commit)
		}
	}
	// a server with no protocol 2 answers the whole advertisement to a request for it
	f.v2 = false
	refs, err := f.reader().Refs(context.Background(), 1)
	if err != nil || refs.Protocol != 1 || len(refs.Tags) != 4 {
		t.Errorf("no v2: %v, %+v", err, refs)
	}
	for _, encoding := range f.encodings {
		if encoding != "identity" {
			t.Errorf("a request asked for the encoding %q", encoding)
		}
	}
}

// what github.com's info/refs answers, served as it is: whole, cut short, garbled, too long
func TestGitHubRefsStrict(t *testing.T) {
	service := pktText("# service=git-upload-pack\n") + "0000"
	commit, other := commitOf("a"), commitOf("b")
	tag := func(name, oid string) string { return pktText(oid + " refs/tags/" + name + "\n") }
	first := pktText(commit + " HEAD\x00multi_ack object-format=sha1\n")
	whole := service + first + tag("m1.1", other) + "0000"
	big := service + first + strings.Repeat(tag("m1.1x", other), MaxRefsSize/60) + "0000"
	caps := service + pktText("version 2\n")
	cases := []struct {
		name, body, contentType string
		lsRefs                  string // the answer to ls-refs, for a body of protocol 2
		chunked                 bool
		ok                      bool
	}{
		{name: "whole", body: whole, ok: true},
		{name: "an empty repository", body: service + pktText(strings.Repeat("0", 40)+" capabilities^{}\x00multi_ack\n") + "0000", ok: true},
		{name: "a version 1 line", body: service + pktText("version 1\n") + first + "0000", ok: true},
		{name: "peeled", body: service + first + tag("m1.1", other) + pktText(commit+" refs/tags/m1.1^{}\n") + "0000", ok: true},
		{name: "no final flush", body: service + first + tag("m1.1", other)},
		{name: "cut inside a line", body: (service + first + tag("m1.1", other))[:len(service+first)+20]},
		{name: "cut inside a length", body: service + first + "00"},
		{name: "a length of hex it is not", body: service + "00zz" + first + "0000"},
		{name: "a length of 3", body: service + "0003" + first + "0000"},
		{name: "a length above 65520", body: service + "fff1" + first + "0000"},
		{name: "a byte after the flush", body: whole + "x"},
		{name: "a line after the flush", body: whole + first},
		{name: "a ref twice", body: service + first + tag("m1.1", other) + tag("m1.1", other) + "0000"},
		{name: "a peeled line first", body: service + pktText(commit+" refs/tags/m1.1^{}\x00caps\n") + "0000"},
		{name: "a peeled line of another ref", body: service + first + tag("m1.1", other) + pktText(commit+" refs/tags/m1.2^{}\n") + "0000"},
		{name: "a ref peeled twice", body: service + first + tag("m1.1", other) + pktText(commit+" refs/tags/m1.1^{}\n") + pktText(commit+" refs/tags/m1.1^{}\n") + "0000"},
		{name: "an object name in upper case", body: service + first + tag("m1.1", strings.ToUpper(other)) + "0000"},
		{name: "an object name of 39 digits", body: service + first + tag("m1.1", other[:39]) + "0000"},
		{name: "a line with no name", body: service + first + pktText(other+"\n") + "0000"},
		{name: "a name with a control character", body: service + first + tag("m1.\x01", other) + "0000"},
		{name: "a delimiter among the refs", body: service + first + "0001" + "0000"},
		{name: "no service line", body: first + "0000"},
		{name: "another service", body: pktText("# service=git-receive-pack\n") + "0000" + first + "0000"},
		{name: "another content type", body: whole, contentType: "text/plain"},
		{name: "over 2 MiB", body: big},
		{name: "over 2 MiB, chunked", body: big, chunked: true},
		{name: "protocol 2", body: caps + pktText("ls-refs=unborn\n") + pktText("object-format=sha1\n") + "0000",
			lsRefs: tag("m1.1", other) + "0000", ok: true},
		{name: "protocol 2, a response end after the flush", body: caps + pktText("ls-refs\n") + "0000",
			lsRefs: tag("m1.1", other) + "0000" + "0002", ok: true},
		{name: "protocol 2, peeled", body: caps + pktText("ls-refs\n") + "0000",
			lsRefs: pktText(other+" refs/tags/m1.1 peeled:"+commit+"\n") + "0000", ok: true},
		{name: "protocol 2 with no ls-refs", body: caps + pktText("fetch\n") + "0000"},
		{name: "protocol 2 of sha256", body: caps + pktText("ls-refs\n") + pktText("object-format=sha256\n") + "0000"},
		{name: "protocol 2, capabilities with no flush", body: caps + pktText("ls-refs\n")},
		{name: "protocol 2, ls-refs cut short", body: caps + pktText("ls-refs\n") + "0000", lsRefs: tag("m1.1", other)},
		{name: "protocol 2, an attribute unknown", body: caps + pktText("ls-refs\n") + "0000",
			lsRefs: pktText(other+" refs/tags/m1.1 colour:red\n") + "0000"},
		{name: "protocol 2, ls-refs over 2 MiB", body: caps + pktText("ls-refs\n") + "0000",
			lsRefs: strings.Repeat(tag("m1.1x", other), MaxRefsSize/60) + "0000"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeGitHub(t)
			f.git = func(w http.ResponseWriter, r *http.Request) bool {
				contentType := c.contentType
				body := c.body
				if r.Method == http.MethodPost {
					contentType, body = "application/x-git-upload-pack-result", c.lsRefs
				} else if contentType == "" {
					contentType = "application/x-git-upload-pack-advertisement"
				}
				w.Header().Set("Content-Type", contentType)
				if !c.chunked {
					w.Header().Set("Content-Length", fmt.Sprint(len(body)))
				}
				w.Write([]byte(body))
				return true
			}
			refs, err := f.reader().Refs(context.Background(), 1)
			if c.ok {
				if err != nil {
					t.Fatal(err)
				}
				if c.lsRefs != "" || strings.Contains(c.body, "m1.1") {
					want := other
					if strings.Contains(c.body+c.lsRefs, "peeled:") || strings.Contains(c.body, "^{}") {
						want = commit
					}
					if refs.Tags["m1.1"] != want {
						t.Errorf("m1.1 is at %q, want %q", refs.Tags["m1.1"], want)
					}
				}
				return
			}
			if !errors.Is(err, ErrGitHubAnswer) && !errors.Is(err, ErrTooLarge) {
				t.Fatalf("taken, or refused as %v", err)
			}
			// the Date of a 200 answer of github.com is read whatever its list
			if refs.Date.IsZero() {
				t.Error("no Date")
			}
		})
	}
}

// redirects are followed on https to the host asked, for a GET only
func TestGitHubRedirects(t *testing.T) {
	f, _, _ := published(t, 1)
	g := f.reader()
	f.raw = func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/elsewhere":
			http.Redirect(w, r, "https://evil.example/manifest.json", http.StatusFound)
		case "/to-github":
			http.Redirect(w, r, "https://github.com/"+GitHubRepository, http.StatusFound)
		case "/to-http":
			http.Redirect(w, r, "http://"+rawHost+"/"+GitHubRepository+"/"+commitOf("m1.1")+"/manifest.json", http.StatusFound)
		case "/same":
			http.Redirect(w, r, "/"+GitHubRepository+"/"+commitOf("m1.1")+"/manifest.json", http.StatusMovedPermanently)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		default:
			return false
		}
		return true
	}
	get := func(path string) error {
		request, _ := http.NewRequest(http.MethodGet, "https://"+rawHost+path, nil)
		_, _, err := g.fetch(request, 1<<20)
		return err
	}
	for _, path := range []string{"/elsewhere", "/to-github", "/to-http", "/loop"} {
		if err := get(path); !errors.Is(err, ErrGitHubAnswer) {
			t.Errorf("%s: %v", path, err)
		}
	}
	if err := get("/same"); err != nil {
		t.Errorf("a redirect on the same host: %v", err)
	}
	for _, address := range f.dialed {
		if !strings.HasSuffix(address, ":443") || !strings.HasPrefix(address, gitHost) && !strings.HasPrefix(address, rawHost) {
			t.Errorf("dialled %s", address)
		}
	}
	// info/refs moved off github.com: no list, and no Date of another host
	f.git = func(w http.ResponseWriter, r *http.Request) bool {
		http.Redirect(w, r, "https://"+rawHost+"/"+GitHubRepository+"/info/refs", http.StatusFound)
		return true
	}
	if refs, err := g.Refs(context.Background(), 1); !errors.Is(err, ErrGitHubAnswer) || !refs.Date.IsZero() {
		t.Errorf("info/refs redirected to raw: %v, Date %v", err, refs.Date)
	}
	// ls-refs is not redirected
	f.git = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost {
			return false
		}
		http.Redirect(w, r, "/"+GitHubRepository+".git/git-upload-pack", http.StatusTemporaryRedirect)
		return true
	}
	if _, err := g.Refs(context.Background(), 1); !errors.Is(err, ErrGitHubAnswer) {
		t.Errorf("ls-refs redirected: %v", err)
	}
}

// an answer in another encoding than identity is refused, asked for or not
func TestGitHubGzip(t *testing.T) {
	f, _, _ := published(t, 1)
	compressed := func(w http.ResponseWriter, body string) {
		var out bytes.Buffer
		z := gzip.NewWriter(&out)
		z.Write([]byte(body))
		z.Close()
		w.Header().Set("Content-Encoding", "gzip")
		w.Write(out.Bytes())
	}
	f.raw = func(w http.ResponseWriter, r *http.Request) bool {
		compressed(w, `{"v":1}`)
		return true
	}
	if _, err := f.reader().File(context.Background(), commitOf("m1.1"), "manifest.json", 1<<20); !errors.Is(err, ErrGitHubAnswer) {
		t.Errorf("raw in gzip: %v", err)
	}
	f.git = func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		compressed(w, f.advertisement())
		return true
	}
	if _, err := f.reader().Refs(context.Background(), 1); !errors.Is(err, ErrGitHubAnswer) {
		t.Errorf("info/refs in gzip: %v", err)
	}
	for _, encoding := range f.encodings {
		if encoding != "identity" {
			t.Errorf("a request asked for %q", encoding)
		}
	}
}

func TestGitHubFiles(t *testing.T) {
	f, _, _ := published(t, 1)
	g := f.reader()
	ctx := context.Background()
	commit := commitOf("m1.1")
	f.put(commit, "sets/ads.srs", []byte("0123456789"))
	if data, err := g.File(ctx, commit, "sets/ads.srs", 10); err != nil || string(data) != "0123456789" {
		t.Errorf("%q, %v", data, err)
	}
	if _, err := g.File(ctx, commit, "sets/ads.srs", 9); !errors.Is(err, ErrTooLarge) {
		t.Errorf("one byte over: %v", err)
	}
	if _, err := g.File(ctx, commit, "missing.srs", 9); !errors.Is(err, ErrGitHubNotFound) {
		t.Errorf("a 404: %v", err)
	}
	// never by a name: a commit is 40 lower-case hex digits; a file's name has no way up or out
	for _, bad := range [][2]string{{"main", "manifest.json"}, {"m1.1", "manifest.json"}, {strings.ToUpper(commit), "manifest.json"},
		{commit, "../x"}, {commit, "/x"}, {commit, "a//b"}, {commit, "a?b"}, {commit, "a%2fb"}, {commit, ""}} {
		before := len(f.fetched())
		if _, err := g.File(ctx, bad[0], bad[1], 9); err == nil {
			t.Errorf("%q %q taken", bad[0], bad[1])
		}
		if len(f.fetched()) != before {
			t.Errorf("%q %q asked for", bad[0], bad[1])
		}
	}
	// the Source of a commit writes the file, answers no Date, and leaves nothing of a file refused
	dir := t.TempDir()
	out := filepath.Join(dir, "ads.srs")
	source := g.Commit(commit)
	if date, err := source.Get(ctx, "sets/ads.srs", 10, out); err != nil || !date.IsZero() {
		t.Errorf("Get: %v, Date %v", err, date)
	}
	if data, _ := os.ReadFile(out); string(data) != "0123456789" {
		t.Errorf("wrote %q", data)
	}
	for _, c := range []struct {
		path string
		max  int64
		want error
	}{{"sets/ads.srs", 9, ErrTooLarge}, {"missing.srs", 10, ErrGitHubNotFound}} {
		if _, err := source.Get(ctx, c.path, c.max, out); !errors.Is(err, c.want) {
			t.Errorf("%s: %v", c.path, err)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Errorf("%s: the file is left: %v", c.path, err)
		}
	}
	// a body shorter than its length is an error of the transfer, not a file
	f.raw = func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Content-Length", "100")
		w.Write([]byte("short"))
		return true
	}
	if _, err := g.File(ctx, commit, "manifest.json", 1<<20); err == nil || errors.Is(err, ErrGitHubNotFound) || errors.Is(err, ErrTooLarge) {
		t.Errorf("a body cut short: %v", err)
	}
}

func TestGitHubStatuses(t *testing.T) {
	for status, want := range map[int]error{403: ErrGitHubLimited, 429: ErrGitHubLimited, 404: ErrGitHubNotFound,
		500: ErrGitHubUnavailable, 503: ErrGitHubUnavailable, 401: ErrGitHubAnswer, 204: ErrGitHubAnswer} {
		err := error(&GitHubError{Host: rawHost, Path: "/x", Status: status})
		for _, kind := range []error{ErrGitHubLimited, ErrGitHubNotFound, ErrGitHubUnavailable, ErrGitHubAnswer} {
			if errors.Is(err, kind) != (kind == want) {
				t.Errorf("%d is %v: %v", status, kind, errors.Is(err, kind))
			}
		}
	}
}

// The reader trusts the roots built in and no others: not the fake's CA, whatever the platform's store holds.
func TestGitHubRoots(t *testing.T) {
	f, _, _ := published(t, 1)
	// the fake's certificate is of a CA the roots built in do not hold
	g := NewGitHub(f.dial)
	defer g.CloseIdleConnections()
	if _, err := g.Refs(context.Background(), 1); !errors.Is(err, ErrGitHubCertificate) {
		t.Errorf("github.com under another CA: %v", err)
	}
	if _, err := g.File(context.Background(), commitOf("m1.1"), "manifest.json", 1<<20); !errors.Is(err, ErrGitHubCertificate) {
		t.Errorf("raw under another CA: %v", err)
	}
	// a certificate of the right CA for another name is refused too
	other := newGHCA(t, "other.example")
	server := httptest.NewUnstartedServer(http.NotFoundHandler())
	server.Config.ErrorLog = quiet
	server.TLS = &tls.Config{Certificates: []tls.Certificate{other.leaf}}
	server.StartTLS()
	defer server.Close()
	wrongName := newGitHub(func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}, other.pool)
	if _, err := wrongName.Refs(context.Background(), 1); !errors.Is(err, ErrGitHubCertificate) {
		t.Errorf("a certificate for another name: %v", err)
	}
	// the transport is the package's own: no proxy, these roots, nothing skipped
	transport := g.client.Transport.(*http.Transport)
	if transport.Proxy != nil || transport.DialTLSContext != nil || transport.TLSClientConfig.InsecureSkipVerify ||
		transport.TLSClientConfig.RootCAs != gitHubRoots() || transport.TLSClientConfig.VerifyPeerCertificate != nil {
		t.Error("the transport is not the package's")
	}
}

// The roots built in: seven CAs, self-signed, and the chains github.com and raw.githubusercontent.com served on
// 2026-12-05 verify against them alone, on that day.
func TestGitHubRootsBuiltIn(t *testing.T) {
	var names []string
	rest := gitHubRootsPEM
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		if !cert.IsCA || cert.CheckSignatureFrom(cert) != nil {
			t.Errorf("%s is not a self-signed CA", cert.Subject)
		}
		names = append(names, cert.Subject.CommonName)
	}
	want := []string{"USERTrust ECC Certification Authority", "Sectigo Public Server Authentication Root E46",
		"USERTrust RSA Certification Authority", "Sectigo Public Server Authentication Root R46", "ISRG Root X1",
		"ISRG Root X2", "DigiCert Global Root G2"}
	if !slices.Equal(names, want) {
		t.Errorf("the roots are %q", names)
	}
	day := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	for _, host := range []string{gitHost, rawHost} {
		data, err := os.ReadFile(filepath.Join("testdata", "github", host+".pem"))
		if err != nil {
			t.Fatal(err)
		}
		var chain []*x509.Certificate
		for {
			var block *pem.Block
			block, data = pem.Decode(data)
			if block == nil {
				break
			}
			cert, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				t.Fatal(err)
			}
			chain = append(chain, cert)
		}
		intermediates := x509.NewCertPool()
		for _, cert := range chain[1:] {
			intermediates.AddCert(cert)
		}
		verified, err := chain[0].Verify(x509.VerifyOptions{DNSName: host, Roots: gitHubRoots(),
			Intermediates: intermediates, CurrentTime: day})
		if err != nil {
			t.Errorf("%s: %v", host, err)
			continue
		}
		anchor := verified[0][len(verified[0])-1].Subject.CommonName
		t.Logf("%s chains to %s", host, anchor)
		// and not to a pool of another CA
		if _, err := chain[0].Verify(x509.VerifyOptions{DNSName: host, Roots: newGHCA(t, host).pool,
			Intermediates: intermediates, CurrentTime: day}); err == nil {
			t.Errorf("%s verifies under the tests' CA", host)
		}
	}
}

// A CA the platform's store holds is still refused: the test runs itself again with the tests' CA as the system's
// roots (SSL_CERT_FILE, read by Go on Linux), shows that a client with the system's roots takes the fake GitHub, and
// that the reader does not.
func TestGitHubIgnoresSystemRoots(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("SSL_CERT_FILE sets the system's roots of Go on Linux")
	}
	dir := os.Getenv("NIKORULES_TEST_SYSTEM_ROOTS")
	if dir == "" {
		ca := newGHCA(t, gitHost, rawHost)
		dir = t.TempDir()
		for name, data := range map[string][]byte{"ca.pem": ca.certPEM, "leaf.pem": ca.leafPEM, "leaf.key": ca.leafKey} {
			if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		child := exec.Command(os.Args[0], "-test.run=^TestGitHubIgnoresSystemRoots$", "-test.v")
		child.Env = append(os.Environ(), "NIKORULES_TEST_SYSTEM_ROOTS="+dir,
			"SSL_CERT_FILE="+filepath.Join(dir, "ca.pem"), "SSL_CERT_DIR="+filepath.Join(dir, "none"))
		out, err := child.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "the system's roots take the fake") {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	leaf, err := tls.LoadX509KeyPair(filepath.Join(dir, "leaf.pem"), filepath.Join(dir, "leaf.key"))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		fmt.Fprint(w, pktText("# service=git-upload-pack\n")+"0000"+pktText(strings.Repeat("0", 40)+" capabilities^{}\x00x\n")+"0000")
	}))
	server.Config.ErrorLog = quiet
	server.TLS = &tls.Config{Certificates: []tls.Certificate{leaf}}
	server.StartTLS()
	defer server.Close()
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	system := &http.Client{Transport: &http.Transport{DialContext: dial}}
	response, err := system.Get("https://" + gitHost + "/")
	if err != nil {
		t.Fatalf("the tests' CA is not the system's: %v", err)
	}
	response.Body.Close()
	t.Log("the system's roots take the fake")
	g := NewGitHub(dial)
	defer g.CloseIdleConnections()
	if _, err := g.Refs(context.Background(), 1); !errors.Is(err, ErrGitHubCertificate) {
		t.Fatalf("the reader took a root of the system's: %v", err)
	}
}

// The real GitHub, once, when asked: NIKORULES_LIVE_GITHUB=1 go test -run TestGitHubLive -v ./nikorules/
func TestGitHubLive(t *testing.T) {
	if os.Getenv("NIKORULES_LIVE_GITHUB") == "" {
		t.Skip("set NIKORULES_LIVE_GITHUB=1 to read the real GitHub")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	g := NewGitHub(nil)
	defer g.CloseIdleConnections()
	two, err := g.Refs(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("protocol %d, Date %v, timestamp-e1 %q, tags of epoch 1 %v", two.Protocol, two.Date, two.Timestamp, two.Tags)
	if two.Protocol != 2 || two.Date.IsZero() {
		t.Errorf("protocol %d, Date %v", two.Protocol, two.Date)
	}
	g.v1 = true
	one, err := g.Refs(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("protocol %d, Date %v", one.Protocol, one.Date)
	if one.Protocol != 1 || one.Timestamp != two.Timestamp || fmt.Sprint(one.Tags) != fmt.Sprint(two.Tags) {
		t.Errorf("the two protocols differ: %+v and %+v", one, two)
	}
	g.v1 = false
	// a file by its commit: FORMAT.md of niko-routes c4feec2
	format, err := g.File(ctx, "c4feec2b80b2fc597bf36f904f1f6fabf47ec1d6", "docs/FORMAT.md", 1<<20)
	if err != nil || !bytes.HasPrefix(format, []byte("# Format of the signed lists")) {
		t.Errorf("FORMAT.md: %v, %.40q", err, format)
	}
	if _, err := g.File(ctx, "c4feec2b80b2fc597bf36f904f1f6fabf47ec1d6", "no-such-file", 1024); !errors.Is(err, ErrGitHubNotFound) {
		t.Errorf("a missing file: %v", err)
	}
	if two.Timestamp == "" {
		t.Log("no branch timestamp-e1 yet: the whole check is not run")
		return
	}
	key, err := minisign.ParsePublicKey(productionListsKey)
	if err != nil {
		t.Fatal(err)
	}
	result := RunCheck(ctx, g, CheckInput{Trust: Trust{Epoch: 1, Keys: []minisign.PublicKey{key}}}, &ghTime{present: time.Now()})
	t.Logf("the check: %v; found %+v", result.Err, result.State.Found)
}
