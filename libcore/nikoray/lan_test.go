package nikoray

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"libcore/nikofmt"
)

// The cases of the app's RayLanTest: one reading of the subscription's lan, one record.

const lanNodeID = "a0a1a2a3a4a5a6a7a8a9aaabacadaeaf"

var lanPayload = `{"v": 1, "svc": 7, "relay": 20, "label": "ams",
	"password": "` + strings.Repeat("A", 43) + `", "next": {"password": "` + strings.Repeat("B", 43) + `", "from": 1767268800},
	"devices": [
		{"id": "0123456789abcdef", "name": "phone", "label": "phone", "addr": "201:1111::1"},
		{"id": "1111222233334444", "name": "work.laptop", "label": "work-laptop", "addr": "201:2222::2",
			"next": {"addr": "203:2222::3", "from": 1767268800}},
		{"id": "5555666677778888", "name": "nas", "label": "nas", "addr": "202:5555::5"}]}`

func readLAN(t *testing.T, text string) *LAN {
	t.Helper()
	parsed, err := Parse([]byte(`{"profiles":[],"lan":`+text+`}`), nil, 0, nikofmt.DefaultSettings)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.LAN
}

func lanNode(lan *LAN, show bool, id string, previous ...LANPrevious) Node {
	return Node{Host: "203.0.113.2", SPA: SPAParams{NodeID: id}, DeviceID: "0123456789ABCDEF",
		Subscription: &SubscriptionInfo{}, LANShow: &show, LANShowAt: 1_700_000_000, LAN: lan, LANPrevious: previous}
}

func TestLANRead(t *testing.T) {
	lan := readLAN(t, lanPayload)
	if !lan.Shown() || lan.Svc != 7 || lan.Relay != 20 || lan.Label != "ams" || lan.Next.From != 1767268800 || len(lan.Devices) != 3 {
		t.Fatalf("%+v", lan)
	}
	// this device is found by its id, whatever its case
	if others := lan.Others("0123456789ABCDEF"); len(others) != 2 || others[0].Name != "work.laptop" {
		t.Fatalf("%+v", others)
	}
	// the round trip through the store
	text, _ := json.Marshal(lan)
	if again := readLAN(t, string(text)); !reflect.DeepEqual(again, lan) {
		t.Fatalf("%+v", again)
	}
	for _, none := range []string{`null`, `5`, `{"v": 2, "svc": 7, "label": "ams"}`, `{"v": 1, "label": "ams"}`,
		`{"v": 1, "svc": 7, "label": "Ams"}`, `{"v": 1, "svc": 7, "label": "xn--a-"}`} {
		if lan := readLAN(t, none); lan != nil {
			t.Errorf("%s: %+v", none, lan)
		}
	}
	// allowed, this device not shown
	if hidden := readLAN(t, `{"v": 1, "svc": 7, "relay": 0, "label": "ams"}`); hidden.Shown() || hidden.Relay != 0 {
		t.Errorf("%+v", hidden)
	}
	mixed := readLAN(t, `{"v": 1, "svc": 7, "label": "ams", "password": "`+strings.Repeat("A", 43)+`", "devices": [
		{"id": "1111222233334444", "name": "a", "label": "a", "addr": "2001:db8::1"},
		{"id": "xyz", "name": "b", "label": "b", "addr": "201::2"},
		{"id": "5555666677778888", "name": "c\u202e", "label": "-c-", "addr": "201::3"},
		{"id": "9999aaaabbbbcccc", "name": "d", "label": "d", "addr": "201::4/128"},
		{"id": "ddddeeeeffff0000", "name": "e", "label": "e", "addr": "[201::5]"}]}`)
	if want := []LANDevice{{ID: "5555666677778888", Name: "c", Label: "d-55556666", Addr: "201::3"}}; !reflect.DeepEqual(mixed.Devices, want) {
		t.Errorf("%+v", mixed.Devices)
	}
}

