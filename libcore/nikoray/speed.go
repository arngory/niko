package nikoray

// SpeedHy2 is a Hysteria2 service's ceilings in the subscription's speed (RaySpeedCeiling, speed-v1 §3.1), Mbit/s as
// the client sees them: the node sends no faster than ClientDownMax and takes up to ClientUpMax; 0 not known (the
// node leaves the field out, never sends 0).
type SpeedHy2 struct {
	Svc           int   `json:"svc"`
	ClientDownMax int64 `json:"client_down_max,omitempty"`
	ClientUpMax   int64 `json:"client_up_max,omitempty"`
}

// Speed is the subscription's speed (RaySpeed, speed-v1 §3.1, raycontrol v0.37.2), only from a node with
// `rayctl speed adapt on`: its trusted link (0 none), whether the probe for the adjustment is there, and its Hysteria2
// services' ceilings. A service without an element has no known ceiling.
type Speed struct {
	V        int        `json:"v"`
	LinkMbps int64      `json:"link_mbps,omitempty"`
	Probe    bool       `json:"probe,omitempty"`
	Hy2      []SpeedHy2 `json:"hy2,omitempty"`
}

// positive is a ceiling: a positive number of a primitive, else 0 (none), as an absent field.
func positive(v any) int64 {
	if !isPrimitive(v) {
		return 0
	}
	n, ok := asLong(v)
	if !ok || n <= 0 {
		return 0
	}
	return n
}

// speedOf is RaySpeed.fromJson: speed of version 1, else nil. Unknown fields are left; an element of hy2 without a
// service id is skipped, a service named twice keeps its first.
func speedOf(o map[string]any) *Speed {
	if o == nil {
		return nil
	}
	if v, ok := asInt(o["v"]); !ok || v != 1 {
		return nil
	}
	s := &Speed{V: 1, LinkMbps: positive(o["link_mbps"])}
	s.Probe, _ = asBool(o["probe"])
	list, _ := array(o, "hy2")
	seen := map[int]bool{}
	for _, e := range list {
		h, ok := e.(map[string]any)
		if !ok || !isPrimitive(h["svc"]) {
			continue
		}
		svc, ok := asInt(h["svc"])
		if !ok || seen[int(svc)] {
			continue
		}
		seen[int(svc)] = true
		s.Hy2 = append(s.Hy2, SpeedHy2{Svc: int(svc), ClientDownMax: positive(h["client_down_max"]),
			ClientUpMax: positive(h["client_up_max"])})
	}
	return s
}
