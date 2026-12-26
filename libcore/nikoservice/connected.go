package nikoservice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"libcore/nikoconf"
	"libcore/nikopb"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Which profile the core runs, and what a Connect that failed left (docs/design/desktop-stage3.md, "Что работает
// после неудачного Connect").
//
// The selected profile is the one Connect takes by default, not the one connected, and the daemon's core (boxdd)
// knows a config, not a profile. So NikoService keeps, beside the user's store, which profile the last Connect that
// succeeded started (connected.json): its id, its name then, the mode, and the sha256 of the config the daemon kept
// for its next start (boxdd's config.json in the user's directory, written once a start has succeeded). The record
// tells the truth while the core runs and that file is the same config: after a Connect that was refused before
// the core was touched, after the daemon started the kept config again by itself (its own start, a reload), and not
// after a start NikoService did not make (DesktopService.StartService with a config of the window's), which keeps
// another config there.
//
// A Connect fails in one of three places:
//
//   - in NikoService, before the daemon is asked (no profile selected, a profile the build refuses, a setting it
//     refuses): nothing is touched, the core runs what it ran;
//   - in the daemon's start before the core (another user owns the daemon, a system proxy asked beside a TUN that
//     sets its own): nothing is touched either;
//   - in the core: it stops what it runs before it takes a new config (StartedService.StartOrReloadService), so a
//     config it refuses, a port that is taken or a TUN it may not open leaves no core, the daemon's state FATAL and
//     nothing to start at the daemon's next start (was_running false; the kept config is still the old one).
//
// The first two keep the profile that was connected: a typo must not drop a VPN that works. The third would leave
// the user with no VPN at all, the traffic going out directly, for having asked for another profile; so the profile
// that ran is connected again, by the same Connect as it was connected with (its config built anew, in its mode),
// or, where it is the profile asked, in the same mode (a setting it cannot start with), by the config it ran with;
// once, and where that fails too the answer is "not connected". Never silently: the error of every Connect that
// failed ends with what runs now, and Info.connection says it at any time.

// connectedFile is the record, in the user's store directory.
const connectedFile = "connected.json"

// keptConfigFile is boxdd's serviceConfigFileName: the config of the user's last start that succeeded, in the
// user's directory in the daemon, which the daemon starts again by itself.
const keptConfigFile = "config.json"

// startTime bounds a Connect's own start (the window's and nikoctl's calls are 90 s as well: the bound is for a caller
// that sets none) and restoreTime the start that brings the profile that ran back, which its caller may be gone for.
// A Connect that fails takes at most the two and what builds the configs; nikoctl's deadline covers them
// (cmd/nikoctl, connectCall).
const (
	startTime   = 90 * time.Second
	restoreTime = 2 * time.Minute
)

// lifecycle tells a start the service makes by itself whether the user stopped or started the core since: the daemon
// counts its starts and stops under its lifecycle lock (boxdd's Host.Lifecycle), and each start's guard is asked under
// that lock, so a stop that waited for a start that failed is seen by the next one, whichever goes first.
type lifecycle struct {
	s    *server
	seen uint64
}

// lifecycleNow has seen all that was asked of the core until now.
func (s *server) lifecycleNow() *lifecycle { return &lifecycle{s: s, seen: s.steps()} }

func (s *server) steps() uint64 {
	if s.daemonSteps == nil {
		return 0
	}
	return s.daemonSteps()
}

func (l *lifecycle) untouched() bool { return l.s.steps() == l.seen }

// own has seen the start whose guard asks: all before it, and itself.
func (l *lifecycle) own() { l.seen = l.s.steps() + 1 }

// errStoppedMeanwhile is a guard's refusal.
var errStoppedMeanwhile = status.Error(codes.Aborted, "the service was stopped meanwhile")

type connection struct {
	Profile int64  `json:"profile_id"`
	Name    string `json:"name"`
	Mode    string `json:"mode"`
	// Config is the sha256 of the config the daemon kept of this start
	Config string `json:"config_sha256"`
	// Node is the raycontrol node the profile is of, Rules what it enforced when the config was built (heldText), Slot
	// what holds their files (noderules.go); "" in a record of a daemon before 1.71.0
	Node  string `json:"node,omitempty"`
	Rules string `json:"rules,omitempty"`
	Slot  string `json:"rules_slot,omitempty"`
	// LAN is what the config took of the nodes' LANs (lan.go's lanHeld); "" for none
	LAN string `json:"lan,omitempty"`
	// LANTags are the mesh nodes they run on in the config, by the nodes' ids (lan_direct.go)
	LANTags map[string]string `json:"lan_tags,omitempty"`
	// Links is the credential of the node's row the config was built with (watchdog.go's linksSum)
	Links string `json:"links_sha256,omitempty"`
	// Auto: the core chooses among the profile's group; Links is then of all the node's rows
	Auto bool `json:"auto_select,omitempty"`
	// Honest is Connection.honest_off of that config
	Honest *string `json:"honest_off,omitempty"`
	// Proxy is the system proxy that config was started with, nil for none; Proxied that the record says so: one of a
	// daemon before 1.73.2 does not
	Proxy   *nikoconf.SystemProxy `json:"system_proxy,omitempty"`
	Proxied bool                  `json:"system_proxy_known,omitempty"`
}

// connecting orders the Connects of NikoService: what ran before one, its start and the start that brings the
// former profile back are one step.
var connecting sync.Mutex

// keptConfig is the sha256 of the config the daemon keeps for the next start of the user of a store directory; ""
// where it keeps none that reads.
func keptConfig(dir string) string {
	data, err := os.ReadFile(filepath.Join(filepath.Dir(dir), keptConfigFile))
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// connectionIn is the record of a store directory where it is of the config the daemon keeps there; nil for none.
func connectionIn(dir string) *connection {
	c := lastConnection(dir)
	if c == nil || c.Profile == 0 || c.Config == "" || c.Config != keptConfig(dir) {
		return nil
	}
	return c
}

// lastConnection is the record of a store directory, whatever config the daemon keeps now; nil for none.
func lastConnection(dir string) *connection {
	data, err := os.ReadFile(filepath.Join(dir, connectedFile))
	if err != nil {
		return nil
	}
	var c connection
	if json.Unmarshal(data, &c) != nil {
		return nil
	}
	return &c
}

// started is the core's status being STARTED (coreStarted); where the server has no such view, that it runs.
func (s *server) started() bool {
	return s.coreStarted == nil || s.coreStarted()
}

// connectionOf is the caller's profile the core runs now: nil where the core does not run, is another user's, or
// runs a config no Connect of NikoService started.
func (s *server) connectionOf(ctx context.Context) *connection {
	if !s.connected() || !s.started() || s.ownsDaemon(ctx) != nil {
		return nil
	}
	id, err := s.users.caller(ctx)
	if err != nil {
		return nil
	}
	return connectionIn(s.users.dirOf(id))
}

// connectionNow is Info.connection for the caller.
func (s *server) connectionNow(ctx context.Context) *nikopb.Connection {
	now := &nikopb.Connection{Running: s.connected() && s.started()}
	if c := s.connectionOf(ctx); c != nil {
		now.ProfileId, now.Name, now.Mode, now.HonestOff = c.Profile, c.Name, c.Mode, c.Honest
		if now.AutoSelect = c.Auto; c.Auto {
			now.ThroughId = nikoconf.AutoMember(chosenTag(s.watchedCore()))
		}
	}
	return now
}

// keepConnection records the profile a Connect has just started, and lets go the files of the rules of the config
// before it (noderules.go). Where the daemon kept no config of the start (a daemon that is not boxdd: a test's), no
// record is left: an old one would name another start's profile.
func (s *server) keepConnection(u *user, request *nikopb.ConnectRequest) {
	// its traffic is the profile's from here on
	defer s.trafficStarts(time.Now())
	dir := u.store.Dir()
	path := filepath.Join(dir, connectedFile)
	held := u.rules.held
	u.rules.back = wentBack{}
	last := lastConnection(dir)
	if last != nil && last.Slot != held.slot {
		s.dropHeld(u, last.Slot)
	}
	if last != nil && last.LAN != held.lan {
		// NodeLan.restart_needed is over
		u.setLANWaits(false)
		defer u.feed.publish(&nikopb.Change{Kind: nikopb.Change_NODES})
	}
	c := connection{Profile: request.ProfileId, Mode: nikoconf.ModeProxy, Config: keptConfig(dir), Node: held.node,
		Rules: held.text, Slot: held.slot, Links: held.links, Auto: held.auto,
		Honest: held.honest, LAN: held.lan, LANTags: held.lanTags, Proxy: held.proxy, Proxied: true}
	if c.Config == "" || c.Profile == 0 {
		_ = os.Remove(path)
		return
	}
	if p, err := u.store.Profile(c.Profile); err == nil {
		c.Name = p.Name
	}
	if request.Mode != nil {
		if *request.Mode == nikopb.ConnectRequest_VPN {
			c.Mode = nikoconf.ModeVPN
		}
	} else if settings, err := u.store.Settings(); err == nil && settings.ServiceMode != "" {
		c.Mode = settings.ServiceMode
	}
	data, err := json.Marshal(c)
	if err == nil {
		err = replaceFile(path, data)
	}
	if err != nil {
		_ = os.Remove(path)
	}
}

// named is a connected profile as an error names it: its name as connected, cut where it is long, and its id.
func (c *connection) named() string {
	name := c.Name
	const most = 64
	if utf8.RuneCountInString(name) > most {
		name = string([]rune(name)[:most]) + "…"
	}
	return name + " (id " + strconv.FormatInt(c.Profile, 10) + ")"
}

func (c *connection) request() *nikopb.ConnectRequest {
	mode := nikopb.ConnectRequest_PROXY
	if c.Mode == nikoconf.ModeVPN {
		mode = nikopb.ConnectRequest_VPN
	}
	return &nikopb.ConnectRequest{ProfileId: c.Profile, Mode: &mode}
}

// Connect connects a profile (connect, connect.go) and, where that fails, says in the error what runs now, having
// brought back the profile that ran where the core stopped it for a config it then did not start.
func (s *server) Connect(ctx context.Context, request *nikopb.ConnectRequest) (*nikopb.Empty, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	connecting.Lock()
	defer connecting.Unlock()
	s.connects++
	// the profile asked, by its id: the selection may change while it starts
	asked := &nikopb.ConnectRequest{ProfileId: request.ProfileId, Mode: request.Mode}
	if asked.ProfileId == 0 {
		asked.ProfileId = u.store.Selected()
	}
	ran, before := s.connected(), s.connectionOf(ctx)
	kept, keptErr := keptStart(u, before)
	life := s.lifecycleNow()
	startCtx, endStart := context.WithTimeout(ctx, startTime)
	reply, err := s.connect(startCtx, asked, func() error { life.own(); return nil })
	endStart()
	if err == nil {
		s.keepConnection(u, asked)
		return reply, nil
	}
	failed := status.Convert(err)
	say := func(now string) error { return status.New(failed.Code(), failed.Message()+"; "+now).Err() }
	switch {
	case s.connected() && s.ownsDaemon(ctx) != nil:
		return nil, say("not connected: the service's core is another user's")
	case s.connected():
		if now := s.connectionOf(ctx); now != nil {
			return nil, say("still connected through " + now.named())
		}
		return nil, say("still connected, by a config started without a profile")
	case !ran:
		return nil, say("not connected")
	case before == nil:
		return nil, say("not connected: what the core ran was stopped")
	case before.Profile == asked.ProfileId && before.request().GetMode() == connectedMode(u, asked) && !before.Proxied:
		return nil, say("not connected: " + before.named() + " was stopped")
	}
	// the core stopped the caller's profile for a config it did not start: that profile again, as it was connected
	//
	// A stop of the user's (ManagedService.StopService) that was waiting for the daemon's lifecycle lock through the
	// failed start wins: the restore's guard sees it.
	back, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTime)
	defer cancel()
	again := before.request()
	stopped := func() error {
		if !life.untouched() {
			return errStoppedMeanwhile
		}
		return nil
	}
	if before.Profile == asked.ProfileId && before.request().GetMode() == connectedMode(u, asked) {
		// the same profile in the same mode, with a setting or a rule it did not start with: built anew it would not start
		// either, so the config it ran with, which the daemon keeps still
		if err = keptErr; err == nil {
			err = s.startKept(back, u, kept, stopped)
		}
		if err != nil {
			return nil, say("not connected: " + before.named() + " was stopped and did not start again (" +
				status.Convert(err).Message() + ")")
		}
		return nil, say("connected again through " + before.named() + ", with the settings it ran with before")
	}
	if _, err = s.connect(back, again, stopped); err != nil {
		return nil, say("not connected: " + before.named() + " was stopped and did not start again (" +
			status.Convert(err).Message() + ")")
	}
	s.keepConnection(u, again)
	if now := s.connectionOf(ctx); now != nil {
		before = now
	}
	return nil, say("connected again through " + before.named())
}

// keptStart is what startKept starts: the config of the user's last start that succeeded, c its record (nil: nothing
// ran, and nothing is read). Read before another start: one that the core takes and a slipstream client then does not
// leaves its own in the files.
func keptStart(u *user, c *connection) (*nikoconf.Result, error) {
	if c == nil {
		return nil, errors.New("nothing ran")
	}
	dir := u.store.Dir()
	config, err := os.ReadFile(filepath.Join(filepath.Dir(dir), keptConfigFile))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(config)
	if hex.EncodeToString(sum[:]) != c.Config {
		return nil, errors.New("its config is not kept")
	}
	result := &nikoconf.Result{Config: config, SystemProxy: c.Proxy}
	if data, err := os.ReadFile(filepath.Join(dir, slipstreamRecordName)); err == nil {
		var record slipstreamRecord
		if err = json.Unmarshal(data, &record); err != nil {
			return nil, err
		}
		if record.Config == c.Config {
			result.Slipstream = record.Clients
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return result, nil
}

// startKept starts what keptStart read, as it was: its record stays true of it, and so do the files of its rules
// (keepConnection alone lets them go).
func (s *server) startKept(ctx context.Context, u *user, kept *nikoconf.Result, guard func() error) error {
	nodes := nodesOf(u)
	for i := range nodes {
		nodes[i].KeySpace = u.keySpace
	}
	s.deviceKeys(u, nodes)
	if err := s.startCore(ctx, u, nodes, *kept, guard); err != nil {
		return err
	}
	s.trafficStarts(time.Now())
	return nil
}

// connectedMode is the mode a request connects in: its own, else the settings'.
func connectedMode(u *user, request *nikopb.ConnectRequest) nikopb.ConnectRequest_Mode {
	if request.Mode != nil {
		return *request.Mode
	}
	if settings, err := u.store.Settings(); err == nil && settings.ServiceMode == nikoconf.ModeVPN {
		return nikopb.ConnectRequest_VPN
	}
	return nikopb.ConnectRequest_PROXY
}
