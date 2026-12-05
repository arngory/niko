package ruleset

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"libcore/nikoconf"
)

// Files are the downloaded rule-sets in a directory, as RuleSetFiles keeps them: each item's file named by its URL
// (nikoconf.RuleSetFileName), and beside it "<file>.kinds", what Check found in it; a kinds file older than its file
// is not about it, and one of a check that did not tell NotForDNS (no DNSChecked: an earlier version's) is checked
// anew where the file may be read. They are what a build sees (nikoconf.RuleSets).
//
// A download a DNS rule can not take does not replace a file one can (keep): a running config may have that set in
// a DNS rule, and the core reads the file again where it changes, while its DNS rules stay as they were built
// (sing-box's legacy DNS mode, which the build's rules are in, does not look at a set again) — every name asked would
// go to that rule's server, the direct resolver for a rule that goes direct. The download waits beside the file as
// its pending version, "<file>.pending" and its kinds: a build takes the set by the pending version's kinds (out of
// the DNS rule), and once the core of a build that has the set in no DNS rule runs, the pending version replaces the
// file (Taken.Promote; the app's, RuleSetFiles.promote).
type Files struct {
	Dir string
}

// moves are the renames of the files in use and their pending versions (keep, Taken.Promote): one at a time.
var moves sync.Mutex

func pendingFile(file string) string { return file + ".pending" }

// fitForDNS: a DNS rule can take a set of these kinds (nikoconf's usableInDNS, RuleSetFiles.usableInDns).
func fitForDNS(kinds int) bool { return kinds&int(HasDomain) != 0 && kinds&int(NotForDNS) == 0 }

// pending is the item's pending version where there is one: its file's info and its kinds.
func (f Files) pending(item string) (os.FileInfo, int, bool) {
	file := pendingFile(f.file(item))
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return nil, 0, false
	}
	kinds, ok := readKinds(file)
	if !ok || kinds&int(DNSChecked) == 0 {
		return nil, 0, false
	}
	return info, kinds, true
}

// The fetch's bounds, RuleSetFiles.download's: a server that answers and then goes quiet holds no update.
const (
	FetchTimeout = 120 * time.Second
	IdleTimeout  = 30 * time.Second
)

// Client fetches rule-sets.
type Client struct {
	// Transport is the HTTP transport; nil: http.DefaultTransport's like, direct, the system's certificates
	Transport http.RoundTripper
	// UserAgent is sent where set
	UserAgent string
	// Timeout and Idle: zero for FetchTimeout and IdleTimeout
	Timeout, Idle time.Duration
	// Control is asked of each socket of the client's own transport before it connects (net.Dialer.Control), with the
	// address it connects to, a redirect's and each address of a name alike: an error refuses the connection and is
	// the download's (FetchError.Err). nil: none
	Control func(network, address string, conn syscall.RawConn) error
	// StatusOnly: an answer that is no rule-set is told as that alone, without its size and what the check found in
	// it (the answer is not the reader's to see)
	StatusOnly bool
	// roots: a test's own authorities; nil: the system's
	roots *x509.CertPool
}

// notRuleSet is why an answer is no rule-set, as the client's reader is told it.
func (c *Client) notRuleSet(err error) error {
	if c.StatusOnly {
		return ErrNotRuleSet
	}
	return err
}

func (f Files) file(item string) string { return filepath.Join(f.Dir, nikoconf.RuleSetFileName(item)) }

func kindsFile(file string) string { return file + ".kinds" }

// Path is the item's file where it is here and not empty, "" otherwise (RuleSetFiles.available but fetchable).
func (f Files) Path(item string) string {
	file := f.file(item)
	if info, err := os.Stat(file); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		return file
	}
	return ""
}

// Kinds is RuleSetFiles.kinds: those of the pending version where there is one (the next build's: a pending version is
// one a DNS rule can not take, Files); else what the kinds file says, where it is not older than the file and is of a
// check that tells NotForDNS; else, with check, the file checked now and its kinds kept. What an earlier version's
// check kept is taken only where the file is not read now (without check, or it does not load): as it is, but for a
// set with domains and IP CIDRs, whose layout it does not say, and which is then not for DNS (keptBefore).
func (f Files) Kinds(item string, check bool) (int, bool) {
	if _, kinds, ok := f.pending(item); ok {
		return kinds, true
	}
	return f.liveKinds(item, check)
}

