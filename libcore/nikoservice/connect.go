package nikoservice

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"runtime"
	"slices"
	"time"

	"libcore/nikoconf"
	"libcore/nikofmt"
	"libcore/nikopb"
	"libcore/nikostore"
	"libcore/ruleset"

	"github.com/sagernet/sing-box/experimental/boxdd"
	"github.com/sagernet/sing-box/log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Connect (BG-01, D-MAIN-04): the config of a stored profile built here as the app builds it (nikoconf.Build), for
// this computer with its settings (settings.go) and in the mode asked, else theirs (D-NAV-02), and the core started
// with it by the daemon (boxdd's Host.StartService), as DesktopService.StartService starts a config the window gives:
// the same owner's check, the config kept for the daemon's next start. The call itself is Connect of connected.go:
// what runs after a failure.

// guard, where given, is asked last before the daemon is (startCore): its error ends the Connect (connected.go, a stop that came
// while the profile that ran was brought back).
func (s *server) connect(ctx context.Context, request *nikopb.ConnectRequest, guard func() error) (*nikopb.Empty, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	settings, err := u.store.Settings()
	if err != nil {
		return nil, storeError(err)
	}
	if request.Mode != nil {
		switch *request.Mode {
		case nikopb.ConnectRequest_PROXY:
			settings.ServiceMode = nikoconf.ModeProxy
		case nikopb.ConnectRequest_VPN:
			settings.ServiceMode = nikoconf.ModeVPN
		default:
			return nil, status.Errorf(codes.InvalidArgument, "no mode %d", *request.Mode)
		}
	}
	if s.private && settings.ServiceMode == nikoconf.ModeVPN {
		return nil, status.Error(codes.FailedPrecondition, errPrivateVPN)
	}
	// read before the profile: a row changed in between is taken for changed since, never for the one that runs
	node, key := rowOf(u.store, request.ProfileId)
	links, allLinks := linksSum(node, key), linksSum(node, "")
	lan := lanHeld(u.store, nodesOf(u), s.clock().Unix(), settings.LanInboundPorts)
	in, err := connectInput(u.store, request.ProfileId, connectSettings(settings), false)
	if err != nil {
		return nil, err
	}
	auto := ownGroup(in).AutoSelect && nikoconf.Selectable(in.Profiles[0].Bean)
	if auto {
		links = allLinks
	}
	// the rule-sets as this build takes them: the pending version of a set it has in no DNS rule replaces the file
	// once its core runs (ruleset.Files)
	taken := &ruleset.Taken{Files: ruleset.Files{Dir: ruleSetsDir(u.store)}}
	in.RuleSets = taken
	// the nodes' key references in the user's own space: the config names them so, deviceKeys hands them so
	for i := range in.Nodes {
		in.Nodes[i].KeySpace = u.keySpace
	}
	// a TCP forward is the caller's alone where the core tells a local connection's user, and a UDP one says that
	// it is everyone's where the daemon is not the caller's own (nikoconf's forward.go)
	in.OwnerUID = s.users.ownerUID(ctx)
	in.SharedDaemon = !s.private && s.users.sharedDaemon(ctx)
	in.NoLoopback6 = noLoopback6(in.Settings)
	in.NoTUN6 = in.Settings.ServiceMode == nikoconf.ModeVPN && !tunTakes6()
	if in.NoTUN6 && (lan != "" || in.Settings.YggdrasilEnabled) {
		s.sayOf(u, log.LevelWarn, "the system has IPv6 turned off: programs reach the mesh's addresses through the local proxy alone")
	}
	// what the profile's node enforces, above the user's rules (noderules.go)
	var held heldRules
	begun := false
	defer func() {
		if !begun {
			s.dropHeld(u, held.slot)
		}
	}()
	if in.Enforce, held, err = s.holdRules(u, in.Profile, in.Profiles[0].Group, in.Nodes); err != nil {
		return nil, err
	}
	held.links, held.auto = links, auto
	held.lan = lan
	// the computer's own resolvers, for a DNS tunnel whose link leaves them to the client
	s.inputResolvers(&in)
	result, err := nikoconf.Build(in)
	if errors.Is(err, nikoconf.ErrNeedsPlugin) {
		return nil, status.Error(codes.Unimplemented, err.Error())
	}
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "the profile's config: "+err.Error())
	}
	if in.Settings.HonestConnect {
		off := string(result.HonestOff)
		held.honest = &off
	}
	if s.start == nil {
		return nil, status.Error(codes.Unimplemented, "no daemon to start the core")
	}
	if auto {
		// a member the core does not take would keep the whole group from starting, the profile that runs stopped for it
		if unfit := s.unfitMembers(ctx, u, in, result); len(unfit) > 0 {
			in.Profiles = slices.DeleteFunc(in.Profiles, func(p nikoconf.Profile) bool { return unfit[p.ID] })
			taken = &ruleset.Taken{Files: ruleset.Files{Dir: ruleSetsDir(u.store)}}
			in.RuleSets = taken
			if result, err = nikoconf.Build(in); err != nil {
				return nil, status.Error(codes.InvalidArgument, "the profile's config: "+err.Error())
			}
		}
	}
	// the nodes' device keys into the core by their references, which the config names: the owner's alone, so
	// nothing of a caller the start below refuses; one it makes the owner gets them as its core is built (keys.go)
	s.deviceKeys(u, in.Nodes)
	// with the slipstream clients its tunnels dial through, where the config has any (slipstream.go)
	if err = s.startCore(ctx, u, in.Nodes, result, guard); err != nil {
		// a forward's port that another program holds, said as that
		return nil, forwardTaken(err, in.Settings.Forwards)
	}
	held.lanTags, held.proxy = result.LANTags, result.SystemProxy
	begun, u.rules.held = true, held
	u.rules.remember(ctx)
	s.rulesConnected(u, held)
	// the core runs the user's config with the references of its space now: the restored config's, of none, may go
	s.dropRestoredRefs(u)
	// the core before is closed, and this one has each set whose pending version the build took in no DNS rule
	if promoted := taken.Promote(); len(promoted) > 0 {
		u.feed.publish(&nikopb.Change{Kind: nikopb.Change_RULE_SETS})
	}
	// the enabled rules' lists missing or stale fetched now, through the core just started (the config left out those
	// not here: the core takes them when it starts again)
	s.updateRuleSetsSoon(u, time.Now())
	// and the resolver lists, a day after the last check at the soonest, through that core too
	s.checkResolverListsSoon(u)
	// and the user's other devices looked for in a trusted home network
	if len(held.lanTags) > 0 || s.linkActive(u) {
		s.linkDevicesSoon(u)
	}
	return &nikopb.Empty{}, nil
}

