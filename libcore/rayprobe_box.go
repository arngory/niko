package libcore

import (
	"context"
	"encoding/json"
	"errors"
	"net"

	"libcore/device"
	"libcore/nodeprobe"

	"github.com/sagernet/sing-box/boxapi"
)

type (
	probeRequest = nodeprobe.Request
	probeResult  = nodeprobe.Result
)

func parseProbeRequest(requestJSON string) (*probeRequest, error) {
	var r probeRequest
	if err := json.Unmarshal([]byte(requestJSON), &r); err != nil {
		return nil, err
	}
	return &r, nil
}

func probeAnswer(out *probeResult, err error) (string, error) {
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(out)
	return string(raw), err
}

// RaycontrolProbe measures the channel to a node directly (nodeprobe's Direct). Request and result are nodeprobe's
// Request and Result in JSON. Its sockets are protected from the app's own VPN.
func RaycontrolProbe(requestJSON string) (result string, err error) {
	defer device.DeferPanicToError("raycontrol.Probe", func(err_ error) { err = err_ })
	r, err := parseProbeRequest(requestJSON)
	if err != nil {
		return "", err
	}
	return probeAnswer(r.Direct(context.Background(), protectControl(), nodeLookup))
}

// RaycontrolProbeTunnel measures the channel through the default outbound of i, a test instance of one of the
// node's profiles (nodeprobe's Tunnelled).
func RaycontrolProbeTunnel(i *BoxInstance, requestJSON string) (result string, err error) {
	defer device.DeferPanicToError("raycontrol.ProbeTunnel", func(err_ error) { err = err_ })
	if i == nil || i.Box == nil {
		return "", errors.New("no instance")
	}
	r, err := parseProbeRequest(requestJSON)
	if err != nil {
		return "", err
	}
	return probeAnswer(r.Tunnelled(context.Background(), func(ctx context.Context, network, address string) (net.Conn, error) {
		return boxapi.DialContext(ctx, i.Box, nil, network, address)
	}))
}