// liveKinds are Kinds of the file in use, whatever is pending.
func (f Files) liveKinds(item string, check bool) (int, bool) {
	file := f.file(item)
	kept, ok := readKinds(file)
	if ok && kept&int(DNSChecked) != 0 {
		return kept, true
	}
	if check && nikoconf.RuleSetFetchable(item) && f.Path(item) != "" {
		if kinds, err := Check(file, nikoconf.RuleSetFormat(item)); err == nil {
			_ = writeFile(kindsFile(file), []byte(strconv.Itoa(int(kinds))))
			return int(kinds), true
		}
		// not loadable: the next update replaces it
	}
	if ok {
		return keptBefore(kept), true
	}
	return 0, false
}

// keptBefore is what a result without DNSChecked (kept by an earlier version) is taken for where the file is not
// read anew: a set with domains and IP CIDRs is not for DNS, since nothing says its IP CIDRs stand beside domains;
// one of domains alone or of IP CIDRs alone stays as it was.
func keptBefore(kinds int) int {
	if kinds&int(HasDomain) != 0 && kinds&int(HasIP) != 0 {
		return kinds | int(NotForDNS)
	}
	return kinds
}

func readKinds(file string) (int, bool) {
	info, err := os.Stat(file)
	if err != nil {
		return 0, false
	}
	kinds := kindsFile(file)
	kindsInfo, err := os.Stat(kinds)
	if err != nil || kindsInfo.ModTime().Before(info.ModTime()) || kindsInfo.Size() > 16 {
		return 0, false
	}
	data, err := os.ReadFile(kinds)
	if err != nil {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	return n, err == nil
}

// Info is what is known of an item's file.
type Info struct {
	// Size and Modified: the file's; zero where it is not here
	Size     int64
	Modified time.Time
	// Kinds: what its check said (HasDomain, HasIP, NotForDNS; DNSChecked unless an earlier version's check kept
	// it), as the kinds file has it; KindsKnown false where there is none
	Kinds      int
	KindsKnown bool
	// Pending: a newer version waits beside the file (Files), fetched at PendingModified
	Pending         bool
	PendingModified time.Time
}

// Stat is what is known of the item's file, without reading it.
func (f Files) Stat(item string) Info {
	file := f.Path(item)
	if file == "" {
		return Info{}
	}
	var info Info
	if fi, err := os.Stat(file); err == nil {
		info.Size, info.Modified = fi.Size(), fi.ModTime()
	}
	info.Kinds, info.KindsKnown = readKinds(file)
	if pending, _, ok := f.pending(item); ok {
		info.Pending, info.PendingModified = true, pending.ModTime()
	}
	return info
}

// The download's errors, by what went wrong; none names the address (a list's URL may hold a token), a redirect
// refused its host alone.
var (
	// ErrNotHTTPS: only https lists are fetched (a list in the clear could be any list, one sending all traffic
	// around the proxy)
	ErrNotHTTPS = errors.New("only https lists are fetched")
	// ErrNotRuleSet: what came is not a rule-set the core loads
	ErrNotRuleSet = errors.New("not a rule-set")
)

// FetchError is a download that did not get an answer to keep: the server's status, or the connection's failure.
type FetchError struct {
	Message string
	// Err is the connection's failure; nil for a status
	Err error
}

func (e *FetchError) Error() string { return e.Message }

func (e *FetchError) Unwrap() error { return e.Err }

// Download fetches an item's rule-set as RuleSetFiles.download does: a GET of its URL, a 200 alone taken, a body of
// MaxSize at most (refused before a byte is saved where the server says it is larger), at most Timeout in all and
// Idle without a byte; a file of 5 bytes at least that begins as its format does and that the core loads (Check)
// replaces the item's, then its kinds are kept, or waits beside it as its pending version (keep). A failed download
// leaves the file there was. The kinds.
func (f Files) Download(ctx context.Context, c *Client, item string) (int, error) {
	if !nikoconf.IsRuleSetItem(item) || !nikoconf.RuleSetFetchable(item) {
		return 0, ErrNotHTTPS
	}
	address := nikoconf.RuleSetURL(item)
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return 0, errors.New("not an address")
	}
	timeout, idle := c.Timeout, c.Idle
	if timeout == 0 {
		timeout = FetchTimeout
	}
	if idle == 0 {
		idle = IdleTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// the idle bound runs from the start: the dial and the wait for the answer count as waits without progress
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	timer := time.AfterFunc(idle, stop)
	defer timer.Stop()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return 0, errors.New("not an address")
	}
	if c.UserAgent != "" {
		request.Header.Set("User-Agent", c.UserAgent)
	}
	transport := c.Transport
	if transport == nil {
		// one list a connection: none left idle with its goroutines after the download (as nikosub's fetch)
		transport = &http.Transport{Proxy: nil, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 30 * time.Second,
			DisableKeepAlives: true, DialContext: (&net.Dialer{Control: c.Control}).DialContext,
			TLSClientConfig: &tls.Config{RootCAs: c.roots}}
	}
	client := &http.Client{Transport: transport, CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		// a redirect stays on https: the list is what the user named, not what a plain address gives (the refusal
		// reads as libcore's checkRedirect's, the app's: the schemes and the host, not the address)
		if !strings.EqualFold(next.URL.Scheme, "https") {
			return fmt.Errorf("a redirect from https to %s refused (%s)", strings.ToLower(next.URL.Scheme), next.URL.Host)
		}
		return nil
	}}
	response, err := client.Do(request)
	if err != nil {
		return 0, &FetchError{Message: fetchFailure(ctx, err), Err: err}
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return 0, &FetchError{Message: "HTTP " + strconv.Itoa(response.StatusCode)}
	}
	if response.ContentLength > MaxSize {
		return 0, c.notRuleSet(fmt.Errorf("%w: %d bytes", ErrNotRuleSet, response.ContentLength))
	}
	if err = os.MkdirAll(f.Dir, 0o700); err != nil {
		return 0, err
	}
	file := f.file(item)
	// each download writes its own: two of the same list at once do not mix
	tmp, err := os.CreateTemp(f.Dir, filepath.Base(file)+".*.tmp")
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp.Name())
	n, err := copyIdle(tmp, response.Body, timer, idle)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return 0, &FetchError{Message: fetchFailure(ctx, err)}
	}
	if n > MaxSize {
		return 0, c.notRuleSet(fmt.Errorf("%w: over %d bytes", ErrNotRuleSet, MaxSize))
	}
	format := nikoconf.RuleSetFormat(item)
	head := make([]byte, 16)
	if in, err := os.Open(tmp.Name()); err == nil {
		read, _ := io.ReadFull(in, head)
		head = head[:read]
		in.Close()
	}
	if n < 5 || !LooksValid(head, format) {
		return 0, c.notRuleSet(fmt.Errorf("%w (%d bytes)", ErrNotRuleSet, n))
	}
	// read as the core reads it: a file it can not load (a newer format, say) would fail every start
	kinds, err := Check(tmp.Name(), format)
	if err != nil {
		return 0, c.notRuleSet(fmt.Errorf("%w: %v", ErrNotRuleSet, err))
	}
	if err = f.keep(item, tmp.Name(), int(kinds)); err != nil {
		return 0, err
	}
	return int(kinds), nil
}

