package nikoservice

import (
	"context"
	"slices"
	"strings"

	"libcore/nikoconf"
	"libcore/nikopb"
	"libcore/nikostore"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// The computer's settings (slice 13's part for a computer, done before the backups): nikostore keeps them in
// settings.json by the app's names, which are the JSON names of NikoService's Settings; Connect builds with them.

func (s *server) GetSettings(ctx context.Context, _ *nikopb.Empty) (*nikopb.Settings, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	settings, err := u.store.Settings()
	if err != nil {
		return nil, storeError(err)
	}
	return settingsProto(settings), nil
}

func (s *server) UpdateSettings(ctx context.Context, request *nikopb.SettingsUpdate) (*nikopb.Settings, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	names, err := settingNames(request.Fields)
	if err != nil {
		return nil, err
	}
	from := settingsFrom(request.Settings)
	if err = checkForwards(u.store, from, names, s.users.sharedDaemon(ctx)); err != nil {
		return nil, err
	}
	settings, err := u.store.UpdateSettings(from, names)
	if err != nil {
		return nil, storeError(err)
	}
	return settingsProto(settings), nil
}

// checkForwards refuses a change of the forwards or of the local proxy's port that would put a forward's listener
// on that port, and a change of the forwards or of the local proxy's password that would leave a forward every local
// user can reach where that is refused (nikoconf.ForwardGuard: a TCP forward beside a password where nothing keeps it
// to its owner, a UDP forward without its any-local-user beside a password or in a daemon that serves other users
// than its own). The settings are checked together here, where all are known, those that do not change as the store
// has them. (What each may be by itself the store says.) The build checks again, against every listener of the
// config and for the user who connects.
func checkForwards(store *nikostore.Store, from nikoconf.Settings, names []string, shared bool) error {
	forwards, port := slices.Contains(names, "forwards"), slices.Contains(names, "mixedPort")
	password := slices.Contains(names, "mixedPassword")
	if !forwards && !port && !password {
		return nil
	}
	// settings the store does not give (their secrets sealed elsewhere) are the store's to refuse or to set again
	now, err := store.Settings()
	if err != nil {
		return nil
	}
	if forwards {
		now.Forwards = from.Forwards
	}
	if port {
		now.MixedPort = from.MixedPort
	}
	if password {
		now.Secrets.MixedPassword = from.Secrets.MixedPassword
	}
	// a line that is no forward is the store's to refuse, by the setting's name (below)
	list, err := nikoconf.ParseForwards(now.Forwards)
	if err != nil {
		return nil
	}
	if err = nikoconf.CheckForwards(now.Forwards, now.MixedPort); err != nil {
		return status.Errorf(codes.InvalidArgument, "forwards: %v", err)
	}
	guard := nikoconf.ForwardGuard{Password: strings.TrimSpace(now.Secrets.MixedPassword) != "", Shared: shared, Owned: forwardsOwned()}
	for _, f := range list {
		if err = guard.Check(f); err != nil {
			return status.Errorf(codes.InvalidArgument, "forwards: %v", err)
		}
	}
	return nil
}

// forwardsOwned: this computer's core keeps a TCP forward to its owner; a variable for the tests.
var forwardsOwned = func() bool { return nikoconf.ForwardsOwned(connectPlatform()) }

// settingNames are the app's names of Settings' fields named as the .proto names them: their JSON names.
func settingNames(fields []string) ([]string, error) {
	descriptor := (&nikopb.Settings{}).ProtoReflect().Descriptor().Fields()
	names := make([]string, 0, len(fields))
	for _, field := range fields {
		fd := descriptor.ByName(protoreflect.Name(field))
		if fd == nil {
			return nil, status.Errorf(codes.InvalidArgument, "no setting %q", field)
		}
		names = append(names, fd.JSONName())
	}
	return names, nil
}

// settingsProto is a computer's settings as NikoService gives them.
func settingsProto(s nikoconf.Settings) *nikopb.Settings {
	return &nikopb.Settings{
		ServiceMode:             s.ServiceMode,
		SystemProxy:             s.SystemProxyOn(connectPlatform()),
		TunImplementation:       int32(s.TunImplementation),
		Mtu:                     int32(s.MTU),
		Ipv6Mode:                int32(s.IPv6Mode),
		GlobalAllowInsecure:     s.GlobalAllowInsecure,
		RemoteDns:               s.RemoteDNS,
		DirectDns:               s.DirectDNS,
		EnableFakeDns:           s.EnableFakeDNS,
		DomainStrategyForRemote: deref(s.DomainStrategyForRemote),
		DomainStrategyForDirect: deref(s.DomainStrategyForDirect),
		DomainStrategyForServer: deref(s.DomainStrategyForServer),
		DnsOptimisticCache:      s.DNSOptimisticCache,
		BypassLanInCore:         s.BypassLanInCore,
		MixedPort:               int32(s.MixedPort),
		MixedUsername:           s.MixedUsername,
		MixedPassword:           s.Secrets.MixedPassword,
		AllowAccess:             s.AllowAccess,
		TrafficSniffing:         int32(s.TrafficSniffing),
		ResolveDestination:      s.ResolveDestination,
		RefuseQuicOverStreams:   s.RefuseQuicOverStreams,
		IcmpNoLocalReply:        s.IcmpNoLocalReply,
		IcmpThroughNode:         s.IcmpThroughNode,
		LogLevel:                int32(s.LogLevel),
		ProgramsMode:            int32(s.ProgramsMode),
		Programs:                s.Programs,
		EnableDnsRouting:        s.EnableDNSRouting,
		RuleSetUpdateHours:      int32(s.RuleSetUpdateHours),
		DpiDirect:               int32(s.DpiDirect),
		DpiDirectPreset:         s.DpiDirectPreset,
		DpiDirectCustom:         s.DpiDirectCustom,
		Forwards:                s.Forwards,
	}
}

// settingsFrom are a request's values as the store takes them: an empty domain strategy is none.
func settingsFrom(p *nikopb.Settings) nikoconf.Settings {
	if p == nil {
		p = &nikopb.Settings{}
	}
	systemProxy := p.SystemProxy
	return nikoconf.Settings{
		ServiceMode:             p.ServiceMode,
		SystemProxy:             &systemProxy,
		TunImplementation:       int(p.TunImplementation),
		MTU:                     int(p.Mtu),
		IPv6Mode:                int(p.Ipv6Mode),
		GlobalAllowInsecure:     p.GlobalAllowInsecure,
		RemoteDNS:               p.RemoteDns,
		DirectDNS:               p.DirectDns,
		EnableFakeDNS:           p.EnableFakeDns,
		DomainStrategyForRemote: orNil(p.DomainStrategyForRemote),
		DomainStrategyForDirect: orNil(p.DomainStrategyForDirect),
		DomainStrategyForServer: orNil(p.DomainStrategyForServer),
		DNSOptimisticCache:      p.DnsOptimisticCache,
		BypassLanInCore:         p.BypassLanInCore,
		MixedPort:               int(p.MixedPort),
		MixedUsername:           p.MixedUsername,
		Secrets:                 nikoconf.Secrets{MixedPassword: p.MixedPassword},
		AllowAccess:             p.AllowAccess,
		TrafficSniffing:         int(p.TrafficSniffing),
		ResolveDestination:      p.ResolveDestination,
		RefuseQuicOverStreams:   p.RefuseQuicOverStreams,
		IcmpNoLocalReply:        p.IcmpNoLocalReply,
		IcmpThroughNode:         p.IcmpThroughNode,
		LogLevel:                int(p.LogLevel),
		ProgramsMode:            int(p.ProgramsMode),
		Programs:                p.Programs,
		EnableDNSRouting:        p.EnableDnsRouting,
		RuleSetUpdateHours:      int(p.RuleSetUpdateHours),
		DpiDirect:               int(p.DpiDirect),
		DpiDirectPreset:         p.DpiDirectPreset,
		DpiDirectCustom:         p.DpiDirectCustom,
		Forwards:                p.Forwards,
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func orNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
