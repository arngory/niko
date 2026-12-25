package nikoservice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"libcore/nikofmt"
	"libcore/nikopb"
	"libcore/nikoray"
	"libcore/nikostore"
	"libcore/rayapi"
	"libcore/rayclient"
	"libcore/raynames"
	"libcore/raysub"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/protocol/knock"
	dnsttTransport "github.com/sagernet/sing-box/transport/dnstt"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/service"

	mDNS "github.com/miekg/dns"
	"github.com/sagernet/sing-box/log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// raycontrol nodes (slice 11), the static part: an invite registers this computer with its node (rayapi.Register,
// the client key kept per invite before the first try, as RayApi.register), a device package is kept as it is; the
// node's subscription is fetched and verified (raysub.Fetch) into a group of its own (nikostore.ApplyNodeRows), on
// demand (Refresh) and on its own when the next update is due (RaySubscription's schedule: the next rotation, or
// three quarters of the subscription's life; a failure tried again after 15 minutes doubling to 6 hours, a busy node
// when it says). The daemon's own requests to a node go around the TUN while the core runs (bypass). The device keys
// go into the core by reference when it starts (Connect), never into the config; no call of NikoService gives a key.

const (
	// noAnswerRetry is the first retry after a fetch the node did not answer; it doubles to maxRetry
	noAnswerRetry = 15 * 60
	maxRetry      = 6 * 3600
	// minBusyRetry is the least wait before a node that answered busy is asked again by the schedule, whatever
	// shorter one its Retry-After tells; it doubles for each busy answer in a row to maxBusyRetry
	minBusyRetry = 60
	maxBusyRetry = 3600
	// maxBusyWord is the most of a busy node's Retry-After the schedule takes: the node's pace tells 1…~30 s, and
	// one that says hours (raysub passes up to a day) does not park the daemon for them
	maxBusyWord = 15 * 60
	// clockOff is the skew a node's card warns of: SPA v2 fails at 30 s
	clockOff = 30
)

// nodeUpdates are a user's nodes' updates: those running, one at a time a node, their last errors, when each
// was last tried on its own, and its busy answers in a row. The last are kept here, not in the node's record: the
// store's schema stays as it is, and a daemon that starts again starts a node's ladder at its first minute, which
// the node's own pace answers as before.
type nodeUpdates struct {
	mu      sync.Mutex
	running map[string]bool
	errors  map[string]string
	tried   map[string]time.Time
	busy    map[string]int
	// stepped is the time of the rotation a row was already given its next credential for, or taken back from it, by the
	// node's ID and the row's key: the timed step is made once (applyDue)
	stepped map[string]int64
}

func newNodeUpdates() *nodeUpdates {
	return &nodeUpdates{running: map[string]bool{}, errors: map[string]string{}, tried: map[string]time.Time{},
		busy: map[string]int{}, stepped: map[string]int64{}}
}

// step notes that the row went over for the rotation at from; false where it had already.
func (n *nodeUpdates) step(id, key string, from int64) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	row := id + "/" + key
	if n.stepped[row] == from {
		return false
	}
	n.stepped[row] = from
	return true
}

// minAutoRetry is the least time between two timed updates of a node: one that fails before its fetch (and so plans
// no retry of its own) is not tried every minute.
const minAutoRetry = 5 * time.Minute

// due marks a node's timed update tried now; false where one runs, or was tried within least.
func (n *nodeUpdates) due(id string, now time.Time, least time.Duration) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.running[id] || now.Sub(n.tried[id]) < least {
		return false
	}
	n.tried[id] = now
	return true
}

// answered counts a node's busy answers in a row: one more for a busy one (the count with it), none after any other
// outcome of a fetch, a success or a failure. A busy node's next timed update comes when its fetch planned it,
// sooner than minAutoRetry after the last.
func (n *nodeUpdates) answered(id string, busy bool) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !busy {
		delete(n.busy, id)
		return 0
	}
	n.busy[id]++
	delete(n.tried, id)
	return n.busy[id]
}

// busyRow is the node's busy answers in a row so far.
func (n *nodeUpdates) busyRow(id string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.busy[id]
}

func (n *nodeUpdates) start(id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.running[id] {
		return false
	}
	n.running[id] = true
	return true
}

func (n *nodeUpdates) done(id string, err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.running, id)
	if err != nil {
		n.errors[id] = status.Convert(err).Message()
	} else {
		delete(n.errors, id)
	}
}

func (n *nodeUpdates) state(id string) (bool, string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.running[id], n.errors[id]
}

// setRaycontrolClient is the X-Raycontrol-Client header of this daemon's requests to nodes (client-min-v1 §1):
// niko/<version> (<system>; <arch>); none for a build without a version a node reads ("dev").
func setRaycontrolClient() {
	rayclient.Set("niko/" + Version + " (" + runtime.GOOS + "; " + runtime.GOARCH + ")")
}

// bypass is what the daemon's own requests to a node go by: each dial and each lookup asks currentBypass then, so
// that a core started (or stopped) during a registration or fetch of 90 s is taken into account by the next dial,
// as the app's protect() is applied to each socket.
func (s *server) bypass() (func(network, address string, conn syscall.RawConn) error, raynames.Lookup) {
	control := func(network, address string, conn syscall.RawConn) error {
		if current, _ := s.currentBypass(); current != nil {
			return current(network, address, conn)
		}
		return nil
	}
	lookup := func(ctx context.Context, name string) ([]netip.Addr, error) {
		if _, current := s.currentBypass(); current != nil {
			return current(ctx, name)
		}
		return net.DefaultResolver.LookupNetIP(ctx, "ip", name)
	}
	return control, lookup
}