// keep puts a checked download in place: as the file in use, its kinds after it, and no pending version left (this
// one is newer); but where the file in use is one a DNS rule can take and the download is not, beside it as its
// pending version (Files).
func (f Files) keep(item, download string, kinds int) error {
	moves.Lock()
	defer moves.Unlock()
	file := f.file(item)
	target := file
	if !fitForDNS(kinds) && f.Path(item) != "" {
		if live, ok := f.liveKinds(item, true); ok && fitForDNS(live) {
			target = pendingFile(file)
		}
	}
	if err := os.Rename(download, target); err != nil {
		return err
	}
	// after the file: a kinds file older than it is not taken
	_ = writeFile(kindsFile(target), []byte(strconv.Itoa(kinds)))
	if target == file {
		_ = os.Remove(pendingFile(file))
		_ = os.Remove(kindsFile(pendingFile(file)))
	}
	return nil
}

// Taken are the files as one build takes them (nikoconf.RuleSets): Files, and which items a DNS rule of the build
// may have (their kinds fit for one at some ask), so that a pending version replaces the file in use only where the
// core of that build has the set in no DNS rule (Promote).
type Taken struct {
	Files
	mu sync.Mutex
	// asked: an item's kinds asked, true where they were fit for a DNS rule at some ask
	asked map[string]bool
}

func (t *Taken) Kinds(item string, check bool) (int, bool) {
	kinds, ok := t.Files.Kinds(item, check)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.asked == nil {
		t.asked = map[string]bool{}
	}
	t.asked[item] = t.asked[item] || ok && fitForDNS(kinds)
	return kinds, ok
}