// systemProxy is the build's system proxy as the daemon sets it for its owner (the fork's Host.StartService): the
// local proxy of proxy mode, for the user who connected, not for SYSTEM or root the service runs as.
func systemProxy(p *nikoconf.SystemProxy) *boxdd.SystemProxy {
	if p == nil {
		return nil
	}
	proxy := &boxdd.SystemProxy{Server: p.Server, Port: uint16(p.Port)}
	if runtime.GOOS == "windows" {
		// the computer itself, and names without a dot, which the home network's router or Windows itself knows and
		// no resolver of the core's. Addresses of a home network are left to the core: they may be a node's network
		proxy.BypassDomain = []string{"localhost", "127.*", "[::1]", "<local>"}
	}
	return proxy
}

// errPrivateVPN: a daemon without a service has only its user's rights.
const errPrivateVPN = "VPN mode needs Niko's service: this daemon runs without one, in proxy mode alone"

// unfitMembers are the profiles of a group's choice the core does not take (a cipher it has not, a key that is none):
// asked of the core itself, a core made of the config and never started. Only where it does not take the whole, and takes
// the profile that was asked for: else the fault is not a member's, and the start says it. A profile a rule or a hop
// names is no mere member (connectInput).
func (s *server) unfitMembers(ctx context.Context, u *user, in nikoconf.Input, built nikoconf.Result) map[int64]bool {
	// only for one the daemon's start would take, and in their own directory (mayStartCore): the start says why else
	id, err := s.users.caller(ctx)
	if err != nil || s.mayRunClients(id) != nil || s.inOwnDirectory != nil && !s.inOwnDirectory(id) {
		return nil
	}
	s.deviceKeys(u, in.Nodes)
	if s.coreTakes(ctx, built) == nil {
		return nil
	}
	takes := func(id int64, p nikoconf.Profile) error {
		one := in
		one.Profile, one.Profiles, one.Rules, one.Enforce, one.ForTest = id, chainProfiles(in.Profiles, p), nil, nil, true
		one.RuleSets = ruleset.Files{Dir: ruleSetsDir(u.store)}
		result, err := nikoconf.Build(one)
		if err != nil {
			return err
		}
		return s.coreTakes(ctx, result)
	}
	if takes(in.Profile, in.Profiles[0]) != nil {
		return nil
	}
	named := map[int64]bool{in.Profile: true}
	for _, g := range in.Groups {
		named[g.FrontProxy], named[g.LandingProxy] = true, true
	}
	for _, r := range in.Rules {
		if r.Enabled {
			named[r.Outbound] = true
		}
	}
	// a hop taken out would leave its chain shorter, not away: one of a chain that stays, stays; a mere member's chain
	// goes with it, as the core does not take that either
	for _, p := range in.Profiles {
		if named[p.ID] {
			for _, hop := range chainProfiles(in.Profiles, p) {
				named[hop.ID] = true
			}
		}
	}
	unfit := map[int64]bool{}
	for _, p := range in.Profiles {
		if named[p.ID] || p.Group != in.Profiles[0].Group {
			continue
		}
		err := takes(p.ID, p)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			unfit[p.ID] = true
			s.sayOf(u, log.LevelWarn, "group: "+errorText(nikofmt.DisplayName(p.Bean)+" is not among its choice: "+err.Error()))
		}
	}
	return unfit
}