// currentBypass is the bypass while the core runs: a socket bound to the interface the core's own connections take
// (its network manager's, as route.auto_detect_interface binds them), so that they go around the TUN; and the
// node's name looked up by the core's direct DNS, which is the system's under the TUN, not its FakeIP. Nils without
// a running core: the system's own route and resolver.
func (s *server) currentBypass() (func(network, address string, conn syscall.RawConn) error, raynames.Lookup) {
	if s.core == nil {
		return nil, nil
	}
	ctx, release := s.core()
	if ctx == nil {
		return nil, nil
	}
	defer release()
	var control func(network, address string, conn syscall.RawConn) error
	if manager := service.FromContext[adapter.NetworkManager](ctx); manager != nil {
		if fn := manager.AutoDetectInterfaceFunc(); fn != nil {
			control = fn
		}
	}
	var lookup raynames.Lookup
	if transports := service.FromContext[adapter.DNSTransportManager](ctx); transports != nil {
		if transport, ok := transports.Transport("dns-direct"); ok {
			lookup = func(ctx context.Context, name string) ([]netip.Addr, error) {
				return lookupWith(ctx, name, transport.Exchange)
			}
		}
	}
	return control, lookup
}

// lookupWith asks A and AAAA of name at once and takes what came by ctx's end (libcore's own, raynames_box.go).
func lookupWith(ctx context.Context, name string, exchange func(context.Context, *mDNS.Msg) (*mDNS.Msg, error)) ([]netip.Addr, error) {
	type answer struct {
		response *mDNS.Msg
		err      error
	}
	qtypes := []uint16{mDNS.TypeA, mDNS.TypeAAAA}
	answers := make(chan answer, len(qtypes))
	for _, qtype := range qtypes {
		go func() {
			request := new(mDNS.Msg)
			request.SetQuestion(mDNS.Fqdn(name), qtype)
			response, err := exchange(ctx, request)
			answers <- answer{response, err}
		}()
	}
	var addresses []netip.Addr
	var errs []error
	for range qtypes {
		select {
		case a := <-answers:
			if a.err != nil {
				errs = append(errs, a.err)
				continue
			}
			for _, record := range a.response.Answer {
				switch record := record.(type) {
				case *mDNS.A:
					addresses = append(addresses, M.AddrFromIP(record.A).Unmap())
				case *mDNS.AAAA:
					addresses = append(addresses, M.AddrFromIP(record.AAAA))
				}
			}
		case <-ctx.Done():
			if len(addresses) > 0 {
				return addresses, nil
			}
			return nil, ctx.Err()
		}
	}
	if len(addresses) == 0 && len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return addresses, nil
}

func (s *server) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// spaOptions are the knock's options of an SPA's parameters and a key, as libcore's requests take them.
func spaOptions(spa map[string]any) (knock.SPAv2Options, error) {
	var options knock.SPAv2Options
	data, err := json.Marshal(spa)
	if err == nil {
		err = json.Unmarshal(data, &options)
	}
	return options, err
}

// inviteSPA is the SPA of an invite: its node's parameters and the invite's one-time key.
func inviteSPA(invite nikoray.Invite) map[string]any {
	p := invite.SPA
	o := map[string]any{"node_id": p.NodeID, "epoch_len_s": p.EpochLenS, "slot_len_s": p.SlotLenS,
		"port_key": p.PortKey, "port_base": p.PortBase, "port_range": p.PortRange, "len_min": p.LenMin,
		"len_max": p.LenMax, "device_key": invite.InviteKey}
	if p.V3() {
		o["versions"] = p.Versions
	}
	return o
}

// nodePreview is Recognize's NODE: what the invite or the package names, and whether it replaces a node kept
// (RayImport.replaceQuestion).
func (s *server) nodePreview(ctx context.Context, text string) (*nikopb.NodePreview, error) {
	preview := &nikopb.NodePreview{}
	var nodeID, deviceID string
	if nikoray.IsInvite(text) {
		invite, err := nikoray.ParseInvite(text)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		preview.Invite, preview.Host, preview.DnsName = true, invite.Host, invite.DNSName
		preview.PinRequired, preview.Expires = invite.PinRequired, invite.Expires
		nodeID = invite.SPA.NodeID
	} else {
		r, err := nikoray.ParseDevice(text)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		preview.Host, preview.DnsName = r.Host, r.DNSName
		nodeID, deviceID = r.SPA.NodeID, r.DeviceID
	}
	// a store only where the caller has one: Recognize needs none
	if s.users.serves(ctx) {
		if u, err := s.users.user(ctx); err == nil {
			for _, kept := range u.store.Nodes() {
				if kept.Node.ID() != nodeID {
					continue
				}
				sameHost := strings.EqualFold(kept.Node.Host, preview.Host)
				if !(sameHost && deviceID == kept.Node.DeviceID) {
					preview.Replaces = true
					if !sameHost {
						preview.KnownHost = kept.Node.Host
					}
				}
			}
		}
	}
	return preview, nil
}

// failTask sets a task's result to an error's code and message.
func failTask(result *nikopb.TaskProgress, err error) {
	st := status.Convert(err)
	result.Code, result.Error = int32(st.Code()), st.Message()
}

// importNode is the import of an invite or a device package (RayImport.import): the node kept, then its first
// subscription fetched.
func (s *server) importNode(u *user, task, text, pin string, progress func(*nikopb.TaskProgress)) *nikopb.TaskProgress {
	result := &nikopb.TaskProgress{TaskId: task, Done: true}
	defer func() {
		u.feed.publish(&nikopb.Change{Kind: nikopb.Change_TASK, Task: proto.Clone(result).(*nikopb.TaskProgress)})
	}()
	var node *nikoray.Node
	if nikoray.IsInvite(text) {
		registered, line, err := s.register(u, task, text, pin, result, progress)
		if err != nil {
			failTask(result, err)
			return result
		}
		if registered == nil {
			return result // the PIN is asked for
		}
		node, result.Line = registered, line
	} else {
		r, err := nikoray.ParseDevice(text)
		if err != nil {
			failTask(result, status.Error(codes.InvalidArgument, err.Error()))
			return result
		}
		// a bot's package (integrations-v1) is not kept: it would replace this device's own at the node
		if node, err = u.store.ImportNode(r, nil, ""); err != nil {
			failTask(result, nodeStoreError(err))
			return result
		}
		result.Line = "node " + node.Host + " imported: " + strconv.Itoa(len(node.Services)) + " services"
	}
	result.NodeId = node.ID()
	if node.Subscription == nil {
		return result
	}
	if progress != nil {
		progress(&nikopb.TaskProgress{TaskId: task, Line: "fetching the subscription of " + node.Host, NodeId: node.ID()})
	}
	line, group, added, err := s.updateNode(s.users.context(), u, node.ID())
	result.GroupId, result.Ids = group, added
	if err != nil {
		// the node is kept: the error is the subscription's, tried again by the schedule
		failTask(result, err)
		result.Line += "\n" + result.Error
		return result
	}
	result.Line += "\n" + line
	return result
}

