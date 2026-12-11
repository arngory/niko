package nikoservice

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"libcore/exitlookup"
	"libcore/nikopb"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/include"
	"github.com/sagernet/sing-box/option"
	"google.golang.org/grpc/codes"
)

// The connection test goes through the running core and is timed; without a core it is refused, as Ping is.
func TestTestConnection(t *testing.T) {
	var requests atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()
	core := startCore(t)
	s := &server{core: func() (context.Context, func()) { return core, func() {} }, testLink: target.URL}
	reply, err := serve(t, s).TestConnection(context.Background(), &nikopb.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	// the app's URL test: two requests on one connection, the second one timed
	if requests.Load() != 2 {
		t.Fatalf("%d requests to the test URL, %+v", requests.Load(), reply)
	}

	// a test URL that does not answer: UNAVAILABLE, with why
	target.Close()
	if _, err = serve(t, s).TestConnection(context.Background(), &nikopb.Empty{}); code(err) != codes.Unavailable {
		t.Fatalf("a closed test URL: %v", err)
	}

	// the request is the core's: through a final outbound that cannot connect, a test URL the computer reaches
	// fails
	target2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target2.Close()
	dead := startCoreDeadProxy(t)
	s = &server{core: func() (context.Context, func()) { return dead, func() {} }, testLink: target2.URL}
	if _, err = serve(t, s).TestConnection(context.Background(), &nikopb.Empty{}); code(err) != codes.Unavailable {
		t.Fatalf("through a proxy that cannot connect: %v", err)
	}

	for name, s := range map[string]*server{"no core": {core: func() (context.Context, func()) { return nil, nil }, testLink: target.URL},
		"no daemon": {testLink: target.URL}} {
		if _, err := serve(t, s).TestConnection(context.Background(), &nikopb.Empty{}); code(err) != codes.FailedPrecondition {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The exit lookup asks the service through the running core and gives its answer; an unknown service is refused
// before the core is held, a failed lookup is UNAVAILABLE, no core FAILED_PRECONDITION.
func TestExitAddressRPC(t *testing.T) {
	var asked atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		io.WriteString(w, `{"ip":"203.0.113.9","country":"NL","city":"Amsterdam"}`)
	}))
	defer service.Close()
	core := startCore(t)
	var held atomic.Int32
	s := &server{core: func() (context.Context, func()) { held.Add(1); return core, func() {} }}
	// the client given is the core's: the service's answer comes through it
	s.exitLookup = func(ctx context.Context, client *http.Client, id string) (exitlookup.Answer, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, service.URL, nil)
		if err != nil {
			return exitlookup.Answer{}, err
		}
		response, err := client.Do(request)
		if err != nil {
			return exitlookup.Answer{}, err
		}
		defer response.Body.Close()
		return exitlookup.Answer{Provider: id, IP: "203.0.113.9", CountryCode: "NL", City: "Amsterdam"}, nil
	}
	client := serve(t, s)
	reply, err := client.ExitAddress(context.Background(), &nikopb.ExitAddressRequest{Provider: "ipinfo"})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Provider != "ipinfo" || reply.Ip != "203.0.113.9" || reply.CountryCode != "NL" || reply.City != "Amsterdam" ||
		asked.Load() != 1 {
		t.Fatalf("%+v, asked %d", reply, asked.Load())
	}

	held.Store(0)
	if _, err = client.ExitAddress(context.Background(), &nikopb.ExitAddressRequest{Provider: "example"}); code(err) != codes.InvalidArgument || held.Load() != 0 {
		t.Fatalf("an unknown service: %v, the core held %d times", err, held.Load())
	}

	service.Close()
	if _, err = client.ExitAddress(context.Background(), &nikopb.ExitAddressRequest{Provider: "ipinfo"}); code(err) != codes.Unavailable {
		t.Fatalf("a service that does not answer: %v", err)
	}

	// through a final outbound that cannot connect the service the computer reaches is not reached
	alive := httptest.NewServer(service.Config.Handler)
	defer alive.Close()
	dead := startCoreDeadProxy(t)
	s = &server{core: func() (context.Context, func()) { return dead, func() {} }}
	s.exitLookup = func(ctx context.Context, client *http.Client, id string) (exitlookup.Answer, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, alive.URL, nil)
		if err != nil {
			return exitlookup.Answer{}, err
		}
		response, err := client.Do(request)
		if err != nil {
			return exitlookup.Answer{}, err
		}
		response.Body.Close()
		return exitlookup.Answer{Provider: id, IP: "203.0.113.9"}, nil
	}
	before := asked.Load()
	if _, err = serve(t, s).ExitAddress(context.Background(), &nikopb.ExitAddressRequest{Provider: "ipinfo"}); code(err) != codes.Unavailable ||
		asked.Load() != before {
		t.Fatalf("through a proxy that cannot connect: %v, asked %d", err, asked.Load()-before)
	}

	none := &server{core: func() (context.Context, func()) { return nil, nil }}
	if _, err = serve(t, none).ExitAddress(context.Background(), &nikopb.ExitAddressRequest{Provider: "ipinfo"}); code(err) != codes.FailedPrecondition {
		t.Fatalf("no core: %v", err)
	}
}

// startCoreDeadProxy is a core whose final outbound is a SOCKS proxy at a port nobody listens on: whatever goes
// through it fails, while the computer itself reaches the same address.
func startCoreDeadProxy(t *testing.T) context.Context {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	ctx, cancel := context.WithCancel(include.Context(context.Background()))
	t.Cleanup(cancel)
	var options option.Options
	config := fmt.Sprintf(`{"log": {"level": "error"},
		"outbounds": [{"type": "socks", "tag": "proxy", "server": "127.0.0.1", "server_port": %d}],
		"route": {"final": "proxy"}}`, port)
	if err = options.UnmarshalJSONContext(ctx, []byte(config)); err != nil {
		t.Fatal(err)
	}
	instance, err := box.New(box.Options{Context: ctx, Options: options})
	if err != nil {
		t.Fatal(err)
	}
	if err = instance.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { instance.Close() })
	return ctx
}
