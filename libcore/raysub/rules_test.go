package raysub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// the lists as a node holds them (rules-v1 §4.3): served as /app/v1's files are, Range and If-Range by the ETag,
// the file's sha256 in quotes; what the node saw of each request is kept
type rulesNode struct {
	files map[string][]byte
	// in place of the node's own answer, when set
	answer func(w http.ResponseWriter, r *http.Request)

	mu       sync.Mutex
	requests []*http.Request
}

const (
	rulesManifest = "/rules/v1/m/1042.json"
	rulesMax      = 1 << 20
)

func etagOf(content []byte) string {
	sum := sha256.Sum256(content)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func (f *rulesNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.requests = append(f.requests, r)
	answer := f.answer
	f.mu.Unlock()
	if answer != nil {
		answer(w, r)
		return
	}
	f.serve(w, r)
}

// serve: the answer of a node that keeps to the specification
func (f *rulesNode) serve(w http.ResponseWriter, r *http.Request) {
	content, held := f.files[r.URL.Path]
	if !held {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("ETag", etagOf(content))
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(content))
}

func (f *rulesNode) answers(answer func(w http.ResponseWriter, r *http.Request)) {
	f.mu.Lock()
	f.answer, f.requests = answer, nil
	f.mu.Unlock()
}

func (f *rulesNode) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

// header: a header of the node's i-th request, of the last one for -1
func (f *rulesNode) header(i int, name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i < 0 {
		i += len(f.requests)
	}
	return f.requests[i].Header.Get(name)
}

func newRulesNode(t *testing.T, files map[string][]byte) (*node, *rulesNode, string) {
	return newRulesNodeOver(t, files, false)
}

func newRulesNodeOver(t *testing.T, files map[string][]byte, h2 bool) (*node, *rulesNode, string) {
	n := newNode(t, func(n *node) { n.server.EnableHTTP2 = h2 })
	f := &rulesNode{files: files}
	n.rules = f
	return n, f, filepath.Join(t.TempDir(), "file")
}

// beside: the files in out's directory, out itself aside: the parts a transfer left
func beside(t *testing.T, out string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(out))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if entry.Name() != filepath.Base(out) {
			names = append(names, entry.Name())
		}
	}
	return names
}

// nothing: no file at out, no part beside it
func nothing(t *testing.T, out string) {
	t.Helper()
	if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a file at out: %v", err)
	}
	if left := beside(t, out); len(left) != 0 {
		t.Fatalf("left beside out: %v", left)
	}
}