// nodeStoreError is a store's error of a node as its status.
func nodeStoreError(err error) error {
	var role *nikoray.IntegrationRoleError
	switch {
	case errors.As(err, &role):
		return status.Error(codes.FailedPrecondition, "the package is for an integration ("+role.Role+"), not for an app: it is not kept")
	case errors.Is(err, nikoray.ErrNoSubscription):
		return status.Error(codes.FailedPrecondition, "the package has no subscription, and the one kept for its node has: it is not kept")
	}
	return storeError(err)
}

// validPin: an invite's PIN is 6 digits.
func validPin(pin string) bool {
	if len(pin) != 6 {
		return false
	}
	for _, c := range pin {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// register registers this computer with an invite (RayApi.register): the node kept with its client key, the line
// for the user; nil and no error where the PIN is asked for (result.pin).
func (s *server) register(u *user, task, text, pin string, result *nikopb.TaskProgress,
	progress func(*nikopb.TaskProgress)) (*nikoray.Node, string, error) {
	invite, err := nikoray.ParseInvite(text)
	if err != nil {
		return nil, "", status.Error(codes.InvalidArgument, err.Error())
	}
	now := s.clock().Unix()
	// the node checks the expiry too; this only saves a pointless try
	if invite.Expires >= 1 && invite.Expires < now-120 {
		return nil, "", status.Error(codes.FailedPrecondition, "the invite for "+invite.Host+" expired: ask for a new one")
	}
	pin = strings.TrimSpace(pin)
	if pin != "" && !validPin(pin) {
		return nil, "", status.Error(codes.InvalidArgument, "the PIN is 6 digits")
	}
	if invite.PinRequired && pin == "" {
		result.Pin = &nikopb.PinNeeded{Host: invite.Host, Left: -1}
		failTask(result, status.Error(codes.FailedPrecondition, "the invite needs its PIN"))
		return nil, "", nil
	}
	// the client key is made and kept before the first try: a retry after an answer that was lost sends the same,
	// and the node answers it the same package within its window, instead of "the invite is used"
	identity, err := u.store.PendingIdentity(invite.InviteID, now, func() (nikoray.Identity, error) {
		made, err := s.newIdentity()
		return nikoray.Identity{Cert: made.Cert, Key: made.Key, Pin: made.Pin}, err
	})
	if err != nil {
		return nil, "", storeError(err)
	}
	spa, err := spaOptions(inviteSPA(invite))
	if err != nil {
		return nil, "", status.Error(codes.InvalidArgument, "the invite's SPA: "+err.Error())
	}
	request := rayapi.Invite{Host: invite.Host, SPA: spa, InviteID: invite.InviteID, PinCode: pin,
		Identity: &rayapi.Identity{Cert: identity.Cert, Key: identity.Key, Pin: identity.Pin}}
	// RCINV3: by the node's name, its host the address to fall back to (names-v1 §5)
	if invite.DNSName != "" {
		request.Host, request.Addrs = invite.DNSName, invite.Addrs
	}
	request.API.Port, request.API.Pin = invite.API.Port, invite.API.Pin
	// the owner's around the TUN, another user's to an address out there alone (others.go)
	dial := s.nodeDial(u)
	if err = dial.refusal(); err != nil {
		return nil, "", err
	}
	request.Lookup = dial.lookup
	if progress != nil {
		progress(&nikopb.TaskProgress{TaskId: task, Line: "registering at " + invite.Host})
	}
	ctx, cancel := context.WithTimeout(s.users.context(), 90*time.Second)
	defer cancel()
	registered, err := s.registerAt(ctx, request, dial.control)
	if err != nil {
		if refused := dial.refusal(); refused != nil {
			return nil, "", refused
		}
		var apiErr *rayapi.Error
		if errors.As(err, &apiErr) && apiErr.PinLeft != nil {
			// the node asks for the PIN (none sent, or a wrong one): it tells how many tries are left
			if *apiErr.PinLeft <= 0 {
				return nil, "", status.Error(codes.PermissionDenied,
					"the invite was withdrawn after wrong PINs: ask for a new one")
			}
			result.Pin = &nikopb.PinNeeded{Host: invite.Host, Left: int32(*apiErr.PinLeft), Wrong: pin != ""}
			failTask(result, status.Error(codes.FailedPrecondition, "the invite needs its PIN"))
			return nil, "", nil
		}
		return nil, "", registerError(err)
	}
	role, err := nikoray.AppRole(registered.Role)
	if err != nil {
		// the invite is used: its key is of no further use
		_ = u.store.ForgetPending(invite.InviteID)
		return nil, "", nodeStoreError(err)
	}
	r, err := nikoray.ParseDevice(registered.Bundle)
	if err != nil {
		return nil, "", status.Error(codes.Internal, "the node's package: "+err.Error())
	}
	// the channel is pinned to the invite's node; its package may name a new address (a moved node): that is kept
	if r.SPA.NodeID != invite.SPA.NodeID {
		_ = u.store.ForgetPending(invite.InviteID)
		return nil, "", status.Error(codes.FailedPrecondition, "the node answered with a package of another node; "+
			"the invite is used: ask the administrator to revoke this device")
	}
	kept := &nikoray.Identity{Cert: registered.Identity.Cert, Key: registered.Identity.Key,
		Pin: registered.Identity.Pin, CreatedAt: now}
	// kept, the pending key forgotten in the same write: until then a retry sends the same key and gets the same
	// package
	node, err := u.store.ImportNode(r, kept, invite.InviteID)
	if errors.Is(err, nikoray.ErrNotForApp) || errors.Is(err, nikoray.ErrNoSubscription) {
		_ = u.store.ForgetPending(invite.InviteID)
	}
	if err != nil {
		return nil, "", nodeStoreError(err)
	}
	return node, "registered at " + node.Host + " as " + role, nil
}

// registerError is a failed registration as its status (RayImport.failure); the invite's key never in it.
func registerError(err error) error {
	var apiErr *rayapi.Error
	switch {
	case errors.As(err, &apiErr) && apiErr.InviteRole != "":
		return status.Error(codes.FailedPrecondition, "the invite is for an integration ("+apiErr.InviteRole+
			"), not for an app: it is still unused")
	case errors.As(err, &apiErr) && apiErr.Code == "not_found":
		// used, expired, revoked, a wrong key, or the clock off by more than 2 minutes
		return status.Error(codes.NotFound, "the node refused the invite: it is used, expired or revoked, or this "+
			"computer's clock is off by more than 2 minutes")
	case errors.As(err, &apiErr):
		return status.Error(codes.FailedPrecondition, "the node refused the registration: "+apiErr.Code)
	case errors.Is(err, rayapi.ErrAnswerLost):
		return status.Error(codes.Unavailable, "the registration reached the node but its answer was lost: import "+
			"the invite again within 15 minutes, the node answers the same")
	case errors.Is(err, rayapi.ErrNoAnswer):
		return status.Error(codes.Unavailable, "the node did not answer; a clock off by more than 30 seconds is a "+
			"likely cause")
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "the daemon stops")
	}
	return status.Error(codes.Unavailable, "the registration failed: "+err.Error())
}

// refused: the node itself refused this device or proved to hold other keys (RaySubscription.refused); a retry
// cannot fix it, a new invite is needed. A pin mismatch is not one: any TLS middlebox causes it.
func refused(err error) bool {
	if errors.Is(err, raysub.ErrNotFound) {
		return true
	}
	m := err.Error()
	return strings.Contains(m, "signature does not verify") || strings.Contains(m, "signed for another node")
}

// retryAfter is RaySubscription.retryAfter: after a fetch the node did not answer, or whose answer broke off, 15
// minutes doubling to 6 hours for each failure in a row; 6 hours after another.
func retryAfter(err error, failures int) int64 {
	if errors.Is(err, raysub.ErrNoAnswer) || errors.Is(err, raysub.ErrBroken) {
		return min(int64(noAnswerRetry)<<min(max(failures-1, 0), 5), maxRetry)
	}
	return maxRetry
}

// busyWait is the wait before a node that answered busy (raysub.BusyError, 429) is asked again, without its spread
// (RaySubscription.busyBase): the Retry-After it told, 15 minutes of it at most, or a minute doubling for each busy
// answer in a row to an hour (row counts this one: 60 s, 2, 4, 8, 16, 32, 60 min), whichever is longer. A node that
// keeps saying busy is asked ever more rarely, whatever it says.
func busyWait(told time.Duration, row int) int64 {
	word := min(max(int64(told/time.Second), 0), maxBusyWord)
	return max(word, min(int64(minBusyRetry)<<min(max(row-1, 0), 6), maxBusyRetry))
}

// about is a wait as a line says it: seconds under two minutes, minutes from there.
func about(seconds int64) string {
	if seconds < 120 {
		return strconv.FormatInt(seconds, 10) + " s"
	}
	return strconv.FormatInt(seconds/60, 10) + " min"
}

// jitter is a moment within d after now: each device of a node at its own (Jitter.upTo).
func jitter(d int64) int64 {
	if d <= 0 {
		return 0
	}
	return rand.Int64N(d)
}

// busyLine starts the message of a busy node's status: nikoctl tells it by this from another RESOURCE_EXHAUSTED.
const busyLine = "the node is busy"

// busyError is a busy node's answer as its status, wait the seconds before it is asked again: not a failure, the
// node paces this device's requests, and the schedule asks again by itself.
func busyError(wait int64) error {
	return status.Error(codes.ResourceExhausted, busyLine+": its subscription is asked for again in about "+about(wait))
}

// fetchError is a failed fetch as its status (a busy node's answer is busyError's).
func fetchError(err error) error {
	switch {
	case errors.Is(err, raysub.ErrNotFound):
		return status.Error(codes.PermissionDenied, "the node does not know this device (revoked, disabled or "+
			"another key): import a new invite")
	case refused(err):
		return status.Error(codes.PermissionDenied, "the node's subscription is not signed by its keys: import a "+
			"new invite")
	case errors.Is(err, raysub.ErrNoAnswer):
		return status.Error(codes.Unavailable, "the node did not answer; a clock off by more than 30 seconds is a "+
			"likely cause")
	case errors.Is(err, raysub.ErrBroken):
		// the knock was taken and the TLS completed: not the clock
		return status.Error(codes.Unavailable, "the node's answer broke off: the connection to it failed after it "+
			"was made")
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "the daemon stops")
	}
	return status.Error(codes.Unavailable, err.Error())
}

