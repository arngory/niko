// Package gittags reads the release tags of a repository on GitHub by git smart-HTTP, and the files of a commit from
// raw.githubusercontent.com: the way Niko finds a release of niko-resolvers (RELEASES.md §1, §1.1) and, with another
// prefix, of niko-routes (rules-v1 §2.6). Nothing here keeps state, reads a clock or decides what a release is: the
// tags come out as names, versions and commits, and what a tag's files mean is the reader's (nikoresolvers).
//
// The package never dials: every request goes through the *http.Client the caller gives it, which on Android and the
// desktop is one whose connections run through the running core, so that from the user's network the check is not a
// request to GitHub.
//
// Tags are listed as RELEASES.md §1.1 says:
//
//   - protocol v2 first: POST git-upload-pack with "Git-Protocol: version=2", the body "command=ls-refs", a delimiter,
//     "peel", one "ref-prefix refs/tags/<prefix><epoch>." for each epoch the reader takes, a flush;
//   - protocol v0 as the fallback, GET info/refs?service=git-upload-pack, when v2 fails (another status or
//     Content-Type, an answer that does not parse), but not after a 403 or 429 from v2: those are GitHub's limits for
//     an address, and a second request only spends them;
//   - both are read as a stream, never held whole (v0 lists every ref of the repository, refs/pull/<N>/head
//     included), under the caps of Limits: an answer of at most 64 MiB, the 4096 highest canonical tags above the held
//     version, the first 8 false names as alarms and the rest as one, a ref name cut at 256 bytes.
package gittags

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"libcore/gittags/internal/insecure"
)

// The kinds of GitHub's answers a check tells apart, for errors.Is.
var (
	// ErrLimited: GitHub answered 403 or 429, its limits for an address. The tag check does not go on to another
	// protocol after it.
	ErrLimited = errors.New("gittags: GitHub's limits")
	// ErrNotFound: 404, GitHub has no such file at the commit (or no such repository): GitHub's own answer.
	ErrNotFound = errors.New("gittags: not on GitHub")
	// ErrUnavailable: a 5xx of GitHub.
	ErrUnavailable = errors.New("gittags: GitHub is unavailable")
	// ErrAnswer: an answer that is not what was asked: another status, a redirect off the host asked or of a POST, an
	// encoding other than identity, another Content-Type, a list of refs that is not pkt-lines.
	ErrAnswer = errors.New("gittags: GitHub's answer is not as asked")
	// ErrTooLarge: an answer or a file over its cap.
	ErrTooLarge = errors.New("gittags: over the size limit")
	// ErrIncomplete: the list of tags was cut off before its final flush, or was over its cap: the check did not
	// complete, and nothing of what was read is an answer.
	ErrIncomplete = errors.New("gittags: the list of tags is not whole")
)

// StatusError is an answer of GitHub with another status than 200.
type StatusError struct {
	Host   string
	Path   string
	Status int
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s%s: HTTP %d", e.Host, e.Path, e.Status)
}

// Is makes the status one of ErrLimited (403, 429), ErrNotFound (404), ErrUnavailable (5xx) or ErrAnswer (any other).
func (e *StatusError) Is(target error) bool {
	switch target {
	case ErrLimited:
		return e.Status == http.StatusForbidden || e.Status == http.StatusTooManyRequests
	case ErrNotFound:
		return e.Status == http.StatusNotFound
	case ErrUnavailable:
		return e.Status >= 500
	case ErrAnswer:
		return e.Status < 500 && e.Status != http.StatusForbidden && e.Status != http.StatusTooManyRequests &&
			e.Status != http.StatusNotFound
	}
	return false
}

func badAnswer(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrAnswer, fmt.Sprintf(format, args...))
}

// Source is a repository on GitHub and the client that reaches it.
type Source struct {
	// Client makes every request. It is required and never replaced: the package dials through it and through
	// nothing else. Its redirect policy is replaced, on a copy, by one that follows a GET to the same host only.
	Client *http.Client
	// Repository is "owner/name", "arngory/niko-resolvers".
	Repository string
	// GitBase is where the repository's git endpoints are, "https://github.com" when empty; RawBase is where its files
	// are, "https://raw.githubusercontent.com" when empty. Tests point them at a fake server.
	GitBase, RawBase string
}

const (
	defaultGitBase = "https://github.com"
	defaultRawBase = "https://raw.githubusercontent.com"
	maxRedirects   = 5
)

func (s Source) gitBase() string {
	return strings.TrimSuffix(cmpOr(s.GitBase, defaultGitBase), "/")
}

func (s Source) rawBase() string {
	return strings.TrimSuffix(cmpOr(s.RawBase, defaultRawBase), "/")
}

func cmpOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func (s Source) validate() error {
	if s.Client == nil {
		return errors.New("gittags: no http client; the package never dials by itself")
	}
	for _, base := range []string{s.gitBase(), s.rawBase()} {
		u, err := url.Parse(base)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
			u.Scheme != "https" && !(u.Scheme == "http" && insecure.Allowed.Load()) {
			return fmt.Errorf("gittags: %q is not an https address", base)
		}
	}
	if s.Repository == "" || strings.Count(s.Repository, "/") != 1 || strings.ContainsAny(s.Repository, " ?#\\") {
		return fmt.Errorf("gittags: %q is not a repository (owner/name)", s.Repository)
	}
	return nil
}

// client is the caller's client with the redirect policy of this package.
func (s Source) client() *http.Client {
	c := *s.Client
	c.CheckRedirect = sameHost
	return &c
}

// sameHost is the redirect policy: a GET only, to the host and the scheme asked, five at most. GitHub moves a renamed
// repository's address on the same host.
func sameHost(next *http.Request, via []*http.Request) error {
	first := via[0]
	switch {
	case len(via) >= maxRedirects:
		return badAnswer("more than %d redirects", maxRedirects)
	case first.Method != http.MethodGet:
		return badAnswer("a redirect of a %s", first.Method)
	case next.URL.Scheme != first.URL.Scheme:
		return badAnswer("a redirect from %s to %s", first.URL.Scheme, next.URL.Scheme)
	case !strings.EqualFold(next.URL.Host, first.URL.Host):
		return badAnswer("a redirect from %s to %s", first.URL.Host, next.URL.Host)
	}
	return nil
}

// open sends the request and answers the response when it is a 200 in the identity encoding whose length, if it says
// one, is at most max; the caller reads the body (no further than max + 1) and closes it.
func (s Source) open(request *http.Request, max int64) (*http.Response, error) {
	request.Header.Set("Accept-Encoding", "identity")
	response, err := s.client().Do(request)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*http.Response, error) {
		response.Body.Close()
		return nil, err
	}
	where := request.URL.Hostname() + request.URL.Path
	// the redirect policy holds the host; this holds it whatever the client followed (a RoundTripper may leave
	// Response.Request empty: then the answer is of the request sent)
	if final := response.Request; final != nil && final.URL != nil && !strings.EqualFold(final.URL.Host, request.URL.Host) {
		return fail(badAnswer("%s answered from %s", where, final.URL.Host))
	}
	if response.StatusCode != http.StatusOK {
		return fail(&StatusError{Host: request.URL.Hostname(), Path: request.URL.Path, Status: response.StatusCode})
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