// whenKept: a context that ends when a part of out holds size bytes: what a node that stalls sent has come. Each part
// is looked at by its own name (Stat): a directory listing shows an open file's size late or never on Windows.
func whenKept(out string, size int64) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	go func() {
		defer cancel()
		for ctx.Err() == nil {
			parts, _ := filepath.Glob(out + ".*.part")
			for _, part := range parts {
				if info, err := os.Stat(part); err == nil && info.Size() == size {
					return
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	return ctx, cancel
}

// partName: where a transfer to out of the file etag names keeps what came
func partName(out, etag string) string {
	sum := sha256.Sum256([]byte(etag))
	return out + "." + hex.EncodeToString(sum[:8]) + ".part"
}

// cut: the length of the whole, the first n bytes of it, and the connection ends there (as a node ends a download)
func cut(w http.ResponseWriter, content []byte, n int) {
	w.Header().Set("ETag", etagOf(content))
	w.Header().Set("Content-Length", strconv.Itoa(len(content)))
	w.WriteHeader(http.StatusOK)
	w.Write(content[:n])
	panic(http.ErrAbortHandler)
}

// stall: the length of the whole, the first n bytes of it, and then nothing while the client waits
func stall(w http.ResponseWriter, r *http.Request, content []byte, n int) {
	w.Header().Set("ETag", etagOf(content))
	w.Header().Set("Content-Length", strconv.Itoa(len(content)))
	w.WriteHeader(http.StatusOK)
	w.Write(content[:n])
	w.(http.Flusher).Flush()
	select {
	case <-r.Context().Done():
	case <-time.After(30 * time.Second):
	}
	panic(http.ErrAbortHandler)
}

func TestNekoRulesFileWhole(t *testing.T) {
	t.Parallel()
	set := randomBytes(300 << 10)
	sum := sha256.Sum256(set)
	files := map[string][]byte{
		rulesManifest: []byte(`{"v":1}`),
		"/rules/v1/m/1042.json.352369B3BF839B6E.minisig":   []byte("untrusted comment: signature\n"),
		"/rules/v1/t/1767225600.json":                      []byte(`{"v":1,"signed":1767225600}`),
		"/rules/v1/t/1767225600.json.minisig":              []byte("untrusted comment: freshness\n"),
		"/rules/v1/" + hex.EncodeToString(sum[:]) + ".srs": set,
		// a node's own set may be empty
		"/rules/v1/" + hex.EncodeToString(sha256.New().Sum(nil)) + ".txt": {},
	}
	for _, h2 := range []bool{false, true} {
		n, f, out := newRulesNodeOver(t, files, h2)
		for path, content := range files {
			for _, etag := range []string{"", etagOf(content)} {
				// what was at out before goes with the rename
				os.WriteFile(out, []byte("the file before"), 0o600)
				if _, err := RulesFile(context.Background(), n.request, path, out, etag, rulesMax); err != nil {
					t.Fatalf("%s: %v", path, err)
				}
				if got, _ := os.ReadFile(out); !bytes.Equal(got, content) {
					t.Fatalf("%s: %d bytes, want the file's %d", path, len(got), len(content))
				}
				// Windows has no mode of the user's alone: it reports 0666
				if info, _ := os.Lstat(out); runtime.GOOS != "windows" && info.Mode() != 0o600 {
					t.Fatalf("%s: mode %v, want a file of the user's alone", path, info.Mode())
				}
				if left := beside(t, out); len(left) != 0 {
					t.Fatalf("%s: left beside out: %v", path, left)
				}
			}
		}
		// the bytes as they are, the whole of them, and by the protocol asked for
		if got := f.header(-1, "Accept-Encoding"); got != "identity" {
			t.Fatalf("Accept-Encoding %q, want identity", got)
		}
		if got := f.header(-1, "Range"); got != "" {
			t.Fatalf("Range %q with nothing kept", got)
		}
		f.mu.Lock()
		if major := f.requests[0].ProtoMajor; (major == 2) != h2 {
			t.Fatalf("HTTP/%d, HTTP/2 wanted: %v", major, h2)
		}
		f.mu.Unlock()
	}
}

// The node's Date comes back as the node said it, and no Date is the zero time.
func TestNekoRulesFileDate(t *testing.T) {
	t.Parallel()
	n, f, out := newRulesNode(t, map[string][]byte{rulesManifest: []byte("{}")})
	for date, want := range map[string]time.Time{
		"Mon, 05 Jan 2026 10:00:00 GMT": time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC),
		"yesterday":                     {},
		"":                              {},
	} {
		f.answers(func(w http.ResponseWriter, r *http.Request) {
			w.Header()["Date"] = nil
			if date != "" {
				w.Header().Set("Date", date)
			}
			f.serve(w, r)
		})
		got, err := RulesFile(context.Background(), n.request, rulesManifest, out, "", rulesMax)
		if err != nil || !got.Equal(want) {
			t.Fatalf("Date %q: %v, %v", date, got, err)
		}
	}
}

// Only a path of /rules/v1/ is asked for: nothing else reaches the node.
func TestNekoRulesFilePaths(t *testing.T) {
	t.Parallel()
	n, f, out := newRulesNode(t, nil)
	n.app = f
	for _, path := range []string{
		"", "/", "/sub/v1", "/app/v1/niko/v1.38.0/SHA256SUMS", "/rules/v1", "/rules/v1/", "rules/v1/a", "/rules/v2/a",
		"/Rules/v1/a", "//node.example/rules/v1/a", "https://node.example/rules/v1/a", "/rules/v1/../sub/v1",
		"/rules/v1/m/../../sub/v1", "/rules/v1/..", "/rules/v1/a..b", "/rules/v1//a", "/rules/v1/m//a", "/rules/v1/a/",
		"/rules/v1/.", "/rules/v1/./a", "/rules/v1/m/.", "/rules/v1/a?b", "/rules/v1/a#b", "/rules/v1/a%2e%2e/b",
		"/rules/v1/a%2Fb", "/rules/v1/a b", "/rules/v1/a\\b", "/rules/v1/a:b", "/rules/v1/a@b", "/rules/v1/a;b",
		"/rules/v1/a\nb", "/rules/v1/a\x00", "/rules/v1/а", "/rules/v1/" + strings.Repeat("a", 247),
	} {
		_, err := RulesFile(context.Background(), n.request, path, out, "", rulesMax)
		if err == nil || errors.Is(err, ErrRulesNotHeld) || f.count() != 0 {
			t.Fatalf("%q asked: %v, %d requests", path, err, f.count())
		}
	}
	for _, path := range []string{
		rulesManifest, "/rules/v1/m/1042.json.352369B3BF839B6E.minisig", "/rules/v1/t/1767225600.json.minisig",
		"/rules/v1/" + strings.Repeat("0", 64) + ".srs", "/rules/v1/a_b-c.d", "/rules/v1/" + strings.Repeat("a", 246),
	} {
		if !rulesPath(path) {
			t.Fatalf("%q not a path of the lists", path)
		}
	}
	// nor is anything asked with no size, with an ETag that If-Range may not carry, or with nowhere to write
	for _, c := range []struct {
		out, etag string
		max       int64
	}{{out, "", 0}, {out, "", -1}, {out, `W/"abc"`, rulesMax}, {out, "abc", rulesMax}, {out, `"a"b"`, rulesMax},
		{out, `""`, rulesMax}, {out, "\"a\r\nX-Other: 1\"", rulesMax}, {"", "", rulesMax}} {
		if _, err := RulesFile(context.Background(), n.request, rulesManifest, c.out, c.etag, c.max); err == nil || f.count() != 0 {
			t.Fatalf("%+v asked: %v, %d requests", c, err, f.count())
		}
	}
	nothing(t, out)
}

// The node's 404 is one answer, whatever is behind it: a file it does not hold, a device it does not know.
func TestNekoRulesFileNotHeld(t *testing.T) {
	t.Parallel()
	n, f, out := newRulesNode(t, map[string][]byte{rulesManifest: []byte("{}")})
	_, err := RulesFile(context.Background(), n.request, rulesManifest+".352369B3BF839B6E.minisig", out, "", rulesMax)
	if !errors.Is(err, ErrRulesNotHeld) {
		t.Fatalf("%v, want ErrRulesNotHeld", err)
	}
	// the node answered: one request, no knock on the other carriers
	if got := f.count(); got != 1 {
		t.Fatalf("%d requests, want 1", got)
	}
	nothing(t, out)
	other := n.request
	other.SPA.DeviceKey = strings.Repeat("22", 32)
	if _, err := RulesFile(context.Background(), other, rulesManifest, out, "", rulesMax); !errors.Is(err, ErrRulesNotHeld) {
		t.Fatalf("%v, want ErrRulesNotHeld", err)
	}
	nothing(t, out)
	// a part kept of a file the node holds no more goes too
	os.WriteFile(partName(out, etagOf([]byte("gone"))), []byte("go"), 0o600)
	if _, err := RulesFile(context.Background(), n.request, "/rules/v1/gone.srs", out, etagOf([]byte("gone")), rulesMax); !errors.Is(err, ErrRulesNotHeld) {
		t.Fatalf("%v, want ErrRulesNotHeld", err)
	}
	nothing(t, out)
}

// No more than max: a length above it is refused before the body, a body with no length is read to max and dropped.
func TestNekoRulesFileTooLarge(t *testing.T) {
	t.Parallel()
	content := randomBytes(64 << 10)
	for _, h2 := range []bool{false, true} {
		n, f, out := newRulesNodeOver(t, map[string][]byte{rulesManifest: content}, h2)
		// exactly max is the file
		if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, "", int64(len(content))); err != nil {
			t.Fatal(err)
		}
		os.Remove(out)
		// a byte more, by the node's own word: refused
		_, err := RulesFile(context.Background(), n.request, rulesManifest, out, "", int64(len(content))-1)
		if !errors.Is(err, ErrRulesTooLarge) {
			t.Fatalf("%v, want ErrRulesTooLarge", err)
		}
		if got := f.count(); got != 2 {
			t.Fatalf("%d requests, want one for each", got)
		}
		nothing(t, out)
		// a length of a gigabyte and a body that never comes: refused by the length, at once
		f.answers(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(1<<30))
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-time.After(30 * time.Second):
			}
			panic(http.ErrAbortHandler)
		})
		started := time.Now()
		if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, "", rulesMax); !errors.Is(err, ErrRulesTooLarge) {
			t.Fatalf("%v, want ErrRulesTooLarge", err)
		}
		if took := time.Since(started); took > 10*time.Second || f.count() != 1 {
			t.Fatalf("%v and %d requests for a length over max", took, f.count())
		}
		nothing(t, out)
		// no length and no end: read to max, dropped
		var sent atomic.Int64
		f.answers(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			chunk := make([]byte, 16<<10)
			for r.Context().Err() == nil && sent.Load() < 64<<20 {
				if _, err := w.Write(chunk); err != nil {
					return
				}
				w.(http.Flusher).Flush()
				sent.Add(int64(len(chunk)))
			}
		})
		if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, "", 100<<10); !errors.Is(err, ErrRulesTooLarge) {
			t.Fatalf("%v, want ErrRulesTooLarge", err)
		}
		if f.count() != 1 {
			t.Fatalf("%d requests for a body over max", f.count())
		}
		nothing(t, out)
		// the rest of a file that is larger than max as a whole: refused by its Content-Range
		etag := etagOf(content)
		os.WriteFile(partName(out, etag), content[:1000], 0o600)
		f.answers(nil)
		if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, etag, 2000); !errors.Is(err, ErrRulesTooLarge) {
			t.Fatalf("%v, want ErrRulesTooLarge for the rest", err)
		}
		if got := f.header(-1, "Range"); got != "bytes=1000-" || f.count() != 1 {
			t.Fatalf("Range %q, %d requests", got, f.count())
		}
		nothing(t, out)
	}
}