// lanChoice is when the user last chose to show this computer on the node's LAN or to hide it, 0 for never and for no node.
func lanChoice(u *user, id string) int64 {
	node, err := u.store.Node(id)
	if err != nil {
		return 0
	}
	return node.LANShowAt
}

// updateNode fetches a node's subscription and stores it (RaySubscription.refresh): the line for the user, the group
// and the profiles added. A failure plans a retry, a refusal stops the schedule.
func (s *server) updateNode(ctx context.Context, u *user, id string) (string, int64, []int64, error) {
	if !u.nodes.start(id) {
		return "", 0, nil, status.Error(codes.Aborted, "an update of this node runs already")
	}
	u.feed.publish(&nikopb.Change{Kind: nikopb.Change_NODES})
	chosen := lanChoice(u, id)
	line, group, added, err := s.updateNodeLocked(ctx, u, id)
	u.nodes.done(id, err)
	if now := lanChoice(u, id); now != 0 && now != chosen {
		// shown or hidden while this one was under way: the node has not heard it, and the user's own update was refused
		// for this one
		s.background.Go(func() {
			s.nodeTask(u, "node-"+strconv.FormatUint(s.users.tasks.Add(1), 10), id, nil)
		})
	}
	if err == nil {
		// the rules it brought, or no longer brings, and the lists they stand on (noderules.go)
		s.syncRulesSoon(u, id)
		// the devices on its LAN, or no longer on it (lan.go)
		s.applyLANSoon(u)
		// and the device's client key, once it is old (nodeadmin.go)
		s.rotateSoon(u, id)
	}
	u.feed.publish(&nikopb.Change{Kind: nikopb.Change_NODES})
	return line, group, added, err
}