func TestLANNeighboursAndNames(t *testing.T) {
	const now = 1_767_000_000
	lan := readLAN(t, lanPayload)
	node := lanNode(lan, true, lanNodeID)
	if got := node.LANNeighbours(now); !slices.Equal(got, []string{"201:2222::2", "203:2222::3", "202:5555::5"}) {
		t.Error(got)
	}
	want := []LANName{{"work-laptop.ams.niko.internal", "201:2222::2"}, {"nas.ams.niko.internal", "202:5555::5"}}
	if got := LANNames([]Node{node}, now); !slices.Equal(got, want) {
		t.Error(got)
	}
	if got := LANNames([]Node{node}, 1_767_268_800)[0].Addr; got != "203:2222::3" {
		t.Error(got)
	}
	// hidden, never asked, or not on the list yet: nothing
	never := node
	never.LANShow = nil
	waiting := readLAN(t, `{"v": 1, "svc": 7, "label": "ams"}`)
	for _, n := range []Node{lanNode(lan, false, lanNodeID), never, lanNode(waiting, true, lanNodeID), lanNode(nil, true, lanNodeID)} {
		if n.LANNeighbours(now) != nil || LANNames([]Node{n}, now) != nil || LANSignature([]Node{n}, now) != "" {
			t.Errorf("%+v", n.LAN)
		}
	}
	// two nodes with one label: the larger id's takes a suffix, also where it has no neighbours
	other := lanNode(lan, true, "f0f1f2f3f4f5f6f7f8f9fafbfcfdfeff")
	var names []string
	for _, n := range LANNames([]Node{other, node}, now) {
		names = append(names, n.Name)
	}
	if !slices.Equal(names, []string{"work-laptop.ams-f0f1.niko.internal", "nas.ams-f0f1.niko.internal",
		"work-laptop.ams.niko.internal", "nas.ams.niko.internal"}) {
		t.Error(names)
	}
}

func TestLANPreviousAndRefresh(t *testing.T) {
	const from, day = 1767268800, 86400
	lan := readLAN(t, lanPayload)
	node := lanNode(lan, true, lanNodeID)
	rotated := *lan
	rotated.Devices = []LANDevice{lan.Devices[0], {ID: "1111222233334444", Name: "work.laptop", Label: "work-laptop", Addr: "203:2222::3"}}
	const now = 1_767_300_000
	kept := node.NextLANPrevious(&rotated, now)
	if !slices.Equal(kept, []LANPrevious{{"1111222233334444", "201:2222::2", from + 2*day}}) {
		t.Fatal(kept)
	}
	after := lanNode(&rotated, true, lanNodeID, kept...)
	if got := after.LANNeighbours(now); !slices.Equal(got, []string{"203:2222::3", "201:2222::2"}) {
		t.Error(got)
	}
	if got := after.LANNeighbours(from + 2*day + 1); !slices.Equal(got, []string{"203:2222::3"}) {
		t.Error(got)
	}
	// hidden later, or no lan any more: its kept address goes
	alone := rotated
	alone.Devices = rotated.Devices[:1]
	if after.NextLANPrevious(&alone, now) != nil || after.NextLANPrevious(nil, now) != nil {
		t.Error("an address of a device that is gone")
	}

	const asked = 1_700_000_030
	waiting := readLAN(t, `{"v": 1, "svc": 7, "label": "ams"}`)
	previous := lanNode(lan, true, lanNodeID, LANPrevious{"1111222233334444", "201:2222::9", from + 100})
	for _, test := range []struct {
		what      string
		node      Node
		now, want int64
	}{
		{"no password yet", lanNode(waiting, true, lanNodeID), asked, asked + 60},
		{"none for ten minutes", lanNode(waiting, true, lanNodeID), asked + 660, asked + 660 + 6*3600},
		{"shown", node, asked, asked + 6*3600},
		{"a next address", node, from - 3600, from},
		{"a kept address", previous, from + 10, from + 100},
		{"hidden", lanNode(lan, false, lanNodeID), asked, math.MaxInt64},
		{"not offered", lanNode(nil, true, lanNodeID), asked, math.MaxInt64},
	} {
		if got := test.node.LANRefreshBy(test.now); got != test.want {
			t.Errorf("%s: %d, want %d", test.what, got, test.want)
		}
	}
	if LANSignature([]Node{node}, from-1) == LANSignature([]Node{node}, from) {
		t.Error("a name that moved to the next address is the same config")
	}
	if s := LANSignature([]Node{node}, from); s != LANSignature([]Node{node}, from+5) || strings.Contains(s, ":") {
		t.Error(s)
	}
}

func TestYggAddress(t *testing.T) {
	for _, bad := range []string{"201:1:2:3:4:5:6:7:8::1", "201:::1", "201::1::2", "[201::1]", "201::1/128", "201::1%wlan0",
		"201:12345::1", "2001:db8::1", "::1", "201:1:2:3:4:5:6", "201::g", "", "201::1.2.3.4", "::ffff:1.2.3.4"} {
		if got := YggAddress(bad); got != "" {
			t.Errorf("%s: %s", bad, got)
		}
	}
	for in, want := range map[string]string{"0201:0000::0001": "201::1", "201:0:0:1:0:0:0:1": "201:0:0:1::1",
		"201:1:0:2:3:4:5:6": "201:1:0:2:3:4:5:6", "3FF:ABCD:0:0:0:0:0:0": "3ff:abcd::", "201:1:2:3:4:5:6::": "201:1:2:3:4:5:6:0"} {
		if got := YggAddress(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}
