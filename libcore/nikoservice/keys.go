package nikoservice

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/outbound"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/protocol/knock"
	"github.com/sagernet/sing/service"
)

// Whose device keys the core may take (docs/design/desktop-stage3.md, "ключи стука в ядре"). The core's keys are one
// map for the process, found by a reference alone, and a reference is no secret: its space is the sha256 of a user's
// id. So the map holds the keys of the daemon's owner and no one else's, and they enter it when the daemon builds
// what takes one, not when a caller asks: Connect's caller is the owner only once the daemon's start has accepted it
// (Host.StartService, under the daemon's lifecycle lock), and the core is built inside that same call.
//
//   - The knock's outbound reads the map itself (the fork's parseSPAv2). Its constructor in the daemon's registry is
//     wrapped (guardKeys): before each knock is made, the map is made the owner's (ownerKeysLocked) and a reference
//     of another space is refused. For the daemon's own core that runs under the lifecycle lock, after the owner's
//     check; for a URL test's core, after its own (mayStartCore).
//   - dnsauth of the DNS tunnels asks the resolver NikoService gives the core (ownersKey): the same, at each lookup.
//
// Each time the keys of everyone else go: of a user whose Connect the daemon refused nothing ever entered, of an
// owner there was before (the daemon taken over, its data destroyed and claimed anew) nothing is left to the next
// core, whoever started it and with whatever config (DesktopService.StartService takes a raw one).

// keeper is the daemon's NikoService, by whose owner the core's lookups go (newServer). None in a process without a
// daemon (a server a test made by hand): the keys as they are.
var keeper atomic.Pointer[server]

// keeping is the server the core's lookups go by now: the daemon's, while it serves.
func keeping() *server {
	s := keeper.Load()
	if s == nil {
		return nil
	}
	select {
	case <-s.users.done:
		return nil
	default:
		return s
	}
}

// ownerStore is the store of the daemon's owner, opened if it is on the disk; nil for no owner, or an owner with no
// store (one who starts configs of its own alone).
func (s *server) ownerStore() *user {
	owner := s.daemonOwner
	if owner == nil {
		owner = s.ownerOfDaemon
	}
	who := owner()
	if who == "" {
		return nil
	}
	dir := s.users.dirOf(who)
	s.users.mu.Lock()
	opened := s.users.open[dir]
	s.users.mu.Unlock()
	if opened != nil {
		return opened
	}
	if _, err := os.Stat(filepath.Join(dir, "store.json")); err != nil {
		return nil
	}
	if opened, err := s.users.openDir(dir); err == nil {
		return opened
	}
	return nil
}

// ownerKeysLocked makes the core's device keys those of the nodes in the store of the daemon's owner now, under the
// references of the owner's space (and of none, for an owner whose restored config is of a build before the spaces:
// restoreRefs), and drops every other key. The owner's store, nil for none. keysMu is held.
func (s *server) ownerKeysLocked() *user {
	u := s.ownerStore()
	var refs, keys []string
	if u != nil {
		for _, kept := range u.store.Nodes() {
			n := *kept.Node
			spaces := []string{u.keySpace}
			if u == s.restored {
				spaces = append(spaces, "")
			}
			for _, space := range spaces {
				n.KeySpace = space
				refs = append(refs, n.KeyRef())
				if kept.Unreadable {
					keys = append(keys, "")
				} else {
					keys = append(keys, n.DeviceKey)
				}
			}
		}
	}
	// the others' first: no moment with an owner's key beside another's
	knock.RetainDeviceKeys(refs)
	for i, ref := range refs {
		// an empty key takes the reference's away: a node sealed elsewhere, or kept without one
		knock.SetDeviceKey(ref, keys[i])
	}
	return u
}

// errNotOwnersKey is the core's own "no device key" for a reference that is not the owner's to name.
func errNotOwnersKey(ref string) error {
	return errors.New("no device key for " + ref + ": not a key of the service's owner")
}

// ownersRef: the reference is one of the owner's store u: of its space, or of none (the app's form, <node>:<device>)
// while its restored config may name it.
func (s *server) ownersRef(u *user, ref string) bool {
	rest, ok := strings.CutPrefix(ref, "raycontrol:")
	if !ok || u == nil {
		return false
	}
	if strings.HasPrefix(rest, u.keySpace+":") {
		return true
	}
	return u == s.restored && strings.Count(rest, ":") == 1
}

// ownerKey makes the core's keys the owner's and says whether ref is the owner's to name.
func (s *server) ownerKey(ref string) error {
	keysMu.Lock()
	defer keysMu.Unlock()
	if !s.ownersRef(s.ownerKeysLocked(), ref) {
		return errNotOwnersKey(ref)
	}
	return nil
}

// ownersKey is the device key the core takes by a reference outside the knock (dnsauth of the DNS tunnels): the
// owner's alone.
func ownersKey(ref string) ([]byte, error) {
	if s := keeping(); s != nil {
		if err := s.ownerKey(ref); err != nil {
			return nil, err
		}
	}
	return knock.DeviceKey(ref)
}

// guardKeys has every core of the daemon's context take the owner's keys alone: the server is the one the lookups go
// by, and the knock's constructor in the context's registry of outbounds is wrapped. False where the context has no
// such registry: then no knock is made with a key the owner's check did not hand (deviceKeys), and a caller the
// daemon makes its owner by this very start connects to a node's row at the next one.
func (s *server) guardKeys(ctx context.Context) bool {
	keeper.Store(s)
	registry, ok := service.FromContext[adapter.OutboundRegistry](ctx).(*outbound.Registry)
	if !ok {
		return false
	}
	outbound.Register[knock.Options](registry, knock.TypeKnock, func(ctx context.Context, router adapter.Router,
		logger log.ContextLogger, tag string, options knock.Options) (adapter.Outbound, error) {
		if spa := options.SPAv2; spa != nil && spa.DeviceKey == "" && spa.DeviceKeyRef != "" {
			if err := s.ownerKey(spa.DeviceKeyRef); err != nil {
				return nil, errors.New("spa_v2: " + err.Error())
			}
		}
		return knock.New(ctx, router, logger, tag, options)
	})
	return true
}
