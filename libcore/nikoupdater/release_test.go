package nikoupdater

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/crypto/blake2b"

	"libcore/minisign"
)

// releases is a GitHub of a test's: its list, and each file by its path.
type releases struct {
	t      *testing.T
	server *httptest.Server
	key    ed25519.PrivateKey
	public minisign.PublicKey
	list   []map[string]any
	files  map[string][]byte
}

func newReleases(t *testing.T) *releases {
	public, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	r := &releases{t: t, key: key, files: map[string][]byte{}}
	r.public, err = minisign.ParsePublicKey(base64.StdEncoding.EncodeToString(append(append([]byte("Ed"), id(1)...), public...)))
	if err != nil {
		t.Fatal(err)
	}
	r.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/list" {
			_ = json.NewEncoder(w).Encode(r.list)
			return
		}
		data, ok := r.files[request.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(r.server.Close)
	return r
}

func id(n uint64) []byte { return binary.LittleEndian.AppendUint64(nil, n) }

func (r *releases) checker() *Checker {
	return &Checker{Client: r.server.Client(), Keys: []minisign.PublicKey{r.public}, list: r.server.URL + "/list",
		asset: regexp.MustCompile("^" + regexp.QuoteMeta(r.server.URL))}
}

func (r *releases) sign(data []byte, trusted string) string {
	sum := blake2b.Sum512(data)
	signature := ed25519.Sign(r.key, sum[:])
	global := ed25519.Sign(r.key, append(bytes.Clone(signature), trusted...))
	encoded := base64.StdEncoding.EncodeToString
	return "untrusted comment: x\n" + encoded(append(append([]byte("ED"), id(1)...), signature...)) + "\ntrusted comment: " +
		trusted + "\n" + encoded(global) + "\n"
}

// add publishes a release with the setup, signed as release.yml signs; change may spoil it.
func (r *releases) add(tag string, prerelease bool, change func(files map[string][]byte)) {
	name := WindowsSetup.file(tag[1:])
	setup := []byte("the setup of " + tag)
	sum := sha256.Sum256(setup)
	sums := []byte(hex.EncodeToString(sum[:]) + "  " + name + "\n" + strings.Repeat("0", 64) + "  other\n")
	files := map[string][]byte{name: setup, "SHA256SUMS": sums, "SHA256SUMS.minisig": []byte(r.sign(sums, "niko-desktop "+tag))}
	if change != nil {
		change(files)
	}
	var assets []map[string]any
	for file, data := range files {
		path := "/" + tag + "/" + file
		r.files[path] = data
		assets = append(assets, map[string]any{"name": file, "size": len(data), "browser_download_url": r.server.URL + path})
	}
	r.list = append(r.list, map[string]any{"tag_name": tag, "prerelease": prerelease, "body": "notes of " + tag,
		"html_url": "https://example.org/" + tag, "assets": assets})
}

func TestLatest(t *testing.T) {
	r := newReleases(t)
	ctx := context.Background()
	if found, err := r.checker().Latest(ctx, WindowsSetup, "0.1.0"); found != nil || err != nil {
		t.Fatal("no release at all", found, err)
	}
	r.add("v0.1.0", true, nil)
	r.add("v0.10.0", true, nil)
	r.add("v0.9.0", true, nil)
	r.add("v0.11.0-rc1", true, nil)
	// being published: its list is not there yet
	r.add("v0.12.0", true, func(files map[string][]byte) { delete(files, "SHA256SUMS.minisig") })
	found, err := r.checker().Latest(ctx, WindowsSetup, "0.1.0")
	if err != nil || found == nil || found.Version != "0.10.0" || found.File != "Niko-0.10.0-x64-setup.exe" || found.Notes != "notes of v0.10.0" {
		t.Fatal(found, err)
	}
	var file bytes.Buffer
	var told int64
	if err = r.checker().Fetch(ctx, found, &file, func(done int64) { told = done }); err != nil || file.String() != "the setup of v0.10.0" || told != found.Size {
		t.Fatal(file.String(), told, err)
	}
	for _, installed := range []string{"0.10.0", "0.13.0", "1.0.0"} {
		if found, err = r.checker().Latest(ctx, WindowsSetup, installed); found != nil || err != nil {
			t.Fatal(installed, found, err)
		}
	}
	if found, err = r.checker().Latest(ctx, Debian, "0.1.0"); found != nil || err != nil {
		t.Fatal("a release with nothing for this kind", found, err)
	}
	if _, err = r.checker().Latest(ctx, WindowsSetup, "dev"); err == nil {
		t.Fatal("a build of no release")
	}
	// from 1.0 on, no pre-release; before it, 1.0 itself
	r.add("v1.0.0", false, nil)
	r.add("v1.1.0", true, nil)
	if found, err = r.checker().Latest(ctx, WindowsSetup, "1.0.0"); found != nil || err != nil {
		t.Fatal(found, err)
	}
	if found, err = r.checker().Latest(ctx, WindowsSetup, "0.10.0"); err != nil || found == nil || found.Version != "1.0.0" {
		t.Fatal("not a pre-release over 1.0 for a window before it", found, err)
	}
	limited := &Checker{Client: http.DefaultClient, list: "http://" + refusing(t)}
	if _, err = limited.Latest(ctx, WindowsSetup, "0.1.0"); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
}

