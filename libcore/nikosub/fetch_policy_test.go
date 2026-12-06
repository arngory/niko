package nikosub

import (
	"context"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"libcore/nikofmt"
)

// Where a fetch may go, on real sockets of this machine's loopback: 127.0.0.2 plays an address out there (outThere),
// 127.0.0.1 and localhost one of this computer.

var outThereAddress = netip.MustParseAddr("127.0.0.2")

func outThere(a netip.Addr) bool { return a.Unmap() == outThereAddress }

// site is an HTTP server at host (an address of the loopback) and how many requests reached it.
type site struct {
	*httptest.Server
	hits atomic.Int32
}

func (s *site) at(path string) string { return s.URL + path }

func newSite(t *testing.T, host string, secure bool, handler func(http.ResponseWriter, *http.Request)) *site {
	t.Helper()
	s := &site{}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		handler(w, r)
	}))
	listener, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Skipf("no listener at %s here: %v", host, err)
	}
	s.Listener.Close()
	s.Listener = listener
	if secure {
		s.StartTLS()
	} else {
		s.Start()
	}
	t.Cleanup(s.Close)
	return s
}

func redirectTo(address func() string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, address(), http.StatusFound) }
}

func profiles(w http.ResponseWriter, _ *http.Request) {
	_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString([]byte("socks5://192.0.2.1:1080#one"))))
}