// What a node sends past its Content-Length is not the file's (HTTP/1.1: HTTP/2 cannot say it at all).
func TestNekoRulesFileLongerThanLength(t *testing.T) {
	t.Parallel()
	n, f, out := newRulesNode(t, nil)
	f.answers(func(w http.ResponseWriter, r *http.Request) {
		conn, buffer, err := w.(http.Hijacker).Hijack()
		if err != nil {
			panic(err)
		}
		defer conn.Close()
		buffer.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\n0123456789and more")
		buffer.Flush()
	})
	if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, "", rulesMax); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(out); string(got) != "0123456789" {
		t.Fatalf("%d bytes, want the ten of Content-Length", len(got))
	}
	// less than Content-Length is no file: each carrier is tried, and nothing is left
	f.answers(func(w http.ResponseWriter, r *http.Request) { cut(w, []byte("0123456789"), 4) })
	os.Remove(out)
	if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, "", rulesMax); !errors.Is(err, ErrNoAnswer) {
		t.Fatalf("%v, want ErrNoAnswer", err)
	}
	if got := f.count(); got < 2 || got > 5 {
		t.Fatalf("%d tries, want the carriers' few", got)
	}
	nothing(t, out)
}

// A transfer that breaks goes on from what came, in the call and in the next one, only by the caller's ETag.
func TestNekoRulesFileResumes(t *testing.T) {
	t.Parallel()
	content := randomBytes(200 << 10)
	etag := etagOf(content)
	for _, h2 := range []bool{false, true} {
		n, f, out := newRulesNodeOver(t, map[string][]byte{rulesManifest: content}, h2)
		// cut at the half: the same call asks for the rest
		var once atomic.Bool
		f.answers(func(w http.ResponseWriter, r *http.Request) {
			if once.CompareAndSwap(false, true) {
				cut(w, content, 100<<10)
			}
			f.serve(w, r)
		})
		if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, etag, rulesMax); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(out); !bytes.Equal(got, content) {
			t.Fatalf("%d bytes, want the whole", len(got))
		}
		if f.count() != 2 || f.header(1, "Range") != "bytes=102400-" || f.header(1, "If-Range") != etag {
			t.Fatalf("%d requests, Range %q, If-Range %q", f.count(), f.header(1, "Range"), f.header(1, "If-Range"))
		}
		os.Remove(out)

		// the node stalls at the half and the caller gives up: the part stays, and never at out
		f.answers(func(w http.ResponseWriter, r *http.Request) { stall(w, r, content, 100<<10) })
		ctx, cancel := whenKept(out, 100<<10)
		_, err := RulesFile(ctx, n.request, rulesManifest, out, etag, rulesMax)
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("%v, want the context's end", err)
		}
		if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("a file at out after a part of it came: %v", err)
		}
		if left := beside(t, out); len(left) != 1 || filepath.Join(filepath.Dir(out), left[0]) != partName(out, etag) ||
			fileSize(partName(out, etag)) != 100<<10 {
			t.Fatalf("beside out: %v (%d bytes), want the part", left, fileSize(partName(out, etag)))
		}
		// the next call goes on from it
		f.answers(nil)
		if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, etag, rulesMax); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(out); !bytes.Equal(got, content) {
			t.Fatal("not the file after the rest")
		}
		if f.count() != 1 || f.header(0, "Range") != "bytes=102400-" || f.header(0, "If-Range") != etag {
			t.Fatalf("%d requests, Range %q, If-Range %q", f.count(), f.header(0, "Range"), f.header(0, "If-Range"))
		}
		if left := beside(t, out); len(left) != 0 {
			t.Fatalf("left beside out: %v", left)
		}
		os.Remove(out)

		// without an ETag nothing tells a part from another file's: none outlives the call, and none is gone on from
		f.answers(func(w http.ResponseWriter, r *http.Request) { stall(w, r, content, 100<<10) })
		ctx, cancel = whenKept(out, 100<<10)
		_, err = RulesFile(ctx, n.request, rulesManifest, out, "", rulesMax)
		cancel()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("%v, want the context's end", err)
		}
		nothing(t, out)

		// a part of another file (another ETag) is not this file's: removed, and the whole asked for
		other := partName(out, etagOf([]byte("another")))
		os.WriteFile(other, content[:5000], 0o600)
		// a file that only looks like a part of out is not touched
		bystander := out + ".backup.part"
		os.WriteFile(bystander, []byte("kept"), 0o600)
		f.answers(nil)
		if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, etag, rulesMax); err != nil {
			t.Fatal(err)
		}
		if got := f.header(0, "Range"); got != "" {
			t.Fatalf("Range %q from another file's part", got)
		}
		if left := beside(t, out); len(left) != 1 || left[0] != filepath.Base(bystander) {
			t.Fatalf("beside out: %v, want the bystander alone", left)
		}
	}
}

