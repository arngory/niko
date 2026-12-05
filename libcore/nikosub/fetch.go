package nikosub

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"libcore/nikofmt"
)

// The fetch of a subscription, as RawUpdater.request makes it through libcore's HTTP client (libcore/http.go): a GET
// with the subscription's User-Agent or the app's, at most 120 s in all and 30 s without a byte, a 200 alone taken
// (an error names the status, a panel's refusal headers and the body's first 100 bytes), the body at most 16 MiB,
// the URL's user info as basic authentication. The app's local proxy and HTTP/3 (trySocks5, tryH3Direct) are the
// phone's: the daemon's requests go out as its own.
//
// The daemon's request is root's or SYSTEM's, to an address a user or a provider wrote, so where it may go is checked
// here, on each socket (a redirect's and each address of a name alike, whatever a lookup answers the second time): a
// redirect leaves https for nothing else, and a redirect, the provider's spare address and the address it moves the
// subscription to reach an address that is not public (Client.Public) only where the subscription's own address is
// not public either: a subscription the user keeps in the user's own network may point within it, one out there may
// not point into it. Where the subscription's own address is, the connection that carried its request tells, not a
// socket that was tried: a name of an address out there and of a dead one in a private network is out there.

const (
	// MaxBody is libcore's maxContent: a body read whole into memory
	MaxBody = 16 << 20
	// FetchTimeout and IdleTimeout are the update's: a panel that answers and then goes quiet holds no update
	FetchTimeout = 120 * time.Second
	IdleTimeout  = 30 * time.Second
)

// UserAgent is the app's (ktx/Nets.kt USER_AGENT) for a Niko version: what providers know the app by, and what makes
// them answer with a ClashMeta config.
func UserAgent(version string) string {
	return "NekoBox/Android/" + version + " (Niko; Prefer ClashMeta Format)"
}

// Client fetches subscriptions.
type Client struct {
	// Transport is the HTTP transport; nil: one of its own, direct, TLS as Allow* say
	Transport http.RoundTripper
	// UserAgent is the default, where a subscription has no custom one
	UserAgent string
	// AllowInsecure is DataStore.allowInsecureOnRequest: certificates not checked
	AllowInsecure bool
	// TLS13 is appTLSVersion "1.3": restrictedTLS
	TLS13 bool
	// InstallSecret is DataStore.subscriptionHwid, the secret the device ids are of; "" sends none
	InstallSecret string
	// Timeout and Idle: zero for FetchTimeout and IdleTimeout
	Timeout, Idle time.Duration
	// Control is asked of each socket of the client's own transport before it connects (net.Dialer.Control), with the
	// address it connects to: an error refuses the connection. nil: none. Not with a Transport: its sockets are its
	// own, and a fetch that could ask nothing of them is refused
	Control func(network, address string, conn syscall.RawConn) error
	// Public: an address out there, none of this computer or its networks; nil: no address is told apart, and none
	// is refused here. Asked of each socket of the client's own transport; not with a Transport, as Control
	Public func(netip.Addr) bool
	// StatusOnly: an answer other than 200 is told by its status and refusal headers alone, without the body's first
	// bytes (the answer is not the reader's to see)
	StatusOnly bool
	// dial: a test's own way to an address with the client's dialer (a name of several addresses); nil: the dialer's
	dial func(*net.Dialer) func(ctx context.Context, network, address string) (net.Conn, error)
}

var (
	// ErrRedirectFromHTTPS: an https address redirected to one that is not https (redirectRefused is it, and names the
	// host alone)
	ErrRedirectFromHTTPS = errors.New("a redirect from https to http is not followed")
	// ErrLocalRedirect: a subscription out there pointed (a redirect, its spare address, a move) at an address of
	// this computer or its networks
	ErrLocalRedirect = errors.New("a public address pointed to a local one: not followed")
	// errTransportPolicy: a client whose requests go by a transport of the caller's, with a Control or a Public that
	// nothing would ask
	errTransportPolicy = errors.New("a client with a transport of its own takes no Control and no Public")
)

// maxRedirects is net/http's own bound, which a client with a CheckRedirect of its own keeps itself.
const maxRedirects = 10

// origin is what an update knows of its subscription's own address: local where the connection that carried its
// request went to an address that is not public; where none carried it, where each socket tried did (a subscription
// in one's own network that is down has its spare address there).
type origin struct{ local atomic.Bool }

// Response is a subscription's answer: its headers and its body as text.
type Response struct {
	Header http.Header
	Body   string
}

// header is GetHeader: the first value, "" for none, as OkHttp reads it, UTF-8 with what is not as U+FFFD (a
// provider's raw bytes reach names, the announcement and the window, where protobuf takes valid UTF-8 only).
func (r *Response) header(name string) string { return nikofmt.DecodeUTF8([]byte(r.Header.Get(name))) }

// panelRefusals are libcore's: the headers a panel refusing the device answers with, named in the error.
var panelRefusals = []string{"x-hwid-not-supported", "x-hwid-max-devices-reached", "x-hwid-limit"}

