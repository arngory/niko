package nikoupdater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/blake2b"

	"libcore/minisign"
)

// The window's releases (niko-desktop's release.yml): a tag vX.Y.Z of arngory/niko-desktop, its files, their SHA256SUMS
// and that one's minisign signature by one of TrustedKeys, with the trusted comment "niko-desktop vX.Y.Z". What GitHub
// says of a release is not trusted: its number is taken from the signed comment, a file only by the signed list's hash.

// Releases is where GitHub tells of the releases, the newest first.
const Releases = "https://api.github.com/repos/arngory/niko-desktop/releases?per_page=20"

// Kind is how this copy of the window was installed: which file of a release is its update.
type Kind int

const (
	WindowsSetup Kind = iota + 1
	WindowsPortable
	Debian
)

// file is the name of a release's file of a kind (packaging/).
func (k Kind) file(version string) string {
	switch k {
	case WindowsSetup:
		return "Niko-" + version + "-x64-setup.exe"
	case WindowsPortable:
		return "Niko-" + version + "-x64-portable.zip"
	case Debian:
		return "niko_" + version + "_amd64.deb"
	}
	return ""
}

const (
	maxList  = 4 << 20
	maxSums  = 64 << 10
	maxNotes = 32 << 10
	// MaxFile is the most a release's file may weigh: a package is some 60 MB
	MaxFile = 300 << 20

	smallTimeout = 30 * time.Second
	// idleTimeout: a file's download goes on while it moves (a DNS tunnel is slow), and ends when nothing comes so long
	idleTimeout = 2 * time.Minute
)

// ErrSignature: the release is not signed as the window's are, or does not have the file it should.
var ErrSignature = errors.New("the release's signature does not hold")

// ErrVersion: the window is of no release (a build of the developer's).
var ErrVersion = errors.New("the window's version is no release's")

// Release is a newer release, its list checked: File of SHA256 is this kind's update.
type Release struct {
	Version string
	// Notes are GitHub's text of the release, in no way signed; Page its address there
	Notes  string
	Page   string
	File   string
	Size   int64
	SHA256 string
	url    string
}

var (
	versionTag = regexp.MustCompile(`^v(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$`)
	// the owner's releases, whatever the repository's name after a rename, as the app has it (Updates.kt)
	assetURL = regexp.MustCompile(`^https://github\.com/arngory/[A-Za-z0-9._-]+/releases/download/[^/?#]+/[^/?#]+$`)
	sumLine  = regexp.MustCompile(`^([0-9a-f]{64}) [ *]([^/\\]+)$`)
)

type version [3]int

func parseVersion(tag string) (v version, ok bool) {
	m := versionTag.FindStringSubmatch(tag)
	if m == nil {
		return v, false
	}
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	return v, true
}

func (v version) over(other version) bool {
	for i := range v {
		if v[i] != other[i] {
			return v[i] > other[i]
		}
	}
	return false
}

var (
	// ErrLimit: GitHub answers no more for a while: it counts the questions of an address, which a node's users share
	ErrLimit = errors.New("GitHub takes no more questions from this address for now")
	// ErrWrite: the file could not be written here
	ErrWrite = errors.New("the file was not written")
)

// Checker asks GitHub with Client, whose transport says which way.
type Checker struct {
	Client    *http.Client
	UserAgent string
	// Keys are TrustedKeys (a test's own)
	Keys []minisign.PublicKey
	// list and asset are the releases' address and what a file's may be; a test's
	list  string
	asset *regexp.Regexp
}

func (c *Checker) get(ctx context.Context, address string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, smallTimeout)
	defer cancel()
	body, _, err := c.open(ctx, address)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("an answer over %d bytes", limit)
	}
	return data, nil
}

func (c *Checker) open(ctx context.Context, address string) (io.ReadCloser, int64, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, 0, err
	}
	request.Header.Set("User-Agent", c.UserAgent)
	response, err := c.Client.Do(request)
	if err != nil {
		return nil, 0, err
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		if response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusTooManyRequests {
			return nil, 0, fmt.Errorf("%w: %s", ErrLimit, response.Status)
		}
		return nil, 0, fmt.Errorf("GitHub answered %s", response.Status)
	}
	return response.Body, response.ContentLength, nil
}