// nodeRequest is the request of a node's subscription, and of the lists its port serves beside it (noderules.go), with
// the dial that carries it; an error is a status.
func (s *server) nodeRequest(u *user, node *nikoray.Node) (raysub.Request, *nodeDial, error) {
	info := node.Subscription
	if info == nil {
		return raysub.Request{}, nil, status.Error(codes.FailedPrecondition, "the node's registration has no subscription")
	}
	spa, err := spaOptions(node.SPAJSON())
	if err != nil {
		return raysub.Request{}, nil, status.Error(codes.Internal, "the node's SPA: "+err.Error())
	}
	// the owner's around the TUN, another user's to an address out there alone (others.go)
	dial := s.nodeDial(u)
	if err = dial.refusal(); err != nil {
		return raysub.Request{}, nil, err
	}
	request := raysub.Request{Host: node.Host, Port: info.Port, Pin: info.Pin, DeviceID: node.DeviceID,
		NodeID: node.ID(), Ed25519: info.Ed25519, MLDSA65: info.MLDSA65, SPA: spa, LastSeq: node.SubSeq,
		Control: dial.control, Lookup: dial.lookup}
	// names-v1 §5 p. 7: by the node's name with its addresses to fall back to, or by its host
	if name := node.ReachName(); name != "" {
		request.Host, request.Addrs = name, node.KnownAddrs()
	}
	// lan-v1 §1.1: the user's choice, once made; without it the node keeps what it has
	if node.LANShow != nil {
		request.LAN = "off"
		if *node.LANShow {
			request.LAN = "on"
		}
	}
	return request, dial, nil
}

// relayRequests are a request to the node through each of its relays (RaySubscription.viaRelay): the request's host and
// SPA the relay's, the node's pin and signatures; a relay forwards the subscription's port (relay-v1 §2).
func relayRequests(node *nikoray.Node, request raysub.Request) ([]raysub.Request, error) {
	var requests []raysub.Request
	for i := range node.Relays {
		relay := &node.Relays[i]
		options, err := node.RelaySPAJSON(relay)
		if err != nil {
			return nil, err
		}
		through := request
		if through.SPA, err = spaOptions(options); err != nil {
			return nil, err
		}
		// the relay by its address: the node's own addresses are not the relay's
		through.Host, through.Addrs = relay.Host, nil
		requests = append(requests, through)
	}
	return requests, nil
}

const (
	// fetchTime bounds a fetch of a subscription one way, directly or through one relay
	fetchTime = 90 * time.Second
	// fetchAnyTime bounds all the ways together: the watchdog waits for them, and tests nothing meanwhile
	fetchAnyTime = 3 * time.Minute
)

// fetchShare is the time of a fetch one way with ways of all not tried yet, this one with them, and left for them all: an
// equal part, and half for the direct one, whose server may ask to wait (RaySubscription.appFile).
func fetchShare(left time.Duration, ways, all int) time.Duration {
	share := left / time.Duration(max(ways, 1))
	if ways == all {
		share = max(share, left/2)
	}
	return min(share, fetchTime)
}

// fetchAnyWay is RaySubscription.fetchDirectOrViaRelay: the subscription directly, then through the node's relays while
// the node does not answer. A refusal and busy are the node's own answer, which a relay would only repeat; an answer
// that broke off is asked through each relay once, as a closed port is.
func (s *server) fetchAnyWay(ctx context.Context, u *user, node *nikoray.Node, request raysub.Request) (*raysub.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchAnyTime)
	defer cancel()
	// the ways not tried yet share what is left, so that silent ones leave the last its part
	ways := 1 + len(node.Relays)
	fetch := func(request raysub.Request) (*raysub.Result, error) {
		within := fetchTime
		if deadline, bounded := ctx.Deadline(); bounded {
			within = fetchShare(time.Until(deadline), ways, 1+len(node.Relays))
		}
		ways--
		ctx, cancel := context.WithTimeout(ctx, within)
		defer cancel()
		return s.fetch(ctx, request)
	}
	answered := func(err error) bool {
		var busy *raysub.BusyError
		return err == nil || refused(err) || errors.As(err, &busy)
	}
	fetched, err := fetch(request)
	if answered(err) || len(node.Relays) == 0 {
		return fetched, err
	}
	through, failed := relayRequests(node, request)
	if failed != nil {
		s.sayOf(u, log.LevelWarn, node.DisplayName()+": its relays: "+failed.Error())
		return nil, err
	}
	for i, request := range through {
		if ctx.Err() != nil {
			break
		}
		fetched, errThrough := fetch(request)
		if answered(errThrough) {
			s.sayOf(u, log.LevelInfo, node.DisplayName()+": the subscription through the relay "+node.Relays[i].ID+
				" (directly: "+errorText(err.Error())+")")
			return fetched, errThrough
		}
		s.sayOf(u, log.LevelWarn, node.DisplayName()+": the subscription through the relay "+node.Relays[i].ID+": "+
			errorText(errThrough.Error()))
	}
	return nil, err
}

