package nikoservice

import (
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"libcore/nikoconf"
	"libcore/nikopb"
	"libcore/nikoray"
	"libcore/nikoredact"
	"libcore/nodeprobe"
	"libcore/probe"

	"github.com/sagernet/sing-box/boxapi"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// CheckNode: the app's check of the channel (checkRayChannel, RayChannel.directPath and probe), its deep one, on a
// network that costs nothing by the byte. What the app keeps for each network and decides by is not kept here: the
// daemon's own move tests the profiles anew (failover.go).

const (
	checkTimeLimit = 15 * time.Minute
	// what a deep check takes at each profile (RayChannel.options and probeRequest)
	checkBytes  = 8 << 20
	checkWindow = 10 * time.Second
	// probeSpent: a Retry-After past a probe's half minute says that the day's volume is spent, not the slot taken
	probeSpent = 30
)

// the sizes the way to the node is asked for (RayChannel.MTU_SIZES)
var checkSizes = []int{1472, 1452, 1400, 1350, 1280, 1200, 576}

// outsideProbe is the check of a profile whose node answers no probes through it.
var outsideProbe = probe.Options{TCPURL: "https://speed.cloudflare.com/__down?bytes=" + strconv.Itoa(checkBytes),
	TCPBytes: checkBytes, UDPServer: "1.1.1.1:53", UDPCount: 30, UDPIntervalMs: 200, WindowMs: int(checkWindow / time.Millisecond)}

func (s *server) CheckNode(request *nikopb.NodeId, stream grpc.ServerStreamingServer[nikopb.NodeCheck]) error {
	ctx := stream.Context()
	u, err := s.users.user(ctx)
	if err != nil {
		return err
	}
	if err = s.ownsDaemon(ctx); err != nil {
		return err
	}
	node, err := u.store.Node(request.Id)
	if err != nil {
		return storeError(err)
	}
	settings, err := u.store.Settings()
	if err != nil {
		return storeError(err)
	}
	settings = connectSettings(settings)
	if !u.testing.CompareAndSwap(false, true) {
		return status.Error(codes.Aborted, "a test runs already")
	}
	defer u.testing.Store(false)
	ctx, cancel := context.WithTimeout(ctx, checkTimeLimit)
	defer cancel()
	defer context.AfterFunc(s.users.context(), cancel)()

	if node.Probe != nil && node.Subscription != nil {
		way := s.nodeWay(ctx, u, node)
		if ctx.Err() == nil {
			// the user hands the result on: what went wrong, without the node's address or a profile's server
			way.Error = nikoredact.Error(way.Error)
			if err = stream.Send(&nikopb.NodeCheck{Step: &nikopb.NodeCheck_Way{Way: way}}); err != nil {
				return err
			}
		}
	}
	keys := make([]string, 0, len(node.ProfileIDs))
	for key := range node.ProfileIDs {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b string) int { return int(node.ProfileIDs[a] - node.ProfileIDs[b]) })
	for _, key := range keys {
		if ctx.Err() != nil {
			break
		}
		channel := s.nodeChannel(ctx, u, settings, node, key)
		// stopped meanwhile: no result
		if ctx.Err() != nil {
			break
		}
		channel.ProfileId = node.ProfileIDs[key]
		channel.Error, channel.UdpError = nikoredact.Error(channel.Error), nikoredact.Error(channel.UdpError)
		if err = stream.Send(&nikopb.NodeCheck{Step: &nikopb.NodeCheck_Channel{Channel: channel}}); err != nil {
			return err
		}
	}
	switch {
	case stream.Context().Err() != nil:
		return status.FromContextError(stream.Context().Err()).Err()
	case s.users.context().Err() != nil:
		return status.Error(codes.Unavailable, "the daemon stops")
	}
	return status.FromContextError(ctx.Err()).Err()
}

// probeRequest is a probe-v1 request to the node, with nothing to measure yet, and the dial that carries it.
func (s *server) probeRequest(u *user, node *nikoray.Node) (nodeprobe.Request, *nodeDial, error) {
	to, dial, err := s.nodeRequest(u, node)
	if err != nil {
		return nodeprobe.Request{}, nil, err
	}
	return nodeprobe.Request{Host: to.Host, Addrs: to.Addrs, Port: to.Port, Pin: to.Pin, DeviceID: to.DeviceID,
		SPA: to.SPA, WindowMs: int(checkWindow / time.Millisecond)}, dial, nil
}