// A node that holds another file than the part is of sends the whole: the part is dropped for it, once.
func TestNekoRulesFileWholeForTheRest(t *testing.T) {
	t.Parallel()
	content := randomBytes(200 << 10)
	n, f, out := newRulesNode(t, map[string][]byte{rulesManifest: content})
	// the caller's ETag is of a file the node does not hold: If-Range fails, 200, and out is the node's file
	etag := etagOf([]byte("the file expected"))
	// (a part longer than that file: nothing of it may stay behind the file's end)
	os.WriteFile(partName(out, etag), randomBytes(300<<10), 0o600)
	if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, etag, rulesMax); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(out); !bytes.Equal(got, content) {
		t.Fatalf("%d bytes, want the node's file and nothing of the part", len(got))
	}
	if got := f.header(0, "Range"); got != "bytes=307200-" || f.count() != 1 {
		t.Fatalf("Range %q, %d requests", got, f.count())
	}
	os.Remove(out)
	// a part longer than the file (416): dropped, the whole
	etag = etagOf(content)
	os.WriteFile(partName(out, etag), randomBytes(300<<10), 0o600)
	if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, etag, rulesMax); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(out); !bytes.Equal(got, content) || f.count() != 3 {
		t.Fatalf("%d bytes after 416, %d requests in all", len(got), f.count())
	}
	os.Remove(out)
	// a node that answers every Range with a longer whole and cuts it: the part is dropped once, not over and over
	var sent atomic.Int64
	f.answers(func(w http.ResponseWriter, r *http.Request) { cut(w, content, int(sent.Add(20<<10))) })
	if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, etag, rulesMax); !errors.Is(err, ErrRulesAnswer) {
		t.Fatalf("%v, want ErrRulesAnswer", err)
	}
	if got := f.count(); got != 3 {
		t.Fatalf("%d requests, want the whole, the whole for the rest, and the one refused", got)
	}
	nothing(t, out)
}

