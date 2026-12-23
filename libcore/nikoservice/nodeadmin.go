package nikoservice

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"libcore/nikopb"
	"libcore/nikoray"
	"libcore/rayapi"

	"github.com/sagernet/sing-box/log"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The remote API of a node this computer administers (raycontrol's api-v1, docs/design/desktop-1710.md part II), as the
// app's RayApi.kt calls it: the window names a method and gives its message in JSON, the daemon knocks and asks with the
// device's keys, which never leave it.

const (
	// adminTime bounds a call, the app's (RaycontrolApiCall)
	adminTime = 90 * time.Second
	// maxAdminBody is the largest request: the node's own messages are far below
	maxAdminBody = 1 << 20
	// rotateAfter is the age of a client key at which the device moves to a new one (RayApi.ROTATE_AFTER_S)
	rotateAfter = 90 * 24 * time.Hour
)

// adminMethods are the methods the window may call: what the app's admin mode calls (ui/admin), but ExportUser, whose
// answer is a user's working links. Those the node takes on its own socket alone are not here either.
var adminMethods = map[string]string{
	// the device itself
	"GetSelf": rayapi.DeviceService,
	// users
	"ListUsers": rayapi.NodeService, "CreateUser": rayapi.NodeService, "DeleteUser": rayapi.NodeService,
	"SetUserEnabled": rayapi.NodeService, "SetUserServices": rayapi.NodeService, "RenewUser": rayapi.NodeService,
	"SetUserTraffic": rayapi.NodeService, "SetUserExpiry": rayapi.NodeService,
	// devices
	"ListDevices": rayapi.NodeService, "CreateInvite": rayapi.NodeService, "RevokeDevice": rayapi.NodeService,
	// services
	"ListServices": rayapi.NodeService, "CreateService": rayapi.NodeService, "DeleteService": rayapi.NodeService,
	"SetServiceEnabled": rayapi.NodeService, "SetServiceOption": rayapi.NodeService, "RotateService": rayapi.NodeService,
	// DNS
	"GetDNS": rayapi.NodeService, "SetDNSProvider": rayapi.NodeService, "SyncDNS": rayapi.NodeService,
	"RemoveDNS": rayapi.NodeService, "CheckDNSZones": rayapi.NodeService,
	// the node
	"GetStatus": rayapi.NodeService, "GetPorts": rayapi.NodeService, "GetMetrics": rayapi.NodeService,
	"GetSummary": rayapi.NodeService, "SetSummary": rayapi.NodeService, "ListAudit": rayapi.NodeService,
	"SetNodeName": rayapi.NodeService, "SetNodeNote": rayapi.NodeService,
	// access, relays, the apps' mirror
	"GetAdminAccess": rayapi.NodeService, "SetAdminAccess": rayapi.NodeService, "ListRelays": rayapi.NodeService,
	"SetRelayAccess": rayapi.NodeService, "GetAppMirror": rayapi.NodeService, "SetAppMirror": rayapi.NodeService,
	// updates
	"StartUpdate": rayapi.NodeService, "GetUpdateStatus": rayapi.NodeService, "StartApply": rayapi.NodeService,
	"GetApplyStatus": rayapi.NodeService,
	// app-attest
	"GetAttest": rayapi.NodeService, "SetAttest": rayapi.NodeService, "ListAttestedDevices": rayapi.NodeService,
}

var errNotAdmin = status.Error(codes.FailedPrecondition, "this computer is not an admin device of the node")

// adminEndpoint is the node's remote API with one of the device's client keys, and the dial that carries it.
func (s *server) adminEndpoint(u *user, node *nikoray.Node, identity *nikoray.Identity) (rayapi.Endpoint, *nodeDial, error) {
	if node.API == nil || identity == nil {
		return rayapi.Endpoint{}, nil, errNotAdmin
	}
	spa, err := spaOptions(node.SPAJSON())
	if err != nil {
		return rayapi.Endpoint{}, nil, status.Error(codes.Internal, "the node's SPA: "+err.Error())
	}
	// the owner's around the TUN, another user's to an address out there alone (others.go)
	dial := s.nodeDial(u)
	if err = dial.refusal(); err != nil {
		return rayapi.Endpoint{}, nil, err
	}
	e := rayapi.Endpoint{Host: node.Host, Port: node.API.Port, Pin: node.API.Pin, SPA: spa,
		Identity: rayapi.Identity{Cert: identity.Cert, Key: identity.Key, Pin: identity.Pin},
		Control:  dial.control, Lookup: dial.lookup}
	// names-v1 §5 p. 7: by the node's name with its addresses to fall back to, or by its host
	if name := node.ReachName(); name != "" {
		e.Host, e.Addrs = name, node.KnownAddrs()
	}
	return e, dial, nil
}

// unauthenticated: the node does not know the client key. It has done nothing of what was asked.
func unauthenticated(err error) bool {
	var refused *rayapi.Error
	return errors.As(err, &refused) && refused.Code == "unauthenticated"
}

// callAdmin makes one call of the node's API with the device's client key. A rotation whose answer was lost left the
// node on the pending key: refused as unauthenticated, that key is tried, and kept if it works (RayApi.call). A
// refusal of the daemon's own is a status.
func (s *server) callAdmin(ctx context.Context, u *user, id, method string, body []byte) ([]byte, error) {
	call := s.callNode
	if call == nil {
		call = rayapi.Call
	}
	node, err := u.store.Node(id)
	if err != nil {
		return nil, storeError(err)
	}
	with := func(identity *nikoray.Identity) ([]byte, error) {
		e, dial, err := s.adminEndpoint(u, node, identity)
		if err != nil {
			return nil, err
		}
		answer, err := call(ctx, e, method, body)
		if err != nil {
			if refused := dial.refusal(); refused != nil {
				return nil, refused
			}
		}
		return answer, err
	}
	answer, err := with(node.Identity)
	if !unauthenticated(err) {
		return answer, err
	}
	// as stored now: a rotation may have ended since
	tried := node.Identity
	if now, stored := u.store.Node(id); stored == nil {
		node = now
	}
	next := node.IdentityNext
	if node.Identity != nil && tried != nil && node.Identity.Pin != tried.Pin {
		next = node.Identity
	}
	if next == nil {
		return nil, err
	}
	if answer, again := with(next); !unauthenticated(again) {
		var refused *rayapi.Error
		if again == nil || errors.As(again, &refused) {
			// the node knew the key
			s.takeIdentity(u, id, next.Pin)
		}
		return answer, again
	}
	return nil, err
}

// takeIdentity makes the device's pending client key its own, where it is still that one.
func (s *server) takeIdentity(u *user, id, pin string) {
	_, err := u.store.UpdateNode(id, func(n *nikoray.Node) bool {
		if n.IdentityNext == nil || n.IdentityNext.Pin != pin {
			return false
		}
		n.Identity, n.IdentityNext = n.IdentityNext, nil
		return true
	})
	if err != nil && s.slip.say != nil {
		s.slip.say(log.LevelWarn, "a node's new client key is not kept as its own: "+err.Error())
	}
}

// rotateIfDue moves an admin device to a new client key once the one it has is rotateAfter old (api-v1 §6,
// RayApi.rotateIfDue), after an update of the node's subscription. The new key is stored before the node switches to
// it: an answer that is lost leaves it pending, and the next call finds which of the two the node knows.
func (s *server) rotateIfDue(ctx context.Context, u *user, id string) error {
	node, err := u.store.Node(id)
	if err != nil || node.API == nil || node.Identity == nil ||
		s.clock().Unix()-node.Identity.CreatedAt < int64(rotateAfter/time.Second) {
		return nil
	}
	next := node.IdentityNext
	if next == nil {
		made, err := s.newIdentity()
		if err != nil {
			return err
		}
		next = &nikoray.Identity{Cert: made.Cert, Key: made.Key, Pin: made.Pin, CreatedAt: s.clock().Unix()}
		kept, err := u.store.UpdateNode(id, func(n *nikoray.Node) bool {
			if n.IdentityNext != nil || n.Identity == nil || n.Identity.Pin != node.Identity.Pin {
				return false
			}
			n.IdentityNext = next
			return true
		})
		if err != nil {
			return err
		}
		if kept.IdentityNext == nil || kept.IdentityNext.Pin != next.Pin {
			// another rotation is on
			return nil
		}
	}
	e, _, err := s.adminEndpoint(u, node, node.Identity)
	if err != nil {
		return err
	}
	rotate := s.rotateNode
	if rotate == nil {
		rotate = rayapi.RotateCertificate
	}
	ctx, cancel := context.WithTimeout(ctx, adminTime)
	defer cancel()
	err = rotate(ctx, e, rayapi.Identity{Cert: next.Cert, Key: next.Key, Pin: next.Pin})
	if unauthenticated(err) {
		// an earlier try switched the node already: callAdmin finds that the pending key works and keeps it
		_, err = s.callAdmin(ctx, u, id, rayapi.DeviceService+"GetSelf", nil)
		return err
	}
	if err != nil {
		return err
	}
	s.takeIdentity(u, id, next.Pin)
	return nil
}

// rotateSoon is rotateIfDue in the background; a failure waits for the node's next update.
func (s *server) rotateSoon(u *user, id string) {
	s.background.Go(func() {
		if err := s.rotateIfDue(s.users.context(), u, id); err != nil && s.slip.say != nil {
			s.slip.say(log.LevelWarn, "a node's client key is not renewed yet: "+errorText(status.Convert(err).Message()))
		}
	})
}

func (s *server) NodeAdminCall(ctx context.Context, request *nikopb.NodeAdminRequest) (*nikopb.NodeAdminReply, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	service, listed := adminMethods[request.Method]
	if !listed {
		return nil, status.Error(codes.PermissionDenied, "not a method of the admin mode")
	}
	body := []byte(request.Body)
	if len(body) > maxAdminBody {
		return nil, status.Errorf(codes.InvalidArgument, "a request over %d bytes", maxAdminBody)
	}
	if len(body) > 0 {
		var object map[string]json.RawMessage
		if json.Unmarshal(body, &object) != nil || object == nil {
			return nil, status.Error(codes.InvalidArgument, "the request is no JSON object")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, adminTime)
	defer cancel()
	answer, err := s.callAdmin(ctx, u, request.NodeId, service+request.Method, body)
	var refused *rayapi.Error
	switch {
	case err == nil:
		return &nikopb.NodeAdminReply{Body: string(answer)}, nil
	case errors.Is(err, rayapi.ErrAnswerLost):
		return &nikopb.NodeAdminReply{Lost: true}, nil
	case errors.As(err, &refused):
		return &nikopb.NodeAdminReply{Code: errorText(refused.Code), Message: errorText(refused.Message)}, nil
	case errors.Is(err, rayapi.ErrNoAnswer):
		return nil, status.Error(codes.Unavailable,
			"the node did not answer; a clock off by more than 30 seconds is a likely cause")
	}
	if _, ours := status.FromError(err); ours {
		return nil, err
	}
	return nil, status.Error(codes.Unavailable, errorText(err.Error()))
}
