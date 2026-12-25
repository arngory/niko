package nikoray

import "slices"

// Probe is the subscription's probe (RayProbeInfo, probe-v1 §1): the node measures the channel to it. UDP: it echoes
// datagrams; Tunnel is the name it answers at through a tunnel, of the services TunnelSvc.
type Probe struct {
	V         int    `json:"v"`
	UDP       bool   `json:"udp,omitempty"`
	Tunnel    string `json:"tunnel,omitempty"`
	TunnelSvc []int  `json:"tunnel_svc,omitempty"`
}

// ReachesThrough: the node answers probes through a tunnel of the service svc.
func (p *Probe) ReachesThrough(svc int) bool {
	return p != nil && p.Tunnel != "" && slices.Contains(p.TunnelSvc, svc)
}

// probeOf is RayProbeInfo.fromJson; nil for none.
func probeOf(o map[string]any) *Probe {
	if o == nil {
		return nil
	}
	p := &Probe{}
	if v, ok := asInt(o["v"]); ok {
		p.V = int(v)
	}
	p.UDP, _ = asBool(o["udp"])
	if name, ok := gsonString(o["tunnel"]); ok && isPrimitive(o["tunnel"]) {
		p.Tunnel = name
	}
	list, _ := array(o, "tunnel_svc")
	for _, e := range list {
		if svc, ok := asInt(e); ok {
			p.TunnelSvc = append(p.TunnelSvc, int(svc))
		}
	}
	return p
}
