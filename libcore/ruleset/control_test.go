package ruleset

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing/common/json/badoption"
)

// A client's Control is asked of each socket of its own transport before it connects, a redirect's too: a socket it
// refuses reaches no server, and its error is the download's.
func TestDownloadControl(t *testing.T) {
	domains := SRS(t, option.DefaultHeadlessRule{DomainSuffix: badoption.Listable[string]{"example.org"}})
	counted := func(handler http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
		conns := new(atomic.Int32)
		server := httptest.NewUnstartedServer(handler)
		server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				conns.Add(1)
			}
		}
		server.StartTLS()
		t.Cleanup(server.Close)
		return server, conns
	}
	there, thereConns := counted(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(domains) })
	var redirects atomic.Bool
	first, firstConns := counted(func(w http.ResponseWriter, r *http.Request) {
		if redirects.Load() {
			http.Redirect(w, r, there.URL+"/there.srs", http.StatusFound)
			return
		}
		_, _ = w.Write(domains)
	})
	firstAddress, thereAddress := strings.TrimPrefix(first.URL, "https://"), strings.TrimPrefix(there.URL, "https://")
	roots := x509.NewCertPool()
	roots.AddCert(first.Certificate())
	roots.AddCert(there.Certificate())

	errRefused := errors.New("not this address")
	var mu sync.Mutex
	var asked []string
	refused := ""
	client := &Client{roots: roots, Control: func(_, address string, _ syscall.RawConn) error {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, address)
		if address == refused {
			return errRefused
		}
		return nil
	}}
	refuse := func(address string) {
		mu.Lock()
		defer mu.Unlock()
		asked, refused = nil, address
	}
	sockets := func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(asked, " ")
	}
	files := Files{Dir: filepath.Join(t.TempDir(), "rulesets")}
	item := "srs:" + first.URL + "/list.srs"
	download := func() error {
		_, err := files.Download(context.Background(), client, item)
		return err
	}

	if err := download(); err != nil || sockets() != firstAddress || firstConns.Load() != 1 {
		t.Fatalf("let through: %v, asked of %q, %d connections", err, sockets(), firstConns.Load())
	}
	refuse(firstAddress)
	err := download()
	var fetch *FetchError
	if !errors.As(err, &fetch) || !errors.Is(err, errRefused) || sockets() != firstAddress || firstConns.Load() != 1 {
		t.Fatalf("refused: %v, asked of %q, %d connections", err, sockets(), firstConns.Load())
	}
	// where a redirect leads
	redirects.Store(true)
	refuse(thereAddress)
	if err = download(); !errors.Is(err, errRefused) || sockets() != firstAddress+" "+thereAddress || thereConns.Load() != 0 {
		t.Fatalf("a redirect refused: %v, asked of %q, %d connections", err, sockets(), thereConns.Load())
	}
	refuse("")
	if err = download(); err != nil || sockets() != firstAddress+" "+thereAddress || thereConns.Load() != 1 {
		t.Fatalf("a redirect let through: %v, asked of %q, %d connections", err, sockets(), thereConns.Load())
	}
}

// StatusOnly: of an answer that is no rule-set the reader is told that alone, not its size and not what the check
// read in it; a status is told as it is.
func TestDownloadStatusOnly(t *testing.T) {
	status, answer := http.StatusOK, ""
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	defer server.Close()
	files := Files{Dir: filepath.Join(t.TempDir(), "rulesets")}
	told := func(statusOnly bool, name string) string {
		t.Helper()
		client := &Client{Transport: server.Client().Transport, StatusOnly: statusOnly}
		_, err := files.Download(context.Background(), client, "srs:"+server.URL+"/"+name)
		if err == nil {
			t.Fatalf("%s is taken for a rule-set", name)
		}
		if status == http.StatusOK && !errors.Is(err, ErrNotRuleSet) {
			t.Fatalf("%s: %v", name, err)
		}
		return err.Error()
	}
	for _, c := range []struct{ name, answer, words string }{
		{"page.srs", "<html>the words of the answer</html>", "36 bytes"},
		{"list.json", `{"version": 1, "rules": [{"words_of_the_answer": true}]}`, "words_of_the_answer"},
	} {
		answer = c.answer
		if text := told(false, c.name); !strings.Contains(text, c.words) {
			t.Errorf("%s: %q does not say %q", c.name, text, c.words)
		}
		if text := told(true, c.name); text != ErrNotRuleSet.Error() {
			t.Errorf("%s, the status only: %q", c.name, text)
		}
	}
	status, answer = http.StatusForbidden, "the words of the answer"
	for _, statusOnly := range []bool{false, true} {
		if text := told(statusOnly, "refused.srs"); text != "HTTP 403" {
			t.Errorf("a status: %q", text)
		}
	}
}