func (s *server) updateNodeLocked(ctx context.Context, u *user, id string) (string, int64, []int64, error) {
	node, err := u.store.Node(id)
	if err != nil {
		return "", 0, nil, storeError(err)
	}
	request, dial, err := s.nodeRequest(u, node)
	if err != nil {
		return "", node.GroupID, nil, err
	}
	fetched, err := s.fetchAnyWay(ctx, u, node, request)
	now := s.clock().Unix()
	// the registration this fetch is of: a node deleted and added again, or registered anew, meanwhile is another
	// device of it, and this fetch's answer is not that device's
	device := node.DeviceID
	if refused := dial.refusal(); err != nil && refused != nil {
		// not the node's failure: nothing was sent, no retry is planned by it
		return "", node.GroupID, nil, refused
	}
	var busy *raysub.BusyError
	// its busy answers in a row: this one more, or none after another outcome
	row := u.nodes.answered(id, errors.As(err, &busy))
	if busy != nil {
		wait := busyWait(busy.RetryAfter, row)
		_, _ = u.store.UpdateNode(id, func(n *nikoray.Node) bool {
			if n.DeviceID != device {
				return false
			}
			// not a failure: those in a row stay as they are. Never before the node's own time (the 15 minutes of
			// it that count), each device at its own moment after it
			n.RefreshAt = now + wait + jitter(wait/2)
			return true
		})
		return "", node.GroupID, nil, busyError(wait)
	}
	if err != nil {
		_, _ = u.store.UpdateNode(id, func(n *nikoray.Node) bool {
			if n.DeviceID != device {
				return false
			}
			n.FailedFetches++
			if refused(err) {
				n.RefreshAt = nikoray.Stopped
				// the node no longer knows this device: its LAN goes with it (lan-v1 §5)
				n.LAN, n.LANPrevious = nil, nil
			} else {
				delay := retryAfter(err, n.FailedFetches)
				n.RefreshAt = now + delay - delay/10 + jitter(delay/5)
				if n.LANShowAt != node.LANShowAt {
					// shown or hidden meanwhile: the node has not heard it
					n.RefreshAt = now
				}
			}
			return true
		})
		return "", node.GroupID, nil, fetchError(err)
	}
	payload, err := json.Marshal(fetched.Payload)
	if err != nil {
		return "", node.GroupID, nil, status.Error(codes.Internal, err.Error())
	}
	skew := fetched.ClockSkew
	nodeNow := now + skew
	// a subscription the node signed but this daemon cannot take: the next try as late as a failed fetch's last, not
	// every minAutoRetry (a full knock, TLS and a fetch of up to 4 MiB each time)
	unusable := func(failure error) (string, int64, []int64, error) {
		_, _ = u.store.UpdateNode(id, func(n *nikoray.Node) bool {
			if n.DeviceID != device {
				return false
			}
			n.RefreshAt = now + maxRetry - maxRetry/10 + jitter(maxRetry/5)
			return true
		})
		return "", node.GroupID, nil, failure
	}
	parsed, err := nikoray.Parse(payload, node.Kinds(), nodeNow, nikofmt.DefaultSettings)
	if err != nil {
		return unusable(status.Error(codes.InvalidArgument, err.Error()))
	}
	if len(parsed.Rows) > maxImport {
		return unusable(errOverImport)
	}
	next, err := nikoray.NextRefresh(payload, nodeNow)
	if err != nil {
		return unusable(status.Error(codes.InvalidArgument, "the subscription's times: "+err.Error()))
	}
	// a moment every device of the node shares (a rotation's from): each fetches within 15 minutes after it
	planned := max(now+60, next-skew)
	refreshAt := planned
	if planned > now+120 {
		refreshAt += jitter(15 * 60)
	}
	subExpires := fetched.Payload.Expires - skew
	seq := fetched.Payload.Seq
	record := func(n *nikoray.Node) {
		n.RefreshAt, n.ClockSkew, n.FailedFetches = refreshAt, skew, 0
		n.SubUpdatedAt, n.SubExpires = now, subExpires
		n.Traffic, n.Note, n.Client, n.Attest = parsed.Traffic, parsed.Note, parsed.Client, parsed.Attest
		// lan-v1: with this computer shown, sooner than planned: a revoked device leaves the list then
		n.LANPrevious = n.NextLANPrevious(parsed.LAN, now)
		n.LAN = parsed.LAN
		n.RefreshAt = min(n.RefreshAt, n.LANRefreshBy(now))
		if n.LANShowAt != node.LANShowAt {
			// chosen anew while this answer was on its way: the node has not heard it
			n.RefreshAt = now
		}
	}
	// the user's traffic used up, or this version refused (client-min-v1 §4): no profiles until then, the rows and
	// the selection stay as they are; only what the card shows and the next fetch change
	if parsed.Traffic != nil && parsed.Traffic.Exhausted || parsed.Client != nil && parsed.Client.Refused {
		_, err = u.store.UpdateNode(id, func(n *nikoray.Node) bool {
			if seq < n.SubSeq || n.DeviceID != device {
				return false
			}
			n.SubSeq = seq
			record(n)
			// a version refused still gets the relays, the way to update
			if parsed.Client != nil && parsed.Client.Refused {
				n.Relays = parsed.Relays
			}
			return true
		})
		if err != nil {
			return "", node.GroupID, nil, storeError(err)
		}
		if parsed.Client != nil && parsed.Client.Refused {
			return node.DisplayName() + ": the node requires Niko " + parsed.Client.Min["niko"] + " or later", node.GroupID, nil, nil
		}
		return node.DisplayName() + ": the traffic is used up", node.GroupID, nil, nil
	}
	links := map[string]nikoray.Links{}
	for _, row := range parsed.Rows {
		links[row.Key] = row.Links
	}
	applied, err := u.store.ApplyNodeRows(id, device, seq, parsed.Rows, func(n *nikoray.Node) {
		record(n)
		n.Links, n.DoH, n.DoHPins, n.Name = links, parsed.DoH, parsed.DoHPins, parsed.Name
		n.SPACarriers, n.SPAVersions = parsed.Carriers, parsed.SPAVersions
		n.Speed, n.Probe, n.Relays = parsed.Speed, parsed.Probe, parsed.Relays
		// rules-v1 §5: the subscription's rules as signed, gone with a subscription that has none
		n.Rules = parsed.Rules
		// names-v1: the subscription's name and addresses; a node rolled back before v0.34.0 sends none, and the
		// package's are kept (§8)
		if parsed.DNSName != "" {
			n.DNSName = parsed.DNSName
		}
		n.SubAddrs = parsed.Addrs
	})
	if err != nil {
		return "", node.GroupID, nil, storeError(err)
	}
	if applied.Stale {
		return node.DisplayName() + ": nothing taken: a newer subscription is kept already, or the node was registered anew", node.GroupID, nil, nil
	}
	line := nikoray.GroupName(node.Host, parsed.Name) + ": " + strconv.Itoa(len(parsed.Rows)) + " profiles"
	if parsed.Skipped > 0 {
		line += ", " + strconv.Itoa(parsed.Skipped) + " skipped"
	}
	if skew > clockOff || skew < -clockOff {
		line += fmt.Sprintf("; this computer's clock is off by %d s from the node's: set it right, SPA fails past 30 s", skew)
	}
	return line, applied.Group, applied.Added, nil
}

