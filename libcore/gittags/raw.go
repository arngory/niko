package gittags

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// IsCommit says whether text is an object name of SHA-1 as git writes it: 40 lower-case hex digits.
func IsCommit(text string) bool {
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

// RawURL is the address of a file of a commit: <raw base>/<repository>/<sha>/<name>.
func (s Source) RawURL(commit, name string) (string, error) {
	if !IsCommit(commit) {
		return "", fmt.Errorf("%w: %q is not a commit's SHA", ErrAnswer, commit)
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." || strings.IndexFunc(part, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' && r != '-' && r != '_'
		}) >= 0 {
			return "", fmt.Errorf("gittags: %q is not a name of a release's files", name)
		}
	}
	return s.rawBase() + "/" + s.Repository + "/" + commit + "/" + name, nil
}

// Raw is the file at name in the commit, of at most max bytes, from raw.githubusercontent.com by the commit's SHA: a
// release's files are read by its commit, "never by the tag's name" (RELEASES.md §1). A 404 is ErrNotFound, a longer
// file ErrTooLarge; nothing longer than max is read.
func (s Source) Raw(ctx context.Context, commit, name string, max int64) ([]byte, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	address, err := s.RawURL(commit, name)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	response, err := s.open(request, max)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > max {
		return nil, fmt.Errorf("%w: %s is over %d bytes", ErrTooLarge, name, max)
	}
	return body, nil
}
