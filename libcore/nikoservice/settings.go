package nikoservice

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"libcore/nikoconf"
	"libcore/nikopb"
	"libcore/nikostore"

	"github.com/yggdrasil-network/yggdrasil-go/src/address"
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
	guard := nikoconf.ForwardGuard{Shared: s.users.sharedDaemon(ctx), Owned: forwardsOwned(s.users, ctx)}
	settings, err := u.store.UpdateSettingsIf(from, names, func(next nikoconf.Settings) error {
		return checkForwards(next, names, guard)
	})
	if err != nil {
		return nil, storeError(err)
	}
	if slices.Contains(names, "lanInboundPorts") {
		// a port closed is closed in the running core too
		u.rules.remember(ctx)
		s.applyLANSoon(u)
	}
	if slices.Contains(names, "lanDirect") {
		s.linkDevicesSoon(u)
	}
	return settingsProto(settings), nil
}

// checkForwards refuses a change of the forwards or of the local proxy's port that would put a forward's listener
// on that port, and a change of the forwards or of the local proxy's password that would leave a forward every local
// user can reach where that is refused (nikoconf.ForwardGuard: a UDP forward, and a TCP one nothing keeps to its
// owner, without its any-local-user beside a password or in a daemon that serves other users than its own; that
// word on a TCP forward that is kept to its owner). next are the settings as the change would leave them, which the
// store gives under its lock (UpdateSettingsIf): all of them known, each already what it may be by itself, and no
// other change between this check and the write. The build checks again, against every listener of the config and
// for the user who connects.
func checkForwards(next nikoconf.Settings, names []string, guard nikoconf.ForwardGuard) error {
	if !slices.Contains(names, "forwards") && !slices.Contains(names, "mixedPort") && !slices.Contains(names, "mixedPassword") {
		return nil
	}
	list, err := nikoconf.ParseForwards(next.Forwards)
	if err == nil {
		err = nikoconf.CheckForwards(next.Forwards, next.MixedPort)
	}
	if err != nil {
		return fmt.Errorf("%w: forwards: %w", nikostore.ErrInvalid, err)
	}
	guard.Password = strings.TrimSpace(next.Secrets.MixedPassword) != ""
	for _, f := range list {
		if err = guard.Check(f); err != nil {
			return fmt.Errorf("%w: forwards: %w", nikostore.ErrInvalid, err)
		}
	}
	return nil
}

// forwardsOwned: this computer's core keeps a TCP forward to the caller: it tells whose a local connection is
// (Linux), and the daemon knows who calls, as the build will (Input.OwnerUID). A variable for the tests.
var forwardsOwned = func(u *users, ctx context.Context) bool {
	return nikoconf.ForwardsOwned(connectPlatform()) && u.ownerUID(ctx) != nil
}

// meshAddress is the address of the user's own mesh node, "" with it off (libcore's YggdrasilAddress).
func meshAddress(s nikoconf.Settings) string {
	key, err := hex.DecodeString(s.Secrets.YggdrasilKey)
	if !s.YggdrasilEnabled || err != nil || len(key) != ed25519.PrivateKeySize {
		return ""
	}
	at := address.AddrForKey(ed25519.PrivateKey(key).Public().(ed25519.PublicKey))
	if at == nil {
		return ""
	}
	return netip.AddrFrom16([16]byte(*at)).String()
}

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
		ConnectionTestUrl:       s.ConnectionTestURL,
		HonestConnect:           s.HonestConnect,
		RaycontrolAutoSwitch:    s.AutoSwitch,

		ProfileTrafficStatistics: s.ProfileTraffic,

		RaycontrolDnsttResolver:      s.DnsttResolver,
		RaycontrolMasterDnsResolvers: s.MasterDNSResolvers,
		LanInboundPorts:              s.LanInboundPorts,
		LanDirect:                    s.LanDirect,

		YggdrasilEnabled:       s.YggdrasilEnabled,
		YggdrasilPeers:         s.YggdrasilPeers,
		YggdrasilPeersViaProxy: s.YggdrasilPeersViaProxy,
		YggdrasilTlsChrome:     s.YggdrasilTLSChrome,
		YggdrasilInboundPorts:  s.YggdrasilInboundPorts,
		YggdrasilAddress:       meshAddress(s),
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
		ConnectionTestURL:       p.ConnectionTestUrl,
		HonestConnect:           p.HonestConnect,
		AutoSwitch:              p.RaycontrolAutoSwitch,
		ProfileTraffic:          p.ProfileTrafficStatistics,
		DnsttResolver:           p.RaycontrolDnsttResolver,
		MasterDNSResolvers:      p.RaycontrolMasterDnsResolvers,
		LanInboundPorts:         p.LanInboundPorts,
		LanDirect:               p.LanDirect,
		YggdrasilEnabled:        p.YggdrasilEnabled,
		YggdrasilPeers:          p.YggdrasilPeers,
		YggdrasilPeersViaProxy:  p.YggdrasilPeersViaProxy,
		YggdrasilTLSChrome:      p.YggdrasilTlsChrome,
		YggdrasilInboundPorts:   p.YggdrasilInboundPorts,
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
