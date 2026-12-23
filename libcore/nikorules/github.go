package nikorules

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// The lists' repository on GitHub and how a reader finds a version there (FORMAT.md §1, rules-v1 §2.6): the tags
// m<epoch>.<version> by git smart-HTTP from github.com, a version's files by its commit's SHA from
// raw.githubusercontent.com, the timestamp on the branch timestamp-e<epoch>. Nothing here keeps state or decides
// anything: what the answers mean is the check's (check.go).
const (
	// GitHubRepository is the lists' repository.
	GitHubRepository = "arngory/niko-routes"
	// MaxRefsSize bounds the list of refs: "Read at most 2 MiB of the ref advertisement; a longer one means the tag
	// check did not complete" (FORMAT.md §1); the same for an answer to ls-refs (the format decisions of 2026-12-05,
	// f).
	MaxRefsSize = 2 << 20

	gitHost = "github.com"
	rawHost = "raw.githubusercontent.com"
	// the longest pkt-line git writes or reads (LARGE_PACKET_MAX)
	maxPktLine   = 65520
	maxRedirects = 5
)

// The kinds of GitHub's answers a check tells apart, for errors.Is.
var (
	// ErrGitHubLimited: GitHub answered 403 or 429, its limits for an address. The node's clients share one, and the
	// node can spend it through the tunnel itself: such an answer is «retry the next day», and only three such days
	// in a row are a failed check (rules-v1 §2.6, §7.3).
	ErrGitHubLimited = errors.New("nikorules: GitHub's limits")
	// ErrGitHubNotFound: 404, GitHub has no such file at the commit (or no such ref): GitHub's own answer, which no
	// network between can give in its name.
	ErrGitHubNotFound = errors.New("nikorules: not on GitHub")
	// ErrGitHubUnavailable: a 5xx of GitHub.
	ErrGitHubUnavailable = errors.New("nikorules: GitHub is unavailable")
	// ErrGitHubAnswer: an answer that is not what was asked: another status, a redirect off the host asked or off
	// https, an encoding other than identity, a list of refs that is not pkt-lines or is not whole, a Date missing.
	ErrGitHubAnswer = errors.New("nikorules: GitHub's answer is not as asked")
	// ErrGitHubCertificate: the host's certificate does not chain to a root built in (gitHubRoots), or is not the
	// host's: someone between answers in GitHub's name, or GitHub moved to a CA this build does not know. The check
	// fails; nothing falls back to the platform's roots.
	ErrGitHubCertificate = errors.New("nikorules: GitHub's certificate does not chain to a root built in")
)

// GitHubError is an answer of GitHub with another status than 200.
type GitHubError struct {
	Host   string
	Path   string
	Status int
}

func (e *GitHubError) Error() string {
	return fmt.Sprintf("%s%s: HTTP %d", e.Host, e.Path, e.Status)
}

// Is makes the status one of ErrGitHubLimited (403, 429), ErrGitHubNotFound (404), ErrGitHubUnavailable (5xx) or
// ErrGitHubAnswer (any other).
func (e *GitHubError) Is(target error) bool {
	switch target {
	case ErrGitHubLimited:
		return e.Status == http.StatusForbidden || e.Status == http.StatusTooManyRequests
	case ErrGitHubNotFound:
		return e.Status == http.StatusNotFound
	case ErrGitHubUnavailable:
		return e.Status >= 500
	case ErrGitHubAnswer:
		return e.Status < 500 && e.Status != http.StatusForbidden && e.Status != http.StatusTooManyRequests &&
			e.Status != http.StatusNotFound
	}
	return false
}

func badAnswer(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrGitHubAnswer, fmt.Sprintf(format, args...))
}

// GitHub reads the lists' repository through connections of the caller's dialer: on Android and the desktop the
// running core's, so that from the user's network the check is not a request to GitHub. It does its own TLS over
// them against the roots built into the package (gitHubRoots), never the platform's store: the Date of github.com
// is the lists' only reference time, and a root installed on the device (a national CA put in for a bank, an
// interception proxy) must not be able to set it. It never uses a proxy of the environment, keeps no cookies, asks
// for the identity encoding and follows a redirect only on https and on the host asked (a GET's only). The reader
// takes no *http.Client: a RoundTripper of the caller's (or a transport's DialTLSContext) could verify against any
// roots, or none.
type GitHub struct {
	client *http.Client
	// v1 asks for the whole ref advertisement (protocol v0/v1) and never for ls-refs
	v1 bool
}