// nodeWay measures the way to the node itself (RayChannel.directPath).
func (s *server) nodeWay(ctx context.Context, u *user, node *nikoray.Node) *nikopb.NodeWay {
	way := &nikopb.NodeWay{Udp: node.Probe.UDP}
	r, dial, err := s.probeRequest(u, node)
	if err != nil {
		way.Error = status.Convert(err).Message()
		return way
	}
	r.DownBytes = 64 << 10
	if way.Udp {
		r.MTUSizes = checkSizes
	}
	out, err := r.Direct(ctx, dial.control, dial.lookup)
	if err != nil {
		way.Error = err.Error()
		return way
	}
	way.Carrier = out.SPACarrier
	if way.Carrier == "" {
		way.Error = notSent(out)
	}
	// the sizes end at the first one lost or not sent: a last one that was not sent leaves those before it a lower
	// bound, not the network's
	if !way.Udp {
		return way
	}
	if len(out.MTU) == 0 {
		// a refused download ends the measurement before the sizes
		way.UdpMiss = nikopb.NodeWay_NOT_OPENED
		if out.Down != nil {
			way.UdpMiss = missOf(out.Down.Status, out.Down.RetryAfter)
		}
		return way
	}
	last := out.MTU[len(out.MTU)-1]
	if last.Sent > 0 {
		way.UdpMtu = int32(out.UDPMTU)
		return way
	}
	way.UdpMiss = missOf(last.Status, last.RetryAfter)
	return way
}

// missOf is why the sizes were not measured, by the node's answer.
func missOf(status, retryAfter int) nikopb.NodeWay_UdpMiss {
	switch {
	case status == http.StatusTooManyRequests && retryAfter > probeSpent:
		return nikopb.NodeWay_SPENT
	case status == http.StatusTooManyRequests:
		return nikopb.NodeWay_BUSY
	}
	return nikopb.NodeWay_NOT_OPENED
}

// notSent is why a node that did not answer was not even asked, "" where it was: a computer without a network, or a
// name that is not found, is no silence of the node's.
func notSent(out *nodeprobe.Result) string {
	why := ""
	if out.Down != nil {
		why = out.Down.Error
	}
	switch {
	case strings.Contains(why, "network is unreachable") || strings.Contains(why, "unreachable network"):
		return "no network"
	case out.NoAddress || strings.Contains(why, "lookup "):
		return "the node's name was not found"
	}
	return ""
}

// nodeChannel measures the channel through a row of the node (RayChannel.probe).
func (s *server) nodeChannel(ctx context.Context, u *user, settings nikoconf.Settings, node *nikoray.Node,
	key string) *nikopb.NodeChannel {
	service, _, _ := strings.Cut(key, "#")
	svc, err := strconv.Atoi(service)
	atNode := err == nil && node.Probe.ReachesThrough(svc) && node.Subscription != nil
	out := &nikopb.NodeChannel{AtNode: atNode, StalledAt: -1}
	core, end, err := s.profileCore(ctx, u, settings, node.ProfileIDs[key])
	if err != nil {
		if errors.Is(err, nikoconf.ErrYggInUse) {
			out.Skipped = nikopb.NodeChannel_KEY_IN_USE
		}
		out.Error = status.Convert(err).Message()
		return out
	}
	defer end()
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		return boxapi.DialContext(ctx, core, nil, network, address)
	}
	if !atNode {
		measured := probe.Channel(ctx, dial, s.outside())
		if tcp := measured.TCP; tcp != nil {
			out.TcpOk, out.Kbps, out.FirstByteMs = tcp.OK, tcp.Kbps, int32(tcp.FirstByteMs)
			out.StalledAt, out.Error = tcp.StalledAt, tcp.Error
		}
		if udp := measured.UDP; udp != nil {
			out.Udp, out.UdpOk, out.UdpLossPct, out.UdpRttMs, out.UdpError = true, udp.OK, udp.LossPct, udp.RTTAvgMs, udp.Error
		}
		return out
	}
	r, _, err := s.probeRequest(u, node)
	if err != nil {
		out.Error = status.Convert(err).Message()
		return out
	}
	r.Tunnel, r.DownBytes = node.Probe.Tunnel, checkBytes
	if node.Probe.UDP {
		r.EchoCount, r.EchoSize = 50, 1200
	}
	measured, err := r.Tunnelled(ctx, dial)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	down, echo := measured.Down, measured.Echo
	if down != nil && down.Status == http.StatusTooManyRequests || echo != nil && echo.Status == http.StatusTooManyRequests {
		out.Skipped, out.Error = nikopb.NodeChannel_NODE_BUSY, "the node measures for another request of this device, or its day's volume is spent"
		return out
	}
	if down != nil {
		out.TcpOk, out.Kbps, out.FirstByteMs = down.OK, down.Kbps, int32(down.FirstByteMs)
		out.StalledAt, out.Error = down.StalledAt, down.Error
	}
	if echo != nil {
		out.Udp, out.UdpOk, out.UdpRttMs, out.UdpError = true, echo.OK, echo.RTTAvgMs, echo.Error
		if echo.Sent > 0 {
			out.UdpLossPct = float64(echo.Lost) * 100 / float64(echo.Sent)
		}
	}
	return out
}

// outside is outsideProbe, a test's own in its place.
func (s *server) outside() probe.Options {
	if s.outsideProbe != nil {
		return *s.outsideProbe
	}
	return outsideProbe
}