// ownGroup is the group of the profile that is connected: the input has those of the rules' profiles too, in the store's
// order. The zero Group where the store has none for it.
func ownGroup(in nikoconf.Input) nikoconf.Group {
	for _, g := range in.Groups {
		if g.ID == in.Profiles[0].Group {
			return g
		}
	}
	return nikoconf.Group{}
}

// coreTakes: the core makes itself of a config; it is not started.
func (s *server) coreTakes(ctx context.Context, built nikoconf.Result) error {
	if s.takesConfig != nil {
		return s.takesConfig(string(built.Config))
	}
	core, end, err := s.makeCore(ctx, string(built.Config))
	if err != nil {
		return err
	}
	core.Close()
	end()
	return nil
}

// connectSettings are the build's settings of the computer's (nikostore's settings.json over nikoconf.DesktopSettings):
// in proxy mode by default the local proxy 127.0.0.1:2080 with no login and not the system's proxy, as the app's
// in proxy mode; VPN mode is the TUN of a computer's (nikoconf's desktop.go), which the core opens only with the
// daemon's privileges. The app's own login to the local proxy, which the build adds beside the user's (in VPN mode
// with a password of the user's), is a new one each time: nothing of the computer's uses it, and it is never "".
func connectSettings(settings nikoconf.Settings) nikoconf.Settings {
	settings.Secrets.LocalProxyPassword = rand.Text()
	return settings
}

// connectPlatform is the computer the config is built for: nikod is built for Windows and Linux.
func connectPlatform() string {
	if runtime.GOOS == "windows" {
		return nikoconf.PlatformWindows
	}
	return nikoconf.PlatformLinux
}