// NewGitHub is the reader of the lists' repository through connections dial makes (nil: dialled directly, for a
// test against the real GitHub). CloseIdleConnections ends what it keeps open.
func NewGitHub(dial func(ctx context.Context, network, address string) (net.Conn, error)) *GitHub {
	return newGitHub(dial, gitHubRoots())
}

// newGitHub is the reader with the roots given: the tests' own CA for their fake GitHub.
func newGitHub(dial func(ctx context.Context, network, address string) (net.Conn, error), roots *x509.CertPool) *GitHub {
	if dial == nil {
		dial = (&net.Dialer{Timeout: 30 * time.Second}).DialContext
	}
	transport := &http.Transport{
		Proxy:       nil,
		DialContext: dial,
		// RootCAs set: Go's own verifier against these roots alone, on every platform, with the host's name checked
		TLSClientConfig:       &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   30 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		DisableCompression:    true,
	}
	return &GitHub{client: &http.Client{Transport: transport, CheckRedirect: sameHost}}
}

// The roots of github_roots.pem: the CAs github.com and raw.githubusercontent.com chain to, and backups of their
// operators; where each comes from and when it expires is written beside it.
//
//go:embed github_roots.pem
var gitHubRootsPEM []byte

var gitHubRoots = sync.OnceValue(func() *x509.CertPool {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(gitHubRootsPEM) {
		// an empty pool trusts nothing: every check fails, none is taken on another root
		return x509.NewCertPool()
	}
	return pool
})

// CloseIdleConnections closes the connections the reader keeps for the next request.
func (g *GitHub) CloseIdleConnections() {
	g.client.CloseIdleConnections()
}

// sameHost is the redirect policy: on https, to the host asked, for a GET, five at most. GitHub moves a renamed
// repository's address on the same host; nothing it serves for the lists needs another, and a Date is taken only
// from github.com itself.
func sameHost(next *http.Request, via []*http.Request) error {
	first := via[0]
	switch {
	case len(via) >= maxRedirects:
		return badAnswer("more than %d redirects", maxRedirects)
	case first.Method != http.MethodGet:
		return badAnswer("a redirect of a %s", first.Method)
	case next.URL.Scheme != "https":
		return badAnswer("a redirect to %s", next.URL.Scheme)
	case !strings.EqualFold(next.URL.Hostname(), first.URL.Hostname()) || next.URL.Port() != "" && next.URL.Port() != "443":
		return badAnswer("a redirect from %s to %s", first.URL.Host, next.URL.Host)
	}
	return nil
}

// open sends request and answers the response when it is a 200 in the identity encoding of at most max bytes by its
// length; the caller reads the body (no further than max + 1) and closes it. Another status is a *GitHubError; the
// response comes with it, its body closed, for its headers.
func (g *GitHub) open(request *http.Request, max int64) (*http.Response, error) {
	request.Header.Set("Accept-Encoding", "identity")
	response, err := g.client.Do(request)
	if verify := (*tls.CertificateVerificationError)(nil); errors.As(err, &verify) {
		return nil, fmt.Errorf("%w: %s: %w", ErrGitHubCertificate, request.URL.Hostname(), err)
	}
	if err != nil {
		return nil, err
	}
	where := request.URL.Hostname() + request.URL.Path
	fail := func(err error) (*http.Response, error) {
		response.Body.Close()
		return response, err
	}
	// the redirect policy holds the host; this holds it whatever the client followed
	if !strings.EqualFold(response.Request.URL.Hostname(), request.URL.Hostname()) {
		return fail(badAnswer("%s answered from %s", where, response.Request.URL.Host))
	}
	if response.StatusCode != http.StatusOK {
		return fail(&GitHubError{Host: request.URL.Hostname(), Path: request.URL.Path, Status: response.StatusCode})
	}
	for _, encoding := range response.Header.Values("Content-Encoding") {
		if !strings.EqualFold(strings.TrimSpace(encoding), "identity") {
			return fail(badAnswer("%s answered in the encoding %q", where, encoding))
		}
	}
	if response.ContentLength > max {
		return fail(fmt.Errorf("%w: %s is %d bytes, the limit is %d", ErrTooLarge, where, response.ContentLength, max))
	}
	return response, nil
}