// nodeTask runs a node's update as a task to its end and tells its result to the user's watchers.
func (s *server) nodeTask(u *user, task, id string, progress func(*nikopb.TaskProgress)) *nikopb.TaskProgress {
	result := &nikopb.TaskProgress{TaskId: task, Done: true, NodeId: id}
	if progress != nil {
		progress(&nikopb.TaskProgress{TaskId: task, Line: "updating node " + id, NodeId: id})
	}
	line, group, added, err := s.updateNode(s.users.context(), u, id)
	result.Line, result.GroupId, result.Ids = line, group, added
	if err != nil {
		failTask(result, err)
	}
	u.feed.publish(&nikopb.Change{Kind: nikopb.Change_TASK, Task: proto.Clone(result).(*nikopb.TaskProgress)})
	return result
}

// nodeOfGroup is the node whose group a group is, "" for none.
func nodeOfGroup(u *user, group int64) string {
	for _, g := range u.store.Groups() {
		if g.ID == group {
			return g.Node
		}
	}
	return ""
}

// autoNodes is the timed update of every open store's nodes (RaySubscription.RefreshTask): each with a subscription
// whose next update is due, or was never planned; none the node refused.
func (s *server) autoNodes(now time.Time) {
	for _, u := range s.users.opened() {
		// another user's than the owner's wait for the owner's core to stop (others.go)
		if !s.owns(u) && s.coreRuns() {
			continue
		}
		for _, kept := range u.store.Nodes() {
			n := kept.Node
			if kept.Unreadable || n.Subscription == nil || n.RefreshAt == nikoray.Stopped || n.RefreshAt > now.Unix() {
				continue
			}
			least := minAutoRetry
			if n.LANAsks(now.Unix()) {
				// lan-v1 §5: asked again a minute after; less a little, for a tick that comes early
				least = time.Minute - 5*time.Second
			}
			if !u.nodes.due(n.ID(), now, least) {
				continue
			}
			task := "node-" + strconv.FormatUint(s.users.tasks.Add(1), 10)
			go func(id string) {
				if result := s.nodeTask(u, task, id, nil); result.Code != 0 {
					// a rotation due now still happens, from what the last subscription carried
					s.applyDue(u, id)
				}
			}(n.ID())
		}
	}
}

// nodeProto is a node as ListNodes gives it: never its keys.
func nodeProto(u *user, kept nikostore.StoredNode, profiles map[int64]int, now int64) *nikopb.Node {
	n := kept.Node
	updating, lastError := u.nodes.state(n.ID())
	p := &nikopb.Node{Id: n.ID(), Host: n.Host, Name: n.DisplayName(), Note: n.Note, GroupId: n.GroupID,
		Profiles: int32(profiles[n.GroupID]), DnsName: n.DNSName, Admin: n.API != nil && n.Identity != nil,
		Subscription: n.Subscription != nil, Updated: n.SubUpdatedAt, Expires: n.SubExpires,
		Refused: n.RefreshAt == nikoray.Stopped, Failed: int32(n.FailedFetches), Error: lastError,
		ClockSkew: n.ClockSkew, Updating: updating, Unreadable: kept.Unreadable,
		ProvenOnly: n.Attest.On() && n.Attest.UnattestedDeny(), Lan: lanProto(u, n, now)}
	if n.RefreshAt > 0 {
		p.NextUpdate = n.RefreshAt
	}
	if t := n.Traffic; t != nil {
		p.Traffic = &nikopb.NodeTraffic{Used: t.Used, Limit: t.Limit, Since: t.Since, Reset_: t.Reset,
			Exhausted: t.Exhausted, NearLimit: t.NearLimit()}
	}
	if c := n.Client; c != nil {
		p.MinVersion, p.RefusedVersion = c.Min["niko"], c.Refused
	}
	return p
}

func (s *server) ListNodes(ctx context.Context, _ *nikopb.Empty) (*nikopb.NodeList, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	profiles := map[int64]int{}
	for _, g := range u.store.Groups() {
		profiles[g.ID] = g.Profiles
	}
	list := &nikopb.NodeList{}
	_, differ := s.lanDiffers(u)
	for _, kept := range u.store.Nodes() {
		node := nodeProto(u, kept, profiles, s.clock().Unix())
		if node.Lan != nil {
			node.Lan.RestartNeeded = differ && u.lanWaits()
		}
		list.Nodes = append(list.Nodes, node)
	}
	return list, nil
}

