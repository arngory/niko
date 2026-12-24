package nikoray

import (
	"reflect"
	"testing"
)

func TestProbeOf(t *testing.T) {
	for text, want := range map[string]*Probe{
		`{}`:             nil,
		`{"probe":null}`: nil,
		`{"probe":{"v":1,"udp":true,"tunnel":"probe.example","tunnel_svc":[5,6,"x"],"report":["dns"]}}`: {V: 1, UDP: true,
			Tunnel: "probe.example", TunnelSvc: []int{5, 6}},
		`{"probe":{"v":1}}`: {V: 1},
	} {
		o, err := decodeObject([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		if got := probeOf(object(o, "probe")); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v", text, got)
		}
	}
	p := &Probe{Tunnel: "probe.example", TunnelSvc: []int{5}}
	if !p.ReachesThrough(5) || p.ReachesThrough(6) || (*Probe)(nil).ReachesThrough(5) || (&Probe{TunnelSvc: []int{5}}).ReachesThrough(5) {
		t.Error("which services it answers through")
	}
}