// fetch is the body of a 200 answer to request, of at most max bytes (open).
func (g *GitHub) fetch(request *http.Request, max int64) (*http.Response, []byte, error) {
	response, err := g.open(request, max)
	if err != nil {
		return response, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, max+1))
	if err != nil {
		return response, nil, err
	}
	if int64(len(body)) > max {
		return response, nil, fmt.Errorf("%w: %s is over %d bytes", ErrTooLarge, request.URL.Hostname()+request.URL.Path, max)
	}
	return response, body, nil
}

// Refs is what github.com's list of refs says of an epoch of the lists.
type Refs struct {
	Epoch uint64
	// Tags is each tag refs/tags/m<epoch>.<anything>, by its name without refs/tags/ ("m1.1042"), with the commit to
	// read it at: the peeled SHA of an annotated tag, the tag's own of a lightweight one (the release makes
	// lightweight tags). The name is not checked here; tags of other epochs are not here: "Look only at tags of your
	// own epoch" (FORMAT.md §1).
	Tags map[string]string
	// Timestamp is the commit at the head of the branch timestamp-e<epoch> (FORMAT.md §1, the format decisions of
	// 2026-12-05, e); empty with no such branch. The timestamp and its signature are read at it, together.
	Timestamp string
	// Date is the Date of github.com's 200 answer to info/refs, the zero time with none or one that does not read as
	// an HTTP date: the reference time's only source ("The reference Date comes only from the github.com info/refs
	// response, never from raw.githubusercontent.com", the format decisions of 2026-12-05, g). It is set whenever
	// such an answer came, even when its list is refused.
	Date time.Time
	// Protocol is the git protocol the list came by: 2 (ls-refs) or 1 (the whole advertisement, v0 or v1).
	Protocol int
}

// Commit is the commit of the version's tag m<epoch>.<version> when the list has it: where a version's files are
// read on GitHub.
func (r Refs) Commit(version uint64) (string, bool) {
	commit, ok := r.Tags[fmt.Sprintf("m%d.%d", r.Epoch, version)]
	return commit, ok
}

// Refs reads the tags of the epoch and the head of its timestamp branch from github.com by git smart-HTTP, not by
// the REST API ("у REST 60 запросов в час на адрес без токена, а все клиенты ноды выходят с одного адреса", rules-v1
// §2.6). It asks info/refs for protocol v2 and, when github.com speaks it, lists only refs/tags/m<epoch>. and
// refs/heads/timestamp-e<epoch> by ls-refs; a server that answers the v0/v1 advertisement instead is read whole.
// Each answer is bounded by MaxRefsSize and must be whole pkt-lines ending in a flush: anything else is an error,
// and the tag check did not complete. The Date of info/refs is in the answer even with an error.
func (g *GitHub) Refs(ctx context.Context, epoch uint64) (Refs, error) {
	out := Refs{Epoch: epoch, Tags: map[string]string{}}
	address := "https://" + gitHost + "/" + GitHubRepository + ".git/info/refs?service=git-upload-pack"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return out, err
	}
	if !g.v1 {
		request.Header.Set("Git-Protocol", "version=2")
	}
	response, body, err := g.fetch(request, MaxRefsSize)
	if response != nil && response.StatusCode == http.StatusOK && strings.EqualFold(response.Request.URL.Hostname(), gitHost) {
		out.Date = httpDate(response.Header)
	}
	if err != nil {
		return out, fmt.Errorf("the list of tags: %w", err)
	}
	if err := mediaType(response, "application/x-git-upload-pack-advertisement"); err != nil {
		return out, err
	}
	lines, err := pktLines(body)
	if err != nil {
		return out, err
	}
	// "# service=git-upload-pack", a flush (the smart-HTTP header), then the version 2 capabilities, or the refs
	if len(lines) < 2 || !lines[0].is("# service=git-upload-pack") || lines[1].kind != pktFlush {
		return out, badAnswer("info/refs does not start with the service's line")
	}
	lines = lines[2:]
	var refs *refList
	switch {
	case len(lines) > 0 && lines[0].is("version 2"):
		out.Protocol = 2
		base := strings.TrimSuffix(response.Request.URL.Path, "/info/refs")
		if base == response.Request.URL.Path {
			return out, badAnswer("info/refs answered from %s", response.Request.URL.Path)
		}
		refs, err = g.lsRefs(ctx, base, epoch, lines[1:])
	default:
		out.Protocol = 1
		if len(lines) > 0 && lines[0].is("version 1") {
			lines = lines[1:]
		}
		refs, err = advertisement(lines)
	}
	if err != nil {
		return out, err
	}
	tagPrefix := fmt.Sprintf("refs/tags/m%d.", epoch)
	branch := fmt.Sprintf("refs/heads/timestamp-e%d", epoch)
	for _, name := range refs.order {
		ref := refs.refs[name]
		switch {
		case name == branch:
			out.Timestamp = ref.oid
		case strings.HasPrefix(name, tagPrefix):
			commit := ref.oid
			if ref.peeled != "" {
				commit = ref.peeled
			}
			out.Tags[strings.TrimPrefix(name, "refs/tags/")] = commit
		}
	}
	return out, nil
}