func portOf(t *testing.T, address string) string {
	t.Helper()
	_, port, err := net.SplitHostPort(strings.TrimPrefix(strings.TrimPrefix(address, "https://"), "http://"))
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// A redirect: never from https to http; from an address out there to one of this computer never, by its address or
// by a name of it (the socket's address is what counts, not the URL's); within this computer's own, and out from
// it, followed; no address told apart (Public nil), followed as before.
func TestFetchRedirects(t *testing.T) {
	local := newSite(t, "127.0.0.1", false, profiles)
	public := newSite(t, "127.0.0.2", false, profiles)
	plain := public
	var to string
	target := func() string { return to }
	fromPublic := newSite(t, "127.0.0.2", false, redirectTo(target))
	fromLocal := newSite(t, "127.0.0.1", false, redirectTo(target))
	fromSecure := newSite(t, "127.0.0.2", true, redirectTo(target))
	secure := newSite(t, "127.0.0.2", true, profiles)
	// a chain: out there, out there again, then this computer
	var second string
	chain := newSite(t, "127.0.0.2", false, redirectTo(func() string { return second }))

	for _, c := range []struct {
		name     string
		from     *site
		to       string
		policy   bool
		want     error
		reached  *site
		original string
	}{
		{name: "https to http", from: fromSecure, to: plain.at("/s"), policy: true, want: ErrRedirectFromHTTPS, reached: plain},
		{name: "https to http, no address told apart", from: fromSecure, to: plain.at("/s"), want: ErrRedirectFromHTTPS, reached: plain},
		{name: "https to https", from: fromSecure, to: secure.at("/s"), policy: true},
		{name: "http to https", from: fromPublic, to: secure.at("/s"), policy: true},
		{name: "public to public", from: fromPublic, to: public.at("/s"), policy: true},
		{name: "public to loopback", from: fromPublic, to: local.at("/s"), policy: true, want: ErrLocalRedirect, reached: local},
		{name: "public to a name of loopback", from: fromPublic, to: "http://localhost:" + portOf(t, local.URL) + "/s",
			policy: true, want: ErrLocalRedirect, reached: local},
		{name: "public, public, loopback", from: chain, to: local.at("/s"), policy: true, want: ErrLocalRedirect, reached: local},
		{name: "loopback to loopback", from: fromLocal, to: local.at("/s"), policy: true},
		{name: "loopback to public", from: fromLocal, to: public.at("/s"), policy: true},
		{name: "public to loopback, no address told apart", from: fromPublic, to: local.at("/s")},
	} {
		t.Run(c.name, func(t *testing.T) {
			to, second = c.to, fromPublic.at("/next")
			client := &Client{AllowInsecure: true}
			if c.policy {
				client.Public = outThere
			}
			before := int32(0)
			if c.reached != nil {
				before = c.reached.hits.Load()
			}
			response, err := client.Fetch(context.Background(), &Subscription{}, c.from.at("/sub/token"))
			if c.want == nil {
				if err != nil || response == nil || response.Body == "" {
					t.Fatalf("%v %v", response, err)
				}
				return
			}
			if !errors.Is(err, c.want) {
				t.Fatalf("%v, want %v", err, c.want)
			}
			if after := c.reached.hits.Load(); after != before {
				t.Fatalf("the address refused was asked %d times", after-before)
			}
			// the error as an update tells it: without the address, whose path is the subscription's token
			if text := (&FetchError{Err: err}).Error(); strings.Contains(text, "token") {
				t.Errorf("the error names the address: %s", text)
			}
		})
	}
}

// more than net/http's ten redirects are not followed, as without a CheckRedirect of the client's own
func TestFetchRedirectLoop(t *testing.T) {
	var loop *site
	loop = newSite(t, "127.0.0.1", false, redirectTo(func() string { return loop.at("/again") }))
	_, err := (&Client{Public: outThere}).Fetch(context.Background(), &Subscription{}, loop.at("/sub"))
	if err == nil || !strings.Contains(err.Error(), "10 redirects") || loop.hits.Load() != maxRedirects {
		t.Fatalf("%v after %d requests", err, loop.hits.Load())
	}
}

// The client's Control is asked of each socket, a redirect's too, with the address the socket connects to: what it
// refuses is not connected to.
func TestFetchControl(t *testing.T) {
	local := newSite(t, "127.0.0.1", false, profiles)
	public := newSite(t, "127.0.0.2", false, profiles)
	fromPublic := newSite(t, "127.0.0.2", false, redirectTo(func() string { return "http://localhost:" + portOf(t, local.URL) + "/s" }))
	refused := errors.New("not for this caller")
	var asked []string
	var mu sync.Mutex
	client := &Client{Control: func(_, address string, _ syscall.RawConn) error {
		mu.Lock()
		asked = append(asked, address)
		mu.Unlock()
		if to, err := netip.ParseAddrPort(address); err != nil || !outThere(to.Addr()) {
			return refused
		}
		return nil
	}}
	ctx := context.Background()
	if _, err := client.Fetch(ctx, &Subscription{}, public.at("/s")); err != nil {
		t.Fatalf("an address the control takes: %v", err)
	}
	if _, err := client.Fetch(ctx, &Subscription{}, local.at("/s")); !errors.Is(err, refused) || local.hits.Load() != 0 {
		t.Fatalf("an address the control refuses: %v, %d requests", err, local.hits.Load())
	}
	mu.Lock()
	asked = nil
	mu.Unlock()
	if _, err := client.Fetch(ctx, &Subscription{}, fromPublic.at("/s")); !errors.Is(err, refused) || local.hits.Load() != 0 {
		t.Fatalf("a redirect to an address the control refuses: %v, %d requests", err, local.hits.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) < 2 || !strings.HasPrefix(asked[0], "127.0.0.2:") {
		t.Fatalf("the control was asked of %v", asked)
	}
	for _, address := range asked[1:] {
		if to, err := netip.ParseAddrPort(address); err != nil || !to.Addr().IsLoopback() || outThere(to.Addr()) {
			t.Fatalf("the redirect's socket: %v", asked)
		}
	}
}

// The addresses a provider names are followed as a redirect is: a subscription out there moved (new-url) to an
// address of this computer is not fetched there and stays where it was; its spare address of this computer is not
// tried; a subscription of this computer's own may move within it. On https: one on http does not move at all
// (arngory/niko#251).
func TestRunProviderNamedAddresses(t *testing.T) {
	local := newSite(t, "127.0.0.1", true, profiles)
	var move string
	moving := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("new-url", move)
		profiles(w, r)
	}
	public := newSite(t, "127.0.0.2", true, moving)
	own := newSite(t, "127.0.0.1", true, moving)
	down := newSite(t, "127.0.0.2", true, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	options := Options{Client: &Client{Public: outThere, AllowInsecure: true}, Settings: nikofmt.DefaultSettings}
	ctx := context.Background()

	move = local.at("/moved")
	update, err := Run(ctx, "group", NewSubscription(public.at("/sub")), nil, options)
	if err != nil || update.Moved || update.Subscription.Link != public.at("/sub") || local.hits.Load() != 0 {
		t.Fatalf("a move from out there to this computer: %+v %v, %d requests", update, err, local.hits.Load())
	}
	sub := NewSubscription(down.at("/sub"))
	sub.FallbackLink = local.at("/spare")
	if _, err = Run(ctx, "group", sub, nil, options); err == nil || !strings.Contains(err.Error(), "502") || local.hits.Load() != 0 {
		t.Fatalf("a spare address of this computer: %v, %d requests", err, local.hits.Load())
	}
	update, err = Run(ctx, "group", NewSubscription(own.at("/sub")), nil, options)
	if err != nil || !update.Moved || update.Subscription.Link != local.at("/moved") || local.hits.Load() != 1 {
		t.Fatalf("a move within this computer: %+v %v, %d requests", update, err, local.hits.Load())
	}
}

// named is a client's dial of a name of several addresses, each tried in turn with the client's own dialer as the
// system's lookup would have it; other addresses as they are.
func named(names map[string][]string) func(*net.Dialer) func(context.Context, string, string) (net.Conn, error) {
	return func(dialer *net.Dialer) func(context.Context, string, string) (net.Conn, error) {
		return func(ctx context.Context, network, address string) (conn net.Conn, err error) {
			host, _, _ := net.SplitHostPort(address)
			addresses, ok := names[host]
			if !ok {
				return dialer.DialContext(ctx, network, address)
			}
			for _, to := range addresses {
				if conn, err = dialer.DialContext(ctx, network, to); err == nil {
					return conn, nil
				}
			}
			return nil, err
		}
	}
}

// The review of the audit's fix: where a subscription's own address is, the connection that carried its request
// tells, not a socket that was tried. A name out there with one more address, a dead one of this computer's
// networks, is out there still: its redirect into this computer is not followed (the socket tried first had made
// the subscription "local", and the redirect went through). A name answered from this computer is local, whatever
// else it names. With no connection at all the subscription is where each socket tried went: one of this computer
// that is down has its spare address there, one with an address out there has not.
func TestFetchOriginIsTheConnection(t *testing.T) {
	local := newSite(t, "127.0.0.1", false, profiles)
	toLocal := redirectTo(func() string { return local.at("/s") })
	public := newSite(t, "127.0.0.2", false, toLocal)
	own := newSite(t, "127.0.0.1", false, toLocal)
	// no listener: the first port of the loopback
	const deadLocal, deadPublic = "127.0.0.1:1", "127.0.0.2:1"
	at := func(s *site) string { return strings.TrimPrefix(s.URL, "http://") }
	client := &Client{Public: outThere, dial: named(map[string][]string{
		"both.example":      {deadLocal, at(public)},
		"answered.example":  {deadPublic, at(own)},
		"down.example":      {deadLocal},
		"down-both.example": {deadLocal, deadPublic},
	})}
	ctx := context.Background()

	if _, err := client.Fetch(ctx, &Subscription{}, "http://both.example/sub"); !errors.Is(err, ErrLocalRedirect) ||
		public.hits.Load() != 1 || local.hits.Load() != 0 {
		t.Fatalf("out there, with a dead address of this computer: %v, %d requests to it, %d to this computer",
			err, public.hits.Load(), local.hits.Load())
	}
	if response, err := client.Fetch(ctx, &Subscription{}, "http://answered.example/sub"); err != nil || response.Body == "" ||
		own.hits.Load() != 1 || local.hits.Load() != 1 {
		t.Fatalf("answered from this computer: %v, %d requests to it, %d where it leads", err, own.hits.Load(), local.hits.Load())
	}

	// no connection: the spare address of a subscription that is down
	options := Options{Client: client, Settings: nikofmt.DefaultSettings}
	sub := NewSubscription("http://down.example/sub")
	sub.FallbackLink = local.at("/spare")
	if _, err := Run(ctx, "group", sub, nil, options); err != nil || local.hits.Load() != 2 {
		t.Fatalf("the spare address of a subscription of this computer that is down: %v, %d requests", err, local.hits.Load())
	}
	sub = NewSubscription("http://down-both.example/sub")
	sub.FallbackLink = local.at("/spare")
	if _, err := Run(ctx, "group", sub, nil, options); err == nil || local.hits.Load() != 2 {
		t.Fatalf("the spare address of this computer of a subscription with an address out there: %v, %d requests", err, local.hits.Load())
	}
}

// A client whose requests go by the caller's transport has no socket to ask its Control or its Public of: a fetch
// that would go without them is refused, not made.
func TestFetchTransportTakesNoPolicy(t *testing.T) {
	local := newSite(t, "127.0.0.1", false, profiles)
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	for name, client := range map[string]*Client{
		"Control": {Transport: transport, Control: func(string, string, syscall.RawConn) error { return errors.New("never asked") }},
		"Public":  {Transport: transport, Public: outThere},
	} {
		if _, err := client.Fetch(context.Background(), &Subscription{}, local.at("/s")); !errors.Is(err, errTransportPolicy) || local.hits.Load() != 0 {
			t.Fatalf("a transport and %s: %v, %d requests", name, err, local.hits.Load())
		}
	}
	if _, err := (&Client{Transport: transport}).Fetch(context.Background(), &Subscription{}, local.at("/s")); err != nil || local.hits.Load() != 1 {
		t.Fatalf("a transport alone: %v, %d requests", err, local.hits.Load())
	}
}

// An answer other than 200: its status, its refusal headers and its body's first bytes; with StatusOnly not the
// body's.
func TestFetchStatusOnly(t *testing.T) {
	web := newSite(t, "127.0.0.1", false, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("x-hwid-limit", "true")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("the router's page"))
	})
	_, err := (&Client{}).Fetch(context.Background(), &Subscription{}, web.at("/s"))
	if err == nil || err.Error() != "HTTP 403 Forbidden [x-hwid-limit]: the router's page" {
		t.Fatalf("%v", err)
	}
	_, err = (&Client{StatusOnly: true}).Fetch(context.Background(), &Subscription{}, web.at("/s"))
	if err == nil || err.Error() != "HTTP 403 Forbidden [x-hwid-limit]" || refusalOfError(err.Error()) != LimitReached {
		t.Fatalf("with StatusOnly: %v", err)
	}
}