// Latest is the newest release over installed (X.Y.Z) that has kind's file, its signed list checked; nil for none.
// A pre-release is taken only by a window before 1.0, whose releases all are, and only one before 1.0. A newest one that does not check is an
// error, no older one in its place.
func (c *Checker) Latest(ctx context.Context, kind Kind, installed string) (*Release, error) {
	current, ok := parseVersion("v" + installed)
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrVersion, installed)
	}
	list := c.list
	if list == "" {
		list = Releases
	}
	data, err := c.get(ctx, list, maxList)
	if err != nil {
		return nil, err
	}
	var releases []struct {
		Tag        string `json:"tag_name"`
		Body       string `json:"body"`
		Page       string `json:"html_url"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
		Assets     []struct {
			Name string `json:"name"`
			Size int64  `json:"size"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err = json.Unmarshal(data, &releases); err != nil {
		return nil, fmt.Errorf("GitHub's list of releases: %w", err)
	}
	newest := current
	var found *Release
	var sums, signature string
	allowed := c.asset
	if allowed == nil {
		allowed = assetURL
	}
	for _, r := range releases {
		v, ok := parseVersion(r.Tag)
		if !ok || r.Draft || r.Prerelease && (current[0] > 0 || v[0] > 0) || !v.over(newest) {
			continue
		}
		next := &Release{Version: r.Tag[1:], Notes: r.Body, Page: r.Page, File: kind.file(r.Tag[1:])}
		nextSums, nextSignature := "", ""
		for _, a := range r.Assets {
			if !allowed.MatchString(a.URL) {
				continue
			}
			switch a.Name {
			case next.File:
				next.url, next.Size = a.URL, a.Size
			case "SHA256SUMS":
				nextSums = a.URL
			case "SHA256SUMS.minisig":
				nextSignature = a.URL
			}
		}
		// a release still being published, or with nothing for this kind
		if next.url == "" || nextSums == "" || nextSignature == "" {
			continue
		}
		newest, found, sums, signature = v, next, nextSums, nextSignature
	}
	if found == nil {
		return nil, nil
	}
	if len(found.Notes) > maxNotes {
		found.Notes = strings.ToValidUTF8(found.Notes[:maxNotes], "")
	}
	if found.Size <= 0 || found.Size > MaxFile {
		return nil, fmt.Errorf("%s: %d bytes", found.File, found.Size)
	}
	listed, err := c.get(ctx, sums, maxSums)
	if err != nil {
		return nil, err
	}
	signed, err := c.get(ctx, signature, maxSums)
	if err != nil {
		return nil, err
	}
	if found.SHA256, err = c.check(listed, string(signed), found); err != nil {
		return nil, err
	}
	return found, nil
}

// check is the hash of the release's file in its signed list.
func (c *Checker) check(sums []byte, signature string, r *Release) (string, error) {
	keys := c.Keys
	if keys == nil {
		var err error
		if keys, err = TrustedKeys(); err != nil {
			return "", err
		}
	}
	sum := blake2b.Sum512(sums)
	trusted, held := "", false
	for _, key := range keys {
		comment, err := minisign.VerifyPrehashedSum(key, signature, sum)
		if err == nil {
			trusted, held = comment, true
			break
		}
	}
	if !held {
		return "", ErrSignature
	}
	// another release's list in its place: an older one signed as well
	if trusted != "niko-desktop v"+r.Version {
		return "", fmt.Errorf("%w: signed for %q, not for v%s", ErrSignature, trusted, r.Version)
	}
	for line := range strings.Lines(string(sums)) {
		if m := sumLine.FindStringSubmatch(strings.TrimRight(line, "\r\n")); m != nil && m[2] == r.File {
			return m[1], nil
		}
	}
	return "", fmt.Errorf("%w: its list has no %s", ErrSignature, r.File)
}

// Fetch writes the release's file to out and tells progress of what has come; an error where it is not the one of the
// signed list: what was written is then to be thrown away.
func (c *Checker) Fetch(ctx context.Context, r *Release, out io.Writer, progress func(done int64)) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := time.AfterFunc(idleTimeout, func() { cancel(errors.New("nothing came for 2 minutes")) })
	defer idle.Stop()
	body, _, err := c.open(ctx, r.url)
	if err != nil {
		return stopped(ctx, err)
	}
	defer body.Close()
	hash := sha256.New()
	buffer := make([]byte, 128<<10)
	var done int64
	for {
		n, err := body.Read(buffer)
		if n > 0 {
			idle.Reset(idleTimeout)
			if done += int64(n); done > r.Size {
				return fmt.Errorf("%w: %s is longer than told", ErrSignature, r.File)
			}
			hash.Write(buffer[:n])
			if _, err := out.Write(buffer[:n]); err != nil {
				return fmt.Errorf("%w: %w", ErrWrite, err)
			}
			if progress != nil {
				progress(done)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return stopped(ctx, err)
		}
	}
	if hex.EncodeToString(hash.Sum(nil)) != r.SHA256 {
		return fmt.Errorf("%w: %s is not the one of its list", ErrSignature, r.File)
	}
	return nil
}

func stopped(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return err
}