// Promote puts the pending version of each set the build has in no DNS rule in place of the file in use, its kinds
// after it. Called once the core of that build runs (the one before it closed): it reads the file again, and a
// pending version is one a DNS rule can not take, whichever (keep) — that build took the pending version there was
// (Kinds), or a download put a newer one in its place since. The items promoted.
func (t *Taken) Promote() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	moves.Lock()
	defer moves.Unlock()
	var promoted []string
	for item, fit := range t.asked {
		if fit {
			continue
		}
		if _, _, ok := t.pending(item); !ok {
			continue
		}
		file := t.file(item)
		if os.Rename(pendingFile(file), file) != nil {
			continue
		}
		_ = os.Rename(kindsFile(pendingFile(file)), kindsFile(file))
		promoted = append(promoted, item)
	}
	sort.Strings(promoted)
	return promoted
}

// copyIdle copies at most MaxSize+1 bytes, each read putting the idle bound off.
func copyIdle(w io.Writer, r io.Reader, timer *time.Timer, idle time.Duration) (int64, error) {
	buffer := make([]byte, 32<<10)
	var total int64
	limited := io.LimitReader(r, MaxSize+1)
	for {
		n, err := limited.Read(buffer)
		if n > 0 {
			timer.Reset(idle)
			if _, werr := w.Write(buffer[:n]); werr != nil {
				return total, werr
			}
			total += int64(n)
		}
		if errors.Is(err, io.EOF) {
			return total, nil
		}
		if err != nil {
			return total, err
		}
	}
}

// fetchFailure is why a fetch failed, without its address: net/http's errors name the URL.
func fetchFailure(ctx context.Context, err error) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "no answer in time"
	}
	if ctx.Err() != nil {
		return "the server went quiet, or the download was stopped"
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return strings.ToValidUTF8(err.Error(), "�")
}

// LooksValid is RuleSetFiles.looksValid: a file begins as a rule-set of its format, the magic "SRS" of a binary one,
// a JSON object.
func LooksValid(head []byte, format string) bool {
	if format == "binary" {
		return len(head) >= 4 && bytes.HasPrefix(head, []byte("SRS"))
	}
	for _, b := range head {
		// Kotlin's isWhitespace of the byte as a char
		if unicode.IsSpace(rune(b)) || b == 0x1c || b == 0x1d || b == 0x1e || b == 0x1f {
			continue
		}
		return b == '{'
	}
	return false
}

// Update downloads the items whose files are missing or older than maxAge (RuleSetFiles.update), between files
// stopping once ctx is done. What each got: its error, nil for one downloaded; an item fresh enough is not there.
func (f Files) Update(ctx context.Context, c *Client, items []string, maxAge time.Duration, now time.Time) map[string]error {
	results := map[string]error{}
	seen := map[string]bool{}
	for _, item := range items {
		if !nikoconf.IsRuleSetItem(item) || seen[item] {
			continue
		}
		seen[item] = true
		if ctx.Err() != nil {
			break
		}
		if !nikoconf.RuleSetFetchable(item) {
			results[item] = ErrNotHTTPS
			continue
		}
		// a pending version is the newest fetched
		if info := f.Stat(item); info.Size > 0 && now.Sub(latest(info.Modified, info.PendingModified)) < maxAge {
			continue
		}
		_, err := f.Download(ctx, c, item)
		results[item] = err
	}
	return results
}

// RemoveUnused removes the files no item of used names (a rule turned off keeps its), and downloads left half done
// an hour ago (RuleSetFiles.removeUnused).
func (f Files) RemoveUnused(used []string, now time.Time) {
	names := map[string]bool{}
	for _, item := range used {
		names[nikoconf.RuleSetFileName(item)] = true
	}
	entries, err := os.ReadDir(f.Dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !e.Type().IsRegular() {
			continue
		}
		unused := !names[strings.TrimSuffix(strings.TrimSuffix(name, ".kinds"), ".pending")]
		if strings.HasSuffix(name, ".tmp") {
			info, err := e.Info()
			unused = err == nil && info.ModTime().Before(now.Add(-time.Hour))
		}
		if unused {
			_ = os.Remove(filepath.Join(f.Dir, name))
		}
	}
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// writeFile writes a small file for the daemon alone, through a temporary beside it.
func writeFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Close()
	} else {
		tmp.Close()
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