// The rest of a file with another ETag is not the rest of this one: from the start once, then refused.
func TestNekoRulesFileETagChanges(t *testing.T) {
	t.Parallel()
	content := randomBytes(200 << 10)
	etag := etagOf(content)
	for _, h2 := range []bool{false, true} {
		n, f, out := newRulesNodeOver(t, map[string][]byte{rulesManifest: content}, h2)
		// rest: a 206 that is right in all but its ETag
		rest := func(w http.ResponseWriter, r *http.Request, etag string) {
			start, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.Header.Get("Range"), "bytes="), "-"))
			w.Header().Set("ETag", etag)
			w.Header().Set("Content-Range", "bytes "+strconv.Itoa(start)+"-"+strconv.Itoa(len(content)-1)+"/"+strconv.Itoa(len(content)))
			w.Header().Set("Content-Length", strconv.Itoa(len(content)-start))
			w.WriteHeader(http.StatusPartialContent)
			w.Write(bytes.Repeat([]byte{0}, len(content)-start))
		}
		f.answers(func(w http.ResponseWriter, r *http.Request) {
			switch f.count() {
			case 1:
				cut(w, content, 100<<10)
			case 2:
				rest(w, r, etagOf([]byte("another")))
			default:
				f.serve(w, r)
			}
		})
		if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, etag, rulesMax); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(out); !bytes.Equal(got, content) {
			t.Fatal("the rest of another file was kept")
		}
		if f.count() != 3 || f.header(1, "Range") != "bytes=102400-" || f.header(2, "Range") != "" {
			t.Fatalf("%d requests, Range %q then %q", f.count(), f.header(1, "Range"), f.header(2, "Range"))
		}
		os.Remove(out)
		// and again after the start over (a 206 without any ETag is as wrong): refused, nothing kept
		f.answers(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Range") == "" {
				cut(w, content, 100<<10)
			}
			rest(w, r, "")
		})
		if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, etag, rulesMax); !errors.Is(err, ErrRulesAnswer) {
			t.Fatalf("%v, want ErrRulesAnswer", err)
		}
		if got := f.count(); got != 4 {
			t.Fatalf("%d requests, want the whole and its rest twice", got)
		}
		nothing(t, out)
	}
}