// connectInput is the build's input for a profile (0: the selected one) with these settings: the profile, its group
// and the profiles the build takes from it. alone: a test's, which takes the profile and not its group's others.
func connectInput(store *nikostore.Store, id int64, settings nikoconf.Settings, alone bool) (nikoconf.Input, error) {
	if id == 0 {
		if id = store.Selected(); id == 0 {
			return nikoconf.Input{}, status.Error(codes.FailedPrecondition, "no profile is selected")
		}
	}
	stored, err := store.Profile(id)
	if err != nil {
		return nikoconf.Input{}, storeError(err)
	}
	profile, err := buildProfile(stored)
	if err != nil {
		return nikoconf.Input{}, err
	}
	hops, err := chainHops(store, profile)
	if err != nil {
		return nikoconf.Input{}, err
	}
	in := nikoconf.Input{Profile: id, Profiles: append([]nikoconf.Profile{profile}, hops...), Settings: settings,
		Platform: connectPlatform(), Device: desktopDevice{}, Rules: store.Rules(),
		RuleSets: ruleset.Files{Dir: ruleSetsDir(store)}}
	// the raycontrol nodes, their rows by the profiles' ids; a row of one sealed elsewhere has no key to knock with
	for _, kept := range store.Nodes() {
		if !kept.Unreadable {
			in.Nodes = append(in.Nodes, *kept.Node)
		} else if slices.ContainsFunc(in.Profiles, func(p nikoconf.Profile) bool { return p.Group == kept.Node.GroupID }) {
			return nikoconf.Input{}, status.Error(codes.FailedPrecondition,
				"the profile's raycontrol node was sealed on another machine: import a new invite")
		}
	}
	// the profile's group and those of the rules' profiles, each with the profiles it goes through
	groups := map[int64]bool{profile.Group: true}
	for _, r := range in.Rules {
		if r.Enabled && r.Outbound > 0 {
			// one that is no more, or cannot be read, is the loop's below
			if p, err := store.Profile(r.Outbound); err == nil {
				groups[p.Group] = true
			}
		}
	}
	// the rows the nodes' LANs run on, whatever profile is connected (lan.go), in the groups they are of
	lanRows := map[int64]bool{}
	if !alone {
		for _, row := range lanProfiles(store, in.Nodes) {
			lanRows[row.ID], groups[row.Group] = true, true
		}
	}
	var group *nikoconf.Group
	for _, g := range store.Groups() {
		if groups[g.ID] {
			in.Groups = append(in.Groups, *buildGroup(g))
			if g.ID == profile.Group {
				group = &in.Groups[len(in.Groups)-1]
			}
		}
	}
	// a selector's or urltest's members, and the groups' front and landing hops
	var more []int64
	members := map[int64]bool{}
	if group != nil && !alone && (group.IsSelector || group.AutoSelect) {
		rows, err := store.Profiles(group.ID)
		if err != nil {
			return nikoconf.Input{}, storeError(err)
		}
		for _, row := range rows {
			more, members[row.ID] = append(more, row.ID), true
		}
	}
	for _, g := range in.Groups {
		for _, hop := range []int64{g.FrontProxy, g.LandingProxy} {
			if hop <= 0 {
				continue
			}
			// the app goes without one that is gone; here the connection is not made another way than the group says
			if _, err := store.Profile(hop); errors.Is(err, nikostore.ErrNotFound) {
				name := ""
				if g.ID != profile.Group && g.Name != nil {
					name = " «" + *g.Name + "», which a rule uses,"
				}
				return nikoconf.Input{}, status.Error(codes.FailedPrecondition,
					"the profile the group"+name+" goes through is no more: choose another in the group's settings")
			}
			more = append(more, hop)
		}
	}
	// the profiles the enabled rules send their traffic to
	for _, r := range in.Rules {
		if r.Enabled && r.Outbound > 0 {
			more = append(more, r.Outbound)
		}
	}
	// one a rule or a hop names is more than a choice: left out, its rule would be too, and its traffic go another way
	for _, named := range more[len(members):] {
		delete(members, named)
	}
	for id := range lanRows {
		more = append(more, id)
	}
	taken := map[int64]bool{}
	for _, p := range in.Profiles {
		taken[p.ID] = true
	}
	for _, other := range more {
		if other <= 0 || taken[other] {
			continue
		}
		taken[other] = true
		stored, err := store.Profile(other)
		if errors.Is(err, nikostore.ErrNotFound) || (members[other] || lanRows[other]) && errors.Is(err, nikostore.ErrRefused) {
			// a hop or a rule's profile that is no more: the app's build leaves it out (a rule's with a warning); a
			// member alone, whose secrets cannot be opened here, is not among the choice
			continue
		}
		if err != nil {
			return nikoconf.Input{}, storeError(err)
		}
		p, err := buildProfile(stored)
		if err != nil {
			return nikoconf.Input{}, err
		}
		if members[other] && !nikoconf.Selectable(p.Bean) {
			continue
		}
		hops, err := chainHops(store, p)
		if err != nil {
			// a chain with a profile gone is as one gone itself: not among the choice, a rule's left out with a warning
			continue
		}
		in.Profiles = append(in.Profiles, p)
		for _, hop := range hops {
			if !taken[hop.ID] {
				taken[hop.ID] = true
				in.Profiles = append(in.Profiles, hop)
			}
		}
	}
	return in, nil
}