func (c *Client) transport(control func(network, address string, conn syscall.RawConn) error) http.RoundTripper {
	if c.Transport != nil {
		return c.Transport
	}
	config := &tls.Config{InsecureSkipVerify: c.AllowInsecure}
	if c.TLS13 {
		config.MinVersion = tls.VersionTLS13
	}
	dialer := &net.Dialer{Timeout: 30 * time.Second, Control: control}
	dial := dialer.DialContext
	if c.dial != nil {
		dial = c.dial(dialer)
	}
	return &http.Transport{
		Proxy:             nil,
		DialContext:       dial,
		TLSClientConfig:   config,
		DisableKeepAlives: true,
	}
}

// Fetch is RawUpdater.request: one GET of url for the subscription.
func (c *Client) Fetch(ctx context.Context, sub *Subscription, address string) (*Response, error) {
	return c.fetch(ctx, sub, address, new(origin), false)
}

// fetch is Fetch for an update that knows from of its subscription's own address; named: address is one the provider
// named (its spare address, a move), followed as a redirect is.
func (c *Client) fetch(ctx context.Context, sub *Subscription, address string, from *origin, named bool) (*Response, error) {
	if c.Transport != nil && (c.Control != nil || c.Public != nil) {
		return nil, errTransportPolicy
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
	u, err := url.Parse(address)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("a subscription's address is http or https")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	if u.User != nil {
		password, _ := u.User.Password()
		request.SetBasicAuth(u.User.Username(), password)
	}
	agent := c.UserAgent
	if !nikofmt.KtIsBlank(sub.CustomUserAgent) {
		agent = sub.CustomUserAgent
	}
	request.Header.Set("User-Agent", agent)
	if sub.SendHwid && c.InstallSecret != "" {
		// panels that limit devices (Remnawave, Marzban) identify them by these headers; the id is of the host the
		// panel first knew (hwidHost), so a move or the spare address is still the same device
		host := sub.HwidHost
		if nikofmt.KtIsBlank(host) {
			host = sub.Link
		}
		request.Header.Set("x-hwid", DeviceID(c.InstallSecret, host))
		request.Header.Set("x-device-os", deviceOS())
		request.Header.Set("x-device-model", "Niko desktop")
	}
	// each socket: where the subscription's own address was tried, then where it points
	var redirected, carried, triedLocal, triedPublic atomic.Bool
	redirected.Store(named)
	control := func(network, address string, conn syscall.RawConn) error {
		if c.Public != nil {
			to, err := netip.ParseAddrPort(address)
			public := err == nil && c.Public(to.Addr())
			switch {
			case !redirected.Load():
				if public {
					triedPublic.Store(true)
				} else {
					triedLocal.Store(true)
				}
			case !public && !from.local.Load():
				return ErrLocalRedirect
			}
		}
		if c.Control != nil {
			return c.Control(network, address, conn)
		}
		return nil
	}
	// the connection that carries the request to the subscription's own address tells where that is: a socket tried
	// and failed does not (the name's other address, a dead one in a private network)
	request = request.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(got httptrace.GotConnInfo) {
		if c.Public == nil || redirected.Load() {
			return
		}
		to, err := netip.ParseAddrPort(got.Conn.RemoteAddr().String())
		carried.Store(true)
		from.local.Store(err != nil || !c.Public(to.Addr()))
	}}))
	client := &http.Client{Transport: c.transport(control), CheckRedirect: func(next *http.Request, via []*http.Request) error {
		// the limit of ten, none away from https (ErrRedirectFromHTTPS), and the device's headers off a request that
		// leaves the first one's origin
		if err := checkRedirect(next, via); err != nil {
			return err
		}
		redirected.Store(true)
		return nil
	}}
	response, err := client.Do(request)
	if err != nil {
		// no connection to the subscription's own address: it is where each socket tried went
		if !named && !carried.Load() && triedLocal.Load() && !triedPublic.Load() {
			from.local.Store(true)
		}
		return nil, plainError(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, errors.New(c.statusError(response))
	}
	var body strings.Builder
	buffer := make([]byte, 32<<10)
	total := 0
	for {
		n, err := response.Body.Read(buffer)
		if n > 0 {
			timer.Reset(idle)
			total += n
			if total > MaxBody {
				return nil, errors.New("the answer is larger than 16 MiB")
			}
			body.Write(buffer[:n])
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return &Response{Header: response.Header, Body: nikofmt.DecodeUTF8([]byte(body.String()))}, nil
}

// statusError is libcore's errorString: the status, each refusal header set to true in brackets, the body's first
// bytes (none with StatusOnly).
func (c *Client) statusError(response *http.Response) string {
	status := "HTTP " + response.Status
	for _, name := range panelRefusals {
		if strings.EqualFold(strings.TrimSpace(response.Header.Get(name)), "true") {
			status += " [" + name + "]"
		}
	}
	if c.StatusOnly {
		return status
	}
	head, err := io.ReadAll(io.LimitReader(response.Body, 4096))
	if err != nil {
		return status
	}
	content := string(head)
	if len(content) > 100 {
		content = content[:100] + " ..."
	}
	return fmt.Sprint(status, ": ", content)
}

func deviceOS() string {
	switch runtime.GOOS {
	case "windows":
		return "Windows"
	case "darwin":
		return "macOS"
	}
	return "Linux"
}