// A 206 that is not the rest asked for, all of it, is refused: one request, nothing kept.
func TestNekoRulesFileWrongRange(t *testing.T) {
	t.Parallel()
	content := randomBytes(10 << 10)
	etag := etagOf(content)
	n, f, out := newRulesNode(t, nil)
	// rest: a 206 of the node's file with this Content-Range and this many bytes (-1: as many as the file has from
	// where the client asked, and no Content-Length)
	rest := func(contentRange string, length int) func(w http.ResponseWriter, r *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("ETag", etag)
			if contentRange != "" {
				w.Header().Set("Content-Range", contentRange)
			}
			body := make([]byte, max(length, 0))
			if length >= 0 {
				w.Header().Set("Content-Length", strconv.Itoa(length))
			} else {
				start, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(r.Header.Get("Range"), "bytes="), "-"))
				body = content[start:]
			}
			w.WriteHeader(http.StatusPartialContent)
			w.(http.Flusher).Flush()
			w.Write(body)
		}
	}
	for _, c := range []struct {
		name, contentRange string
		length             int
		kept               int
	}{
		{"from another byte", "bytes 2000-10239/10240", 8240, 1000},
		{"from another byte, as long as the rest", "bytes 2000-10239/10240", 9240, 1000},
		{"from another byte, of no length", "bytes 2000-10239/10240", -1, 1000},
		{"from the start", "bytes 0-10239/10240", 10240, 1000},
		{"not to the end", "bytes 1000-4999/10240", 4000, 1000},
		{"not to the end, as long as the rest", "bytes 1000-4999/10240", 9240, 1000},
		{"not to the end, of no length", "bytes 1000-4999/10240", -1, 1000},
		{"past the end", "bytes 1000-10240/10240", 9241, 1000},
		{"of no known size", "bytes 1000-10239/*", 9240, 1000},
		{"another length", "bytes 1000-10239/10240", 9000, 1000},
		{"in other units", "items 1000-10239/10240", 9240, 1000},
		{"signed", "bytes +1000-10239/10240", 9240, 1000},
		{"none", "", 9240, 1000},
		{"when nothing was kept", "bytes 0-10239/10240", 10240, 0},
	} {
		if c.kept > 0 {
			os.WriteFile(partName(out, etag), content[:c.kept], 0o600)
		}
		f.answers(rest(c.contentRange, c.length))
		if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, etag, rulesMax); !errors.Is(err, ErrRulesAnswer) {
			t.Fatalf("%s: %v, want ErrRulesAnswer", c.name, err)
		}
		if got := f.count(); got != 1 {
			t.Fatalf("%s: %d requests, want 1", c.name, got)
		}
		nothing(t, out)
	}
	// more than the rest its Content-Range names, with no Content-Length to hold the node to
	os.WriteFile(partName(out, etag), content[:1000], 0o600)
	f.answers(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Range", "bytes 1000-10239/10240")
		w.WriteHeader(http.StatusPartialContent)
		w.(http.Flusher).Flush()
		w.Write(content[1000:])
		w.Write(make([]byte, 5000))
	})
	if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, etag, rulesMax); !errors.Is(err, ErrRulesAnswer) || f.count() != 1 {
		t.Fatalf("more than the rest: %v, %d requests", err, f.count())
	}
	nothing(t, out)
	// the rest as asked is taken with no Content-Length too: its Content-Range says how much is to come
	os.WriteFile(partName(out, etag), content[:1000], 0o600)
	f.answers(rest("bytes 1000-10239/10240", -1))
	if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, etag, rulesMax); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(out); !bytes.Equal(got, content) || f.count() != 1 {
		t.Fatalf("%d bytes in %d requests, want the file in one", len(got), f.count())
	}
	if left := beside(t, out); len(left) != 0 {
		t.Fatalf("left beside out: %v", left)
	}
	for header, want := range map[string][3]int64{"bytes 5-9/10": {5, 9, 10}, "bytes 0-0/1": {0, 0, 1}} {
		if start, end, total, ok := contentRange(header); !ok || [3]int64{start, end, total} != want {
			t.Fatalf("%q read as %d-%d/%d, %v", header, start, end, total, ok)
		}
	}
	for _, header := range []string{"bytes 9-5/10", "bytes 5-10/10", "bytes -5-9/10", "bytes 5-9/", "bytes 5-9", "bytes */10",
		"bytes 5-9/10 ", "bytes  5-9/10", "bytes 5-9/99999999999999999999", "bytes 0x5-9/10"} {
		if _, _, _, ok := contentRange(header); ok {
			t.Fatalf("%q read as a range", header)
		}
	}
}

// Busy is waited for as the node says, a minute at most, three tries; a wait is never longer than the caller's time.
func TestNekoRulesFileBusy(t *testing.T) {
	t.Parallel()
	n, f, out := newRulesNode(t, map[string][]byte{rulesManifest: []byte("{}")})
	f.answers(func(w http.ResponseWriter, r *http.Request) {
		if f.count() == 1 {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "busy", http.StatusTooManyRequests)
			return
		}
		f.serve(w, r)
	})
	started := time.Now()
	if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, "", rulesMax); err != nil {
		t.Fatal(err)
	}
	if time.Since(started) < time.Second {
		t.Fatal("Retry-After not waited")
	}
	os.Remove(out)
	// always busy: three tries, then the error of its own
	f.answers(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "busy", http.StatusTooManyRequests)
	})
	if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, "", rulesMax); !errors.Is(err, ErrRulesBusy) {
		t.Fatalf("%v, want ErrRulesBusy", err)
	}
	if got := f.count(); got != appTries {
		t.Fatalf("%d tries, want %d", got, appTries)
	}
	nothing(t, out)
	// a year, and a number of seconds that is no duration at all (it was a wait below zero, and a panic): the
	// caller gives up first, and the call ends with it
	for _, wait := range []string{"31536000", "9223372037", "99999999999999999"} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		f.answers(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", wait)
			http.Error(w, "busy", http.StatusTooManyRequests)
			// the answer is read and the wait begun
			time.AfterFunc(500*time.Millisecond, cancel)
		})
		_, err := RulesFile(ctx, n.request, rulesManifest, out, "", rulesMax)
		cancel()
		if !errors.Is(err, context.Canceled) || f.count() != 1 {
			t.Fatalf("Retry-After %s: %v, %d requests", wait, err, f.count())
		}
		nothing(t, out)
	}
	// (where an int is 32 bits such a number is none, as it was)
	huge := time.Minute
	if strconv.IntSize == 32 {
		huge = 5 * time.Second
	}
	for header, want := range map[string]time.Duration{
		"1": time.Second, "60": time.Minute, "61": time.Minute, "31536000": time.Minute, "9223372037": huge,
		"99999999999999999": huge, "9223372036854775807": huge,
		// no number of seconds: the wait without one
		"": 5 * time.Second, "0": 5 * time.Second, "-5": 5 * time.Second, "soon": 5 * time.Second,
		"99999999999999999999": 5 * time.Second, "Mon, 05 Jan 2026 10:00:00 GMT": 5 * time.Second,
	} {
		if got := retryAfter(header); got != want {
			t.Fatalf("Retry-After %q waited %v, want %v", header, got, want)
		}
	}
}

