package nikoservice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sagernet/sing-box/log"

	"libcore/nikopb"
	"libcore/nikoray"
	"libcore/nikostore"
)

// The user's devices on the nodes' LANs (raycontrol docs/spec/lan-v1.md; the phone's RayLanNet, LanActivity): the user
// shows this computer or hides it, the choice goes with every request of the subscription, the list comes in its answer,
// and the config takes it (nikoconf's config_lan.go). A running core whose LANs are no longer those it was built with is
// started again, as for a node's rules: a device revoked must not keep its way in until the user happens to reconnect.

// lanHeld is what a config takes of the nodes' LANs at now, with the keys their rows have and the opened ports; "" for no
// LAN. A rotation gives a row another key, and this computer another address: the others look for it there.
func lanHeld(store *nikostore.Store, nodes []nikoray.Node, now int64, ports string) string {
	lan := nikoray.LANSignature(nodes, now)
	if lan == "" {
		return ""
	}
	held := lan + "\n" + ports
	for _, row := range lanProfiles(store, nodes) {
		mesh := meshOf(row)
		held += "\n" + strconv.FormatInt(row.ID, 10) + " " + mesh.YggKey + " " + mesh.YggPeer
	}
	sum := sha256.Sum256([]byte(held))
	return hex.EncodeToString(sum[:8])
}

// meshNode is what a profile with a mesh node of its own has for it.
type meshNode struct{ YggPeer, YggKey string }

func meshOf(row nikostore.Profile) (mesh meshNode) {
	if json.Unmarshal(row.Bean, &mesh) != nil {
		return meshNode{}
	}
	return mesh
}

// yggdrasilRow: a profile with a mesh node of its own (RayLanNet.row).
func yggdrasilRow(store *nikostore.Store, id int64) (nikostore.Profile, bool) {
	row, err := store.Profile(id)
	if err != nil {
		return row, false
	}
	mesh := meshOf(row)
	return row, mesh.YggPeer != "" && mesh.YggKey != ""
}

// lanProfiles are the rows the LANs of nodes run on. One whose group goes through a profile that is no more is left out:
// the LAN alone is lost by it, where a connection would be refused.
func lanProfiles(store *nikostore.Store, nodes []nikoray.Node) []nikostore.Profile {
	var rows []nikostore.Profile
	for i := range nodes {
		if nodes[i].ActiveLAN() == nil {
			continue
		}
		var row nikostore.Profile
		if nodes[i].LANRow(func(id int64) (ok bool) {
			row, ok = yggdrasilRow(store, id)
			return ok
		}) == 0 {
			continue
		}
		if slices.ContainsFunc(store.Groups(), func(g nikostore.Group) bool {
			return g.ID == row.Group && (gone(store, g.FrontProxy) || gone(store, g.LandingProxy))
		}) {
			continue
		}
		rows = append(rows, row)
	}
	return rows
}

func gone(store *nikostore.Store, hop int64) bool {
	if hop <= 0 {
		return false
	}
	_, err := store.Profile(hop)
	return err != nil
}

// lanTries are the starts the daemon made by itself for one state of the LANs (now): how many, and when the next one may be
// at the soonest; said is the state it told in the log it cannot start.
type lanTries struct {
	now, said string
	n         int
	next      time.Time
}

const (
	lanTryAgain  = time.Minute
	lanTryAtMost = time.Hour
)

// lanDiffers: the running core was built with other LANs than the nodes have now; now is what a new one would take.
func (s *server) lanDiffers(u *user) (now string, differ bool) {
	c := s.runningOf(u)
	if c == nil {
		return "", false
	}
	settings, err := u.store.Settings()
	if err != nil {
		return "", false
	}
	now = lanHeld(u.store, nodesOf(u), s.clock().Unix(), settings.LanInboundPorts)
	return now, now != c.LAN
}

// lanWaits: the daemon could not give the running core the LANs as they are now; a change a moment old does not say so.
func (u *user) lanWaits() bool {
	u.rules.mu.Lock()
	defer u.rules.mu.Unlock()
	return u.rules.lanWaits
}

func (u *user) setLANWaits(waits bool) {
	u.rules.mu.Lock()
	defer u.rules.mu.Unlock()
	u.rules.lanWaits = waits
}

// applyLANSoon: the LANs may have changed by the user's or the node's word, tried at once whatever was tried before.
func (s *server) applyLANSoon(u *user) {
	s.background.Go(func() {
		s.applyLAN(u, true)
		s.linkDevices(u)
	})
}