// lsRefs lists the refs of the epoch's tags and timestamp branch by protocol v2's ls-refs, for a server whose
// capabilities (after "version 2", up to a flush) offer it.
func (g *GitHub) lsRefs(ctx context.Context, base string, epoch uint64, capabilities []pkt) (*refList, error) {
	// the capabilities, a flush, and nothing after it
	if n := len(capabilities); n == 0 || capabilities[n-1].kind != pktFlush {
		return nil, badAnswer("info/refs: the capabilities do not end in a flush")
	}
	lsRefs, sha1 := false, false
	for _, line := range capabilities[:len(capabilities)-1] {
		if line.kind != pktData {
			return nil, badAnswer("info/refs: a pkt-line of kind %d among the capabilities", line.kind)
		}
		key, value, _ := strings.Cut(strings.TrimSuffix(string(line.data), "\n"), "=")
		switch key {
		case "ls-refs":
			lsRefs = true
		case "object-format":
			if value != "sha1" {
				return nil, badAnswer("the repository's objects are of %q", value)
			}
			sha1 = true
		}
	}
	if !lsRefs {
		return nil, badAnswer("protocol version 2 with no ls-refs")
	}
	var body bytes.Buffer
	writePkt(&body, "command=ls-refs\n")
	if sha1 {
		writePkt(&body, "object-format=sha1\n")
	}
	body.WriteString("0001")
	writePkt(&body, "peel\n")
	writePkt(&body, fmt.Sprintf("ref-prefix refs/tags/m%d.\n", epoch))
	writePkt(&body, fmt.Sprintf("ref-prefix refs/heads/timestamp-e%d\n", epoch))
	body.WriteString("0000")
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+gitHost+base+"/git-upload-pack", &body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Git-Protocol", "version=2")
	request.Header.Set("Content-Type", "application/x-git-upload-pack-request")
	request.Header.Set("Accept", "application/x-git-upload-pack-result")
	response, data, err := g.fetch(request, MaxRefsSize)
	if err != nil {
		return nil, fmt.Errorf("ls-refs: %w", err)
	}
	if err := mediaType(response, "application/x-git-upload-pack-result"); err != nil {
		return nil, err
	}
	lines, err := pktLines(data)
	if err != nil {
		return nil, err
	}
	// a response-end may follow the flush (stateless connections)
	if n := len(lines); n >= 2 && lines[n-1].kind == pktEnd && lines[n-2].kind == pktFlush {
		lines = lines[:n-1]
	}
	refs := &refList{refs: map[string]*ref{}}
	for i, line := range lines {
		if line.kind == pktFlush && i == len(lines)-1 {
			return refs, nil
		}
		if line.kind != pktData {
			return nil, badAnswer("ls-refs: a pkt-line of kind %d before the end", line.kind)
		}
		fields := strings.Split(strings.TrimSuffix(string(line.data), "\n"), " ")
		if len(fields) < 2 {
			return nil, badAnswer("ls-refs: the line %q", line.data)
		}
		if err := refs.add(fields[0], fields[1]); err != nil {
			return nil, err
		}
		for _, attribute := range fields[2:] {
			switch key, value, _ := strings.Cut(attribute, ":"); key {
			case "peeled":
				if err := refs.peel(value, fields[1]); err != nil {
					return nil, err
				}
			case "symref-target":
			default:
				return nil, badAnswer("ls-refs: the attribute %q", attribute)
			}
		}
	}
	return nil, badAnswer("ls-refs: the answer does not end in a flush")
}