// chainHops are the profiles a chain goes through, those of the chains inside it too; none for another profile. A chain
// that lacks one is refused: the app goes on without it, by a way the user did not choose.
func chainHops(store *nikostore.Store, p nikoconf.Profile) ([]nikoconf.Profile, error) {
	var hops []nikoconf.Profile
	taken := map[int64]bool{p.ID: true}
	var walk func(p nikoconf.Profile) error
	walk = func(p nikoconf.Profile) error {
		chain, ok := p.Bean.(*nikofmt.ChainBean)
		if !ok {
			return nil
		}
		lacks := func(why string) error {
			return status.Error(codes.FailedPrecondition, "the chain «"+nikofmt.DisplayName(chain)+"» "+why)
		}
		if len(chain.Proxies) == 0 {
			return lacks("has no profiles")
		}
		for _, id := range chain.Proxies {
			if taken[id] {
				return lacks("goes through a profile twice")
			}
			taken[id] = true
			stored, err := store.Profile(id)
			if errors.Is(err, nikostore.ErrNotFound) {
				return lacks("goes through a profile that is no more: choose another in it")
			}
			if err != nil {
				return storeError(err)
			}
			hop, err := buildProfile(stored)
			if err != nil {
				return err
			}
			if !nikoconf.Selectable(hop.Bean) {
				return lacks("goes through " + nikofmt.DisplayName(hop.Bean) + ", which cannot be a part of one")
			}
			hops = append(hops, hop)
			if err = walk(hop); err != nil {
				return err
			}
		}
		return nil
	}
	err := walk(p)
	return hops, err
}

// chainProfiles are a profile and those of the list its chain goes through.
func chainProfiles(list []nikoconf.Profile, p nikoconf.Profile) []nikoconf.Profile {
	out := []nikoconf.Profile{p}
	for i := 0; i < len(out); i++ {
		chain, ok := out[i].Bean.(*nikofmt.ChainBean)
		if !ok {
			continue
		}
		for _, hop := range list {
			if slices.Contains(chain.Proxies, hop.ID) && !slices.ContainsFunc(out, func(q nikoconf.Profile) bool { return q.ID == hop.ID }) {
				out = append(out, hop)
			}
		}
	}
	return out
}

// buildProfile is a stored profile as the build reads it.
func buildProfile(p nikostore.Profile) (nikoconf.Profile, error) {
	bean, err := nikofmt.DecodeBean(p.Type, p.Bean)
	if err != nil {
		return nikoconf.Profile{}, status.Error(codes.Internal, "the profile's bean: "+err.Error())
	}
	return nikoconf.Profile{ID: p.ID, Group: p.Group, Order: p.Order, Type: p.Type, Bean: bean}, nil
}

// buildGroup is a stored group as the build reads it (ProxyGroup): its profiles in their order, the choice of the best
// one where it is on, and the profiles before and after it; no selector, which the store has no setting for.
func buildGroup(g nikostore.Group) *nikoconf.Group {
	hop := func(id int64) int64 {
		if id == 0 {
			return -1
		}
		return id
	}
	group := &nikoconf.Group{ID: g.ID, UserOrder: g.Order, Ungrouped: g.Ungrouped, Type: g.Type,
		FrontProxy: hop(g.FrontProxy), LandingProxy: hop(g.LandingProxy), AutoSelect: g.AutoSelect}
	if g.Name != "" {
		group.Name = &g.Name
	}
	return group
}

// desktopDevice is what the build asks of the device (nikoconf.Device), as this computer answers it: free ports from
// the system and its clock; no app's uid, no Private DNS and no protect server, which are the phone's.
type desktopDevice struct{}

// Port is a free local port, as the app's mkPort: one the system gives, let go at once; 0 where it gives none.
func (desktopDevice) Port() int {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func (desktopDevice) UID(string) (int, bool)               { return 0, false }
func (desktopDevice) StrictPrivateDNSHost() (string, bool) { return "", false }
func (desktopDevice) ProtectPathReady() bool               { return false }

// YggdrasilKey is a one-time node key, as libcore's YggdrasilGenerateKey: 128 hex digits.
func (desktopDevice) YggdrasilKey() string {
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		return ""
	}
	return hex.EncodeToString(key)
}

// YggKeyRunning: no mesh node of a device key runs here yet.
func (desktopDevice) YggKeyRunning(string) bool { return false }
func (desktopDevice) Now() int64                { return time.Now().Unix() }
