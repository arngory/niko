package nikoservice

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"libcore/exitlookup"
	"libcore/nikopb"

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

	none := &server{core: func() (context.Context, func()) { return nil, nil }}
	if _, err = serve(t, none).ExitAddress(context.Background(), &nikopb.ExitAddressRequest{Provider: "ipinfo"}); code(err) != codes.FailedPrecondition {
		t.Fatalf("no core: %v", err)
	}
}
