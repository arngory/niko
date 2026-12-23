package nikoservice

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"libcore/exitlookup"
	"libcore/latency"
	"libcore/nikopb"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/common/dialer"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/service"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// exitLookupTimeout bounds an exit lookup: the app's (libcore.ExitAddress) where it gives none
const exitLookupTimeout = 10 * time.Second

// TestConnection is the app's connection test of the running core: the owner's settings' URL (the URL test's
// address where a test sets one) through the core's final outbound, timed as latency.URL times it. Owner-only and
// outside the lifecycle lock, as Ping: it holds the running core for its run (throughCore).
func (s *server) TestConnection(ctx context.Context, _ *nikopb.Empty) (*nikopb.ConnectionTest, error) {
	link := s.testLink
	if link == "" {
		u, err := s.users.user(ctx)
		if err != nil {
			return nil, err
		}
		settings, err := u.store.Settings()
		if err != nil {
			return nil, storeError(err)
		}
		link = settings.ConnectionTestURL
	}
	ms, err := s.testThroughCore(ctx, link)
	if err != nil {
		return nil, err
	}
	return &nikopb.ConnectionTest{PingMs: uint32(ms)}, nil
}

// testThroughCore times the connection test's address through the running core's final outbound, in ms.
func (s *server) testThroughCore(ctx context.Context, link string) (ms int32, err error) {
	err = s.throughCore(ctx, "connection test", func(core context.Context) error {
		client, err := coreClient(core, time.Duration(urlTestTimeout)*time.Millisecond)
		if err != nil {
			return err
		}
		ms, err = latency.URL(core, client, link, urlTestTimeout)
		if err != nil {
			return status.Error(codes.Unavailable, err.Error())
		}
		return nil
	})
	return ms, err
}

// ExitAddress asks a lookup service which address the running core's final outbound comes from (exitlookup), as the
// app's libcore.ExitAddress does, but for redirects: the app follows one from https to https, the daemon none (the
// four services answer at once; a redirect is UNAVAILABLE here). The policy and the core's hold are TestConnection's.
func (s *server) ExitAddress(ctx context.Context, request *nikopb.ExitAddressRequest) (*nikopb.ExitAddressReply, error) {
	if !exitlookup.Known(request.Provider) {
		return nil, status.Errorf(codes.InvalidArgument, "no lookup service %q", request.Provider)
	}
	lookup := s.exitLookup
	if lookup == nil {
		lookup = exitlookup.Lookup
	}
	var answer exitlookup.Answer
	err := s.throughCore(ctx, "exit lookup", func(core context.Context) error {
		client, err := coreClient(core, exitLookupTimeout)
		if err != nil {
			return err
		}
		defer client.CloseIdleConnections()
		run, cancel := context.WithTimeout(core, exitLookupTimeout)
		defer cancel()
		answer, err = lookup(run, client, request.Provider)
		if err != nil {
			return status.Error(codes.Unavailable, err.Error())
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &nikopb.ExitAddressReply{Provider: answer.Provider, Ip: answer.IP, CountryCode: answer.CountryCode,
		Country: answer.Country, City: answer.City}, nil
}

// coreClient is an HTTP client whose connections are the running core's final outbound's (boxapi.DialContext's way:
// the profile's exit, not the route rules'). A redirect is not followed: the answer is the first server's.
func coreClient(core context.Context, timeout time.Duration) (*http.Client, error) {
	manager := service.FromContext[adapter.OutboundManager](core)
	if manager == nil || manager.Default() == nil {
		return nil, status.Error(codes.FailedPrecondition, "the core has no outbounds")
	}
	detour := dialer.NewDetour(manager, manager.Default().Tag(), true)
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				return detour.DialContext(ctx, network, M.ParseSocksaddr(address))
			},
			TLSHandshakeTimeout:   timeout,
			ResponseHeaderTimeout: timeout,
			ForceAttemptHTTP2:     true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirect },
	}, nil
}

var errRedirect = errors.New("the service answered with a redirect")