// refusing is a server that takes no more questions, as GitHub past its limit.
func refusing(t *testing.T) string {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	t.Cleanup(server.Close)
	return server.Listener.Addr().String()
}

// Each way a release is not the owner's: refused, and no older one taken in its place.
func TestLatestRefuses(t *testing.T) {
	for name, change := range map[string]func(r *releases, files map[string][]byte){
		"another key": func(r *releases, files map[string][]byte) {
			_, r.key, _ = ed25519.GenerateKey(nil)
			files["SHA256SUMS.minisig"] = []byte(r.sign(files["SHA256SUMS"], "niko-desktop v0.3.0"))
		},
		"a changed list": func(r *releases, files map[string][]byte) {
			files["SHA256SUMS"] = append(files["SHA256SUMS"], '\n')
		},
		"an older release's list": func(r *releases, files map[string][]byte) {
			files["SHA256SUMS.minisig"] = []byte(r.sign(files["SHA256SUMS"], "niko-desktop v0.2.0"))
		},
		"the app's release": func(r *releases, files map[string][]byte) {
			files["SHA256SUMS.minisig"] = []byte(r.sign(files["SHA256SUMS"], "niko v0.3.0"))
		},
		"a list without the file": func(r *releases, files map[string][]byte) {
			files["SHA256SUMS"] = []byte(strings.Repeat("0", 64) + "  other\n")
			files["SHA256SUMS.minisig"] = []byte(r.sign(files["SHA256SUMS"], "niko-desktop v0.3.0"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newReleases(t)
			r.add("v0.2.0", true, nil)
			r.add("v0.3.0", true, func(files map[string][]byte) { change(r, files) })
			if found, err := r.checker().Latest(context.Background(), WindowsSetup, "0.1.0"); !errors.Is(err, ErrSignature) || found != nil {
				t.Fatal(found, err)
			}
		})
	}
}

func TestFetchRefuses(t *testing.T) {
	r := newReleases(t)
	r.add("v0.2.0", true, nil)
	found, err := r.checker().Latest(context.Background(), WindowsSetup, "0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	path := "/v0.2.0/" + found.File
	for _, other := range []string{"the setup of v0.2.1", "the setup of v0.2.0 and more", "short"} {
		r.files[path] = []byte(other)
		if err = r.checker().Fetch(context.Background(), found, &bytes.Buffer{}, nil); !errors.Is(err, ErrSignature) {
			t.Fatal(other, err)
		}
	}
	delete(r.files, path)
	if err = r.checker().Fetch(context.Background(), found, &bytes.Buffer{}, nil); err == nil || errors.Is(err, ErrSignature) {
		t.Fatal(err)
	}
}

func TestAssetURL(t *testing.T) {
	for address, want := range map[string]bool{
		"https://github.com/arngory/niko-desktop/releases/download/v0.1.0/SHA256SUMS":     true,
		"https://github.com/other/niko-desktop/releases/download/v0.1.0/SHA256SUMS":       false,
		"http://github.com/arngory/niko-desktop/releases/download/v0.1.0/SHA256SUMS":      false,
		"https://github.com/arngory/niko-desktop/releases/download/v0.1.0/SHA256SUMS?x=1": false,
		"https://github.com.example.org/arngory/a/releases/download/v0.1.0/SHA256SUMS":    false,
	} {
		if assetURL.MatchString(address) != want {
			t.Fatal(address)
		}
	}
}