// advertisement reads the refs of a v0/v1 ref advertisement after its header: "<oid> <name>" lines, the first with
// the capabilities after a NUL, a peeled "<name>^{}" line after an annotated tag's, a flush at the end and nothing
// after it. An empty repository advertises "capabilities^{}" alone.
func advertisement(lines []pkt) (*refList, error) {
	refs := &refList{refs: map[string]*ref{}}
	for i, line := range lines {
		if line.kind == pktFlush && i == len(lines)-1 {
			return refs, nil
		}
		if line.kind != pktData {
			return nil, badAnswer("info/refs: a pkt-line of kind %d before the end", line.kind)
		}
		text := strings.TrimSuffix(string(line.data), "\n")
		if i == 0 {
			text, _, _ = strings.Cut(text, "\x00")
		}
		oid, name, ok := strings.Cut(text, " ")
		if !ok {
			return nil, badAnswer("info/refs: the line %q", line.data)
		}
		switch {
		case i == 0 && name == "capabilities^{}" && oid == strings.Repeat("0", 40):
			// an empty repository: no refs, and nothing more but the flush
			if len(lines) != 2 || lines[1].kind != pktFlush {
				return nil, badAnswer("info/refs: refs after capabilities^{}")
			}
		case strings.HasSuffix(name, "^{}"):
			if err := refs.peel(oid, strings.TrimSuffix(name, "^{}")); err != nil {
				return nil, err
			}
		default:
			if err := refs.add(oid, name); err != nil {
				return nil, err
			}
		}
	}
	return nil, badAnswer("info/refs: the list does not end in a flush")
}

// ref is a ref of the list: its object, and the commit an annotated tag peels to
type ref struct {
	oid, peeled string
}

// refList is the refs of a list in their order, each once
type refList struct {
	order []string
	refs  map[string]*ref
	last  string
}

func (l *refList) add(oid, name string) error {
	if !isOID(oid) || !refName(name) {
		return badAnswer("the ref %q %q", oid, name)
	}
	if _, twice := l.refs[name]; twice {
		return badAnswer("the ref %q twice", name)
	}
	l.refs[name] = &ref{oid: oid}
	l.order = append(l.order, name)
	l.last = name
	return nil
}

// peel is the peeled line of the ref just added, once
func (l *refList) peel(oid, name string) error {
	last, ok := l.refs[name]
	if !isOID(oid) || !ok || name != l.last || last.peeled != "" {
		return badAnswer("the peeled ref %q %q", oid, name)
	}
	last.peeled = oid
	return nil
}