func (s *server) DeleteNode(ctx context.Context, request *nikopb.NodeId) (*nikopb.Empty, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	if err = u.store.DeleteNode(request.Id); err != nil {
		return nil, storeError(err)
	}
	// its key out of the core: a core that runs with it knocks no more once it starts again
	s.retainDeviceKeys()
	s.forgetRulesSoon(u)
	s.applyLANSoon(u)
	return &nikopb.Empty{}, nil
}

func init() {
	// dnsauth of the DNS tunnels (dnstt's and masterdnsvpn's auth.device_key_ref) signs with the node's device key,
	// which the core takes by the same reference as the knock's SPA v2 (knock.DeviceKey); without a resolver the
	// core refuses the outbound ("dnsauth: no resolver for device_key_ref"). libcore's root package sets it so for the
	// app (box_dnstt.go), but nikod imports libcore's subpackages only: here, once, not per core, since a core is
	// built while another runs. The key is the daemon's owner's alone (keys.go).
	dnsttTransport.DeviceKeys = ownersKey
}

// deviceKeys hands the core the device keys of a user's nodes by their references (RayNodes.prepareDeviceKey): the
// knock and the DNS tunnels' dnsauth take them so, and the keys never enter a config. The keys of nodes the store
// has no more go.
//
// The core's keys are one map for the process, and a key is found by its reference alone: the daemon's owner's
// keys alone are in it (keys.go). A user who does not own the daemon hands nothing here, whatever becomes of its
// Connect: the daemon checks its owner in the start itself (Host.StartService), and a caller it accepts gets its
// keys there, when the core is built (guardKeys). Each user's references are in a space of its own (user.keySpace,
// nikoray's Node.KeySpace: raycontrol:<sha256 of the user's id>:<node>:<device>), so a node that gave two users of
// this computer one device (a node of one of them can give any node and device id) gives two references, and a
// config kept by one owner names no key of the next.
func (s *server) deviceKeys(u *user, nodes []nikoray.Node) {
	keysMu.Lock()
	defer keysMu.Unlock()
	// the owner's, as its store has them (nodes, where u is the owner); no one else's
	s.ownerKeysLocked()
}

// keysMu orders the changes of the core's device keys.
var keysMu sync.Mutex

// restoreKeys hands the core the device keys of the nodes in the store of the daemon's owner, from the store as it is
// on the disk. A daemon started with its core running before (boxdd's start options was_running) starts that core
// again with the config the owner's last start kept (boxdd's restore), before any call of NikoService: the keys,
// which Connect hands the core beside the config, were not in this process yet, and the knock refused the outbound
// ("spa_v2: no device key for raycontrol:…"). The service is made before the daemon serves and restores
// (boxdd.Service.New), so the keys are there first.
//
// The owner is boxdd's (owner.json in its working directory, the user of the last start), the store that user's
// (dirOf); none, or no store of the owner, hands nothing, and a restore that needs no key goes on as before. The store
// is read here as a call of its user reads it: on Linux the files root's alone (0600), on Windows the secrets sealed
// by DPAPI in the daemon's own context (nikostore's seal_windows.go: SYSTEM's for the service, its machine key), not
// the user's, so they open at boot before anyone logs on. A node sealed on another machine or by another account opens
// nowhere here (StoredNode.Unreadable): its key is not handed, its knock is refused as before, and the core that
// needs it is not restored (boxdd logs the restore's error) until the owner imports a new invite; Connect says so.
// Only the owner's store is read: the restored config is that user's, and no other user's key enters the core
// before that user's own Connect.
func (s *server) restoreKeys() error {
	data, err := os.ReadFile(filepath.Join(s.users.root, "owner.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var owner struct {
		UserID string `json:"user_id"`
	}
	if err = json.Unmarshal(data, &owner); err != nil {
		return fmt.Errorf("owner.json: %w", err)
	}
	if owner.UserID == "" {
		return nil
	}
	dir := s.users.dirOf(owner.UserID)
	if _, err = os.Stat(filepath.Join(dir, "store.json")); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	u, err := s.users.openDir(dir)
	if err != nil {
		return err
	}
	var nodes []nikoray.Node
	var sealed []string
	for _, kept := range u.store.Nodes() {
		if kept.Unreadable {
			sealed = append(sealed, kept.Node.ID())
		} else {
			nodes = append(nodes, *kept.Node)
		}
	}
	s.deviceKeys(u, nodes)
	// the restored config is the one the owner's last Connect kept: of a build before the users' key spaces, its
	// references have none. The owner's keys stand under those too until its next Connect (dropRestoredRefs); only
	// the owner's store is open yet, so no other user's reference is there to meet them
	s.restoreRefs(u, nodes)
	if len(sealed) > 0 {
		return fmt.Errorf("nodes sealed on another machine, no key to knock with until a new invite: %s",
			strings.Join(sealed, ", "))
	}
	return nil
}

// retainDeviceKeys drops from the core the device keys of nodes the owner's store keeps no more, and any that are
// not the owner's.
func (s *server) retainDeviceKeys() {
	keysMu.Lock()
	defer keysMu.Unlock()
	s.ownerKeysLocked()
}

// restoreRefs hands the owner's keys under the references of no space as well, for the config the daemon restores
// (restoreKeys).
func (s *server) restoreRefs(u *user, nodes []nikoray.Node) {
	keysMu.Lock()
	defer keysMu.Unlock()
	s.restored = u
	for _, n := range nodes {
		n.KeySpace = ""
		if n.DeviceKey != "" {
			knock.SetDeviceKey(n.KeyRef(), n.DeviceKey)
		}
	}
}

// dropRestoredRefs: the restored owner's core runs a config of its space now; its references of none go.
func (s *server) dropRestoredRefs(u *user) {
	keysMu.Lock()
	defer keysMu.Unlock()
	if s.restored != nil && s.restored == u {
		s.restored = nil
		s.ownerKeysLocked()
	}
}