// A node that sends nothing, or a byte now and then, holds the client no longer than the idle bound and the
// caller's time.
func TestNekoRulesFileStalls(t *testing.T) {
	t.Parallel()
	content := randomBytes(10 << 10)
	n, f, out := newRulesNode(t, nil)
	// headers, some of the body, and silence: each carrier's try ends at the idle bound
	f.answers(func(w http.ResponseWriter, r *http.Request) { stall(w, r, content, 1000) })
	started := time.Now()
	_, err := n.request.rulesFile(context.Background(), rulesManifest, out, "", rulesMax, 300*time.Millisecond)
	if !errors.Is(err, ErrNoAnswer) {
		t.Fatalf("%v, want ErrNoAnswer", err)
	}
	if took := time.Since(started); took > 20*time.Second || f.count() > 5 {
		t.Fatalf("%v and %d tries with a node that stalls", took, f.count())
	}
	nothing(t, out)
	// not even the headers
	f.answers(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(30 * time.Second):
		}
	})
	started = time.Now()
	if _, err = n.request.rulesFile(context.Background(), rulesManifest, out, "", rulesMax, 300*time.Millisecond); !errors.Is(err, ErrNoAnswer) {
		t.Fatalf("%v, want ErrNoAnswer", err)
	}
	if took := time.Since(started); took > 20*time.Second {
		t.Fatalf("%v with a node that says nothing", took)
	}
	nothing(t, out)
	// a byte every 20 ms never stalls: the caller is the one to end it
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	f.answers(func(w http.ResponseWriter, r *http.Request) {
		time.AfterFunc(time.Second, cancel)
		w.Header().Set("Content-Length", strconv.Itoa(len(content)))
		w.WriteHeader(http.StatusOK)
		for i := 0; r.Context().Err() == nil && i < len(content); i++ {
			w.Write(content[i : i+1])
			w.(http.Flusher).Flush()
			time.Sleep(20 * time.Millisecond)
		}
	})
	started = time.Now()
	if _, err = n.request.rulesFile(ctx, rulesManifest, out, "", rulesMax, 5*time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v, want the context's end", err)
	}
	if took := time.Since(started); took > 20*time.Second || f.count() != 1 {
		t.Fatalf("%v and %d requests with a node that drips", took, f.count())
	}
	nothing(t, out)
}

// Sizes mean bytes: an answer in an encoding is refused, not unpacked.
func TestNekoRulesFileEncoding(t *testing.T) {
	t.Parallel()
	n, f, out := newRulesNode(t, nil)
	for _, encoding := range []string{"gzip", "br", "zstd", "deflate", "identity, gzip"} {
		f.answers(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Encoding", encoding)
			// gzip's header and nothing after: what a client that unpacks would choke on
			w.Write([]byte{0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 0, 3})
		})
		if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, "", rulesMax); !errors.Is(err, ErrRulesAnswer) {
			t.Fatalf("%s: %v, want ErrRulesAnswer", encoding, err)
		}
		if got := f.count(); got != 1 || f.header(0, "Accept-Encoding") != "identity" {
			t.Fatalf("%s: %d requests, Accept-Encoding %q", encoding, got, f.header(0, "Accept-Encoding"))
		}
		nothing(t, out)
	}
	// identity said aloud is no encoding
	f.answers(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "identity")
		w.Write([]byte("{}"))
	})
	if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, "", rulesMax); err != nil {
		t.Fatal(err)
	}
}

// A redirect is an error, never another request: not to another path of the node, not to another host.
func TestNekoRulesFileRedirect(t *testing.T) {
	t.Parallel()
	n, f, out := newRulesNode(t, map[string][]byte{"/rules/v1/other": []byte("another file")})
	n.app = f
	for location, status := range map[string]int{
		"/rules/v1/other":                           http.StatusMovedPermanently,
		"/app/v1/niko/v1.38.0/SHA256SUMS":           http.StatusFound,
		"/sub/v1":                                   http.StatusTemporaryRedirect,
		"http://node.example/rules/v1/m/1042.json":  http.StatusPermanentRedirect,
		"https://node.example/rules/v1/m/1042.json": http.StatusSeeOther,
	} {
		f.answers(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != rulesManifest {
				f.serve(w, r)
				return
			}
			w.Header().Set("Location", location)
			w.WriteHeader(status)
		})
		_, err := RulesFile(context.Background(), n.request, rulesManifest, out, "", rulesMax)
		var got statusError
		if !errors.As(err, &got) || int(got) != status || f.count() != 1 {
			t.Fatalf("%d to %s: %v, %d requests", status, location, err, f.count())
		}
		nothing(t, out)
	}
	// nor is any other status a file
	for _, status := range []int{http.StatusNoContent, http.StatusNotModified, http.StatusForbidden, http.StatusInternalServerError} {
		f.answers(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) })
		_, err := RulesFile(context.Background(), n.request, rulesManifest, out, "", rulesMax)
		var got statusError
		if !errors.As(err, &got) || int(got) != status || f.count() != 1 {
			t.Fatalf("%d: %v, %d requests", status, err, f.count())
		}
		nothing(t, out)
	}
}

