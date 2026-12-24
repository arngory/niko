package probe

import (
	"context"
	"net"
	"net/http"
	"time"
)

// ChannelResult is what Channel measured; nil what was not asked.
type ChannelResult struct {
	TCP *TCPResult `json:"tcp,omitempty"`
	UDP *UDPResult `json:"udp,omitempty"`
}

// Channel measures the channel dial goes through: a TCP download and UDP round trips, one after the other (a network
// may pass one and not the other).
func Channel(ctx context.Context, dial func(ctx context.Context, network, address string) (net.Conn, error), o Options) *ChannelResult {
	out := &ChannelResult{}
	if o.TCPURL != "" {
		// the window bounds every step: no transport timeouts of its own
		transport := &http.Transport{DialContext: dial, ForceAttemptHTTP2: true}
		// a redirect would take the measurement to another host, outside the probe's
		out.TCP = TCP(ctx, &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}, o)
		transport.CloseIdleConnections()
	}
	if o.UDPServer != "" {
		dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		conn, err := dial(dialCtx, "udp", o.UDPServer)
		cancel()
		if err != nil {
			// e.g. a protocol without UDP
			out.UDP = &UDPResult{Error: err.Error()}
		} else {
			out.UDP = UDP(ctx, conn, o)
			conn.Close()
		}
	}
	return out
}