// isOID says whether text is an object name of SHA-1: 40 lower-case hex digits
func isOID(text string) bool {
	if len(text) != 40 {
		return false
	}
	for i := 0; i < len(text); i++ {
		if c := text[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// refName says whether name may be a ref's name in a list: not empty, no space, no control character. Git allows
// more than the lists' tags use (bytes of UTF-8 in a branch's name among them): what is not the epoch's is passed
// over, and a branch of another name must not make the list unreadable.
func refName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		if c := name[i]; c <= ' ' || c == 0x7f {
			return false
		}
	}
	return true
}

// The kinds of pkt-line (git's gitprotocol-common(5), gitprotocol-v2(5)).
const (
	pktData  = iota
	pktFlush // 0000
	pktDelim // 0001
	pktEnd   // 0002, response-end
)

type pkt struct {
	kind int
	data []byte
}

// is says whether the line is a data line of text, with or without its LF
func (p pkt) is(text string) bool {
	return p.kind == pktData && strings.TrimSuffix(string(p.data), "\n") == text
}

// pktLines splits body into pkt-lines: four hex digits of the length (the four counted), then the payload; 0000,
// 0001 and 0002 are the special packets. A length of 3 or less that is none of them, of more than 65520, or past the
// body's end is an error: a list cut short is not whole.
func pktLines(body []byte) ([]pkt, error) {
	var lines []pkt
	for len(body) > 0 {
		if len(body) < 4 {
			return nil, badAnswer("a pkt-line cut short")
		}
		length := 0
		for _, c := range body[:4] {
			var digit int
			switch {
			case c >= '0' && c <= '9':
				digit = int(c - '0')
			case c >= 'a' && c <= 'f':
				digit = int(c-'a') + 10
			case c >= 'A' && c <= 'F':
				digit = int(c-'A') + 10
			default:
				return nil, badAnswer("a pkt-line's length %q", body[:4])
			}
			length = length<<4 | digit
		}
		switch {
		case length == 0:
			lines = append(lines, pkt{kind: pktFlush})
			body = body[4:]
			continue
		case length == 1:
			lines = append(lines, pkt{kind: pktDelim})
			body = body[4:]
			continue
		case length == 2:
			lines = append(lines, pkt{kind: pktEnd})
			body = body[4:]
			continue
		case length < 4 || length > maxPktLine:
			return nil, badAnswer("a pkt-line's length %q", body[:4])
		case length > len(body):
			return nil, badAnswer("a pkt-line cut short")
		}
		lines = append(lines, pkt{kind: pktData, data: body[4:length]})
		body = body[length:]
	}
	return lines, nil
}

func writePkt(out *bytes.Buffer, text string) {
	fmt.Fprintf(out, "%04x%s", len(text)+4, text)
}

// mediaType holds the answer's Content-Type to the one git's smart-HTTP gives: another (a page of a portal, the dumb
// protocol) is not a list of refs.
func mediaType(response *http.Response, want string) error {
	got, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || got != want {
		return badAnswer("%s answered %q, not %s", response.Request.URL.Path, response.Header.Get("Content-Type"), want)
	}
	return nil
}

// httpDate is the answer's Date when there is one and it reads as an HTTP date (RFC 9110 §5.6.7, the IMF-fixdate
// GitHub writes) within 1970 … 2^53 seconds; the zero time otherwise.
func httpDate(header http.Header) time.Time {
	values := header.Values("Date")
	if len(values) != 1 {
		return time.Time{}
	}
	date, err := time.Parse(http.TimeFormat, values[0])
	if err != nil || date.Unix() < 1 || uint64(date.Unix()) > MaxVersion {
		return time.Time{}
	}
	return date
}

// File is the file at name in the commit, of at most max bytes, from raw.githubusercontent.com by the commit's SHA:
// a version's files are read by its commit, "never by the tag name" (FORMAT.md §1). A 404 is ErrGitHubNotFound, a
// longer file ErrTooLarge. Only the bytes are taken: the answer's Date is never a reference.
func (g *GitHub) File(ctx context.Context, commit, name string, max int64) ([]byte, error) {
	address, err := rawAddress(commit, name)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	_, body, err := g.fetch(request, max)
	return body, err
}

// rawAddress is the address of a file of a commit: https://raw.githubusercontent.com/<repository>/<sha>/<name>.
func rawAddress(commit, name string) (string, error) {
	if !isOID(commit) {
		return "", fmt.Errorf("%w: %q is not a commit's SHA", ErrGitHubAnswer, commit)
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." || strings.IndexFunc(part, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' && r != '-' && r != '_'
		}) >= 0 {
			return "", fmt.Errorf("nikorules: %q is not a name of the lists' files", name)
		}
	}
	return "https://" + rawHost + "/" + GitHubRepository + "/" + commit + "/" + name, nil
}

// Commit is the Source of the files of a commit on raw.githubusercontent.com: what the store installs a version from
// when it takes the version from GitHub (GitHubVersion.Commit). Its path is the file's name in the version
// (File.Name). The Date it answers is always the zero time: one of raw.githubusercontent.com is never a reference.
func (g *GitHub) Commit(commit string) Source {
	return gitHubCommit{g, commit}
}

type gitHubCommit struct {
	g      *GitHub
	commit string
}

// Get writes the file to out, no more than max bytes. After an error there is no file out.
func (s gitHubCommit) Get(ctx context.Context, path string, max int64, out string) (time.Time, error) {
	if err := s.get(ctx, path, max, out); err != nil {
		os.Remove(out)
		if errors.Is(err, ErrGitHubNotFound) {
			err = fmt.Errorf("%w: %w", ErrNotHeld, err)
		}
		return time.Time{}, err
	}
	return time.Time{}, nil
}

func (s gitHubCommit) get(ctx context.Context, path string, max int64, out string) error {
	address, err := rawAddress(s.commit, path)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	response, err := s.g.open(request, max)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	file, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	written, err := io.Copy(file, io.LimitReader(response.Body, max+1))
	if err == nil && written > max {
		err = fmt.Errorf("%w: %s is over %d bytes", ErrTooLarge, path, max)
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}