// The file is written where the caller said and nowhere a link leads; what cannot be written is an error before
// anything is asked.
func TestNekoRulesFileOut(t *testing.T) {
	t.Parallel()
	content := []byte(`{"v":1}`)
	etag := etagOf(content)
	n, f, out := newRulesNode(t, map[string][]byte{rulesManifest: content})
	victim := filepath.Join(t.TempDir(), "victim")
	untouched := func(what string) {
		t.Helper()
		if got, _ := os.ReadFile(victim); string(got) != "the user's own" {
			t.Fatalf("%s: the file a link leads to holds %q", what, got)
		}
	}
	os.WriteFile(victim, []byte("the user's own"), 0o600)
	// out is a link, to a file or to nothing: refused
	for _, target := range []string{victim, filepath.Join(filepath.Dir(victim), "none")} {
		if err := os.Symlink(target, out); err != nil {
			t.Skip("no symbolic links here:", err)
		}
		if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, etag, rulesMax); err == nil || f.count() != 0 {
			t.Fatalf("out a link to %s: %v, %d requests", target, err, f.count())
		}
		untouched("out a link")
		if _, err := os.Lstat(filepath.Join(filepath.Dir(victim), "none")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("a file where the link led")
		}
		os.Remove(out)
		nothing(t, out)
	}
	// out is a directory: refused
	os.Mkdir(out, 0o700)
	if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, etag, rulesMax); err == nil || f.count() != 0 {
		t.Fatalf("out a directory: %v, %d requests", err, f.count())
	}
	os.Remove(out)
	nothing(t, out)
	// a link where the part would be: not written through; the file comes to a file of its own
	for _, target := range []string{victim, filepath.Join(filepath.Dir(victim), "none")} {
		os.Symlink(target, partName(out, etag))
		if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, etag, rulesMax); err != nil {
			t.Fatal(err)
		}
		untouched("the part a link")
		if _, err := os.Lstat(filepath.Join(filepath.Dir(victim), "none")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("a file where the part's link led")
		}
		if info, _ := os.Lstat(out); !info.Mode().IsRegular() {
			t.Fatalf("out is %v", info.Mode())
		}
		if got, _ := os.ReadFile(out); !bytes.Equal(got, content) {
			t.Fatalf("out holds %q", got)
		}
		os.Remove(out)
		nothing(t, out)
	}
	// a directory where the part would be, with a file in it: an error of the file, nothing asked
	f.answers(nil)
	os.Mkdir(partName(out, etag), 0o700)
	os.WriteFile(filepath.Join(partName(out, etag), "x"), nil, 0o600)
	var local *fs.PathError
	if _, err := RulesFile(context.Background(), n.request, rulesManifest, out, etag, rulesMax); !errors.As(err, &local) || f.count() != 0 {
		t.Fatalf("the part a directory: %v, %d requests", err, f.count())
	}
	os.RemoveAll(partName(out, etag))
	// no directory to write in
	_, err := RulesFile(context.Background(), n.request, rulesManifest, filepath.Join(out, "none", "file"), "", rulesMax)
	if !errors.As(err, &local) || f.count() != 0 {
		t.Fatalf("no directory: %v, %d requests", err, f.count())
	}
	// a directory that takes no file: one under a regular file, where nothing can be created on any system (a chmod
	// stops no write on Windows, nor root's)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	closed := filepath.Join(blocker, "lists")
	_, err = RulesFile(context.Background(), n.request, rulesManifest, filepath.Join(closed, "file"), "", rulesMax)
	if !errors.As(err, &local) || f.count() != 0 {
		t.Fatalf("a directory that takes no file: %v, %d requests", err, f.count())
	}
	if left, _ := os.ReadDir(filepath.Dir(blocker)); len(left) != 1 {
		t.Fatalf("left beside the file: %v", left)
	}
	nothing(t, out)
}

// A file that cannot be written (a full disk) ends the transfer at once, with the error of the file, and the part
// goes: it is not asked for again over each carrier.
func TestNekoRulesFileNotWritten(t *testing.T) {
	t.Parallel()
	content := randomBytes(10 << 10)
	etag := etagOf(content)
	n, f, out := newRulesNode(t, map[string][]byte{rulesManifest: content})
	for _, kept := range []int{0, 1000} {
		// the part as rulesPart makes it, but open for reading alone: every write to it fails
		part, err := rulesPart(out, etag)
		if err != nil {
			t.Fatal(err)
		}
		part.Write(content[:kept])
		part.Close()
		if part, err = os.Open(part.Name()); err != nil {
			t.Fatal(err)
		}
		f.answers(nil)
		_, err = n.request.rulesTo(context.Background(), &nodeFile{path: rulesManifest, out: part.Name(), file: part, etag: etag,
			max: rulesMax, idle: appIdle, what: "raycontrol rules", notHeld: ErrRulesNotHeld, tooLarge: ErrRulesTooLarge,
			exact: true, refused: ErrRulesAnswer}, out)
		var local *fs.PathError
		if !errors.As(err, &local) || errors.Is(err, ErrNoAnswer) {
			t.Fatalf("%d kept: %v, want the file's error", kept, err)
		}
		if got := f.count(); got != 1 {
			t.Fatalf("%d kept: %d requests, want 1", kept, got)
		}
		nothing(t, out)
	}
}