// applyLAN starts the user's running core again where its LANs changed (applyRules' way). One state of them is tried ever
// more rarely (a start may be refused for long, and a device revoked keeps its way in until one is made); afresh begins
// that anew, unless a core of the same has just not started (backAlready). What waits is told by NodeLan.restart_needed.
func (s *server) applyLAN(u *user, afresh bool) {
	// held before the first look: a core that starts meanwhile may have been built before the change
	connecting.Lock()
	defer connecting.Unlock()
	tries := &u.rules.lan
	now, differ := s.lanDiffers(u)
	if !differ {
		*tries = lanTries{}
		u.setLANWaits(false)
		return
	}
	defer func() {
		_, differ := s.lanDiffers(u)
		u.setLANWaits(differ)
		u.feed.publish(&nikopb.Change{Kind: nikopb.Change_NODES})
	}()
	note := func(level log.Level, line string) { s.sayOf(u, level, "the devices' network: "+errorText(line)) }
	waits := func(line string) {
		if tries.said != now {
			tries.said = now
			note(log.LevelWarn, "it changed, and the running core keeps the one before: "+line)
		}
	}
	u.rules.mu.Lock()
	caller := u.rules.caller
	u.rules.mu.Unlock()
	if caller == nil {
		// no window and no Connect since the daemon started: Watch comes here again
		waits("in force once Niko's window opens or it is connected again")
		return
	}
	c := s.connectionOf(caller)
	if c == nil {
		return
	}
	if _, err := u.store.Profile(c.Profile); err != nil {
		waits("its profile is no more, in force once another is connected")
		return
	}
	at := s.clock()
	if tries.now != now || afresh && !s.backAlready(u) {
		tries.now, tries.n, tries.next = now, 0, time.Time{}
	}
	if at.Before(tries.next) {
		return
	}
	core, release, err := s.ruleSetCore(u)
	if err != nil {
		return
	}
	release()
	tries.next = at.Add(min(lanTryAgain<<min(tries.n, 6), lanTryAtMost))
	tries.n++
	note(log.LevelInfo, "it changed, the core is started again")
	s.startAgain(u, caller, core, s.requestAgain(u, c), note, nil)
}

// autoLAN is the timed part: a device's next address from its time on, an old one that expires; this computer's own next
// key with them, which the others look for from the same moment: not after a fetch that may take its time, or fail.
func (s *server) autoLAN() {
	for _, u := range s.users.opened() {
		for _, n := range nodesOf(u) {
			if n.ActiveLAN() != nil {
				s.applyDue(u, n.ID())
			}
		}
		// a look without the lock: a slow connect does not hold the timer up
		if _, differ := s.lanDiffers(u); differ {
			s.applyLAN(u, false)
		}
		// the node's next password from its moment on, and a core the daemon started by itself
		s.autoLink(u)
	}
}

func (s *server) ShowOnNodeLan(ctx context.Context, request *nikopb.NodeLanRequest) (*nikopb.Empty, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	node, err := u.store.Node(request.NodeId)
	if err != nil {
		return nil, storeError(err)
	}
	if node.Subscription == nil {
		return nil, status.Error(codes.FailedPrecondition, "the node's registration has no subscription")
	}
	now := s.clock().Unix()
	if _, err = u.store.UpdateNode(request.NodeId, func(n *nikoray.Node) bool {
		if n.LANShow != nil && *n.LANShow == request.Show {
			return false
		}
		// a moment of its own for each choice: an answer to a request made before it is told by it
		n.LANShow, n.LANShowAt = &request.Show, max(now, n.LANShowAt+1)
		if n.RefreshAt != nikoray.Stopped {
			// due until a request carries it: the one below may not be made (another user's core runs)
			n.RefreshAt = now
		}
		return true
	}); err != nil {
		return nil, storeError(err)
	}
	u.feed.publish(&nikopb.Change{Kind: nikopb.Change_NODES})
	u.rules.remember(ctx)
	s.background.Go(func() {
		// hidden, the core drops the LAN before the node's answer; shown, there is nothing to take yet
		s.applyLAN(u, true)
		s.nodeTask(u, "node-"+strconv.FormatUint(s.users.tasks.Add(1), 10), request.NodeId, nil)
	})
	return &nikopb.Empty{}, nil
}

// lanProto is a node's LAN for the window; nil where the node offers none and the user never chose.
func lanProto(u *user, n *nikoray.Node, now int64) *nikopb.NodeLan {
	if n.LAN == nil && n.LANShow == nil {
		return nil
	}
	p := &nikopb.NodeLan{Offered: n.LAN != nil, Show: n.LANShow != nil && *n.LANShow}
	if n.LAN == nil {
		return p
	}
	p.RelayMbps = int32(n.LAN.Relay)
	p.Ready = n.LANRow(func(id int64) bool {
		_, ok := yggdrasilRow(u.store, id)
		return ok
	}) != 0
	lan := n.ActiveLAN()
	if lan == nil {
		return p
	}
	p.Listed = true
	names := nikoray.LANNames(nodesOf(u), now)
	for _, d := range lan.Others(n.DeviceID) {
		device := &nikopb.NodeLanDevice{Name: d.Name, Address: d.AddressAt(now + n.ClockSkew)}
		for _, name := range names {
			if name.Addr == device.Address && len(name.Name) > len(d.Label) && name.Name[:len(d.Label)+1] == d.Label+"." {
				device.Host = name.Name
				break
			}
		}
		p.Devices = append(p.Devices, device)
	}
	return p
}
