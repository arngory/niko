package nikoray

import (
	"encoding/json"
	"strings"
	"testing"

	"libcore/nikofmt"
)

// rules-v1 §5 in the node record: the subscription's rules is kept as the node signed it and read by nobody here
// (the app's RayRulesFieldTest; the shared cases are shared/golden/raycontrol/payloads/rules-*).

func rulesPayload(members string) []byte { return []byte(`{"v": 1, "profiles": []` + members + `}`) }

// The value's text: the members in the node's order, the unknown ones too, only the white space gone.
func TestRulesTextAsTheNodeWroteIt(t *testing.T) {
	payload := rulesPayload(`, "rules": { "zeta": "я", "v": 1, "preset" : "ru", "sets": [ {"tag": "ads", "own": false} ], "later": null }`)
	want := `{"zeta":"я","v":1,"preset":"ru","sets":[{"tag":"ads","own":false}],"later":null}`
	if got := rulesOf(payload); got != want {
		t.Fatalf("got %s", got)
	}
	parsed, err := Parse(payload, nil, 0, nikofmt.DefaultSettings)
	if err != nil || parsed.Rules != want {
		t.Fatalf("%v %v", parsed, err)
	}
}

// A manifest's version may be 2^53, and one past it is another number: a float64 holds neither apart. Through the
// record's JSON too, twice.
func TestRulesNumbersKeepTheirDigits(t *testing.T) {
	for _, number := range []string{"9007199254740992", "9007199254740993", "18446744073709551616", "-0", "1.50", "1E+2"} {
		text := `{"v":1,"manifest":{"version":` + number + `}}`
		got := rulesOf(rulesPayload(`, "rules": ` + text))
		if got != text {
			t.Fatalf("%s: got %s", number, got)
		}
		node := &Node{Rules: got}
		for range 2 {
			node = recordRoundTrip(t, node)
			if node.Rules != text {
				t.Fatalf("%s: the record has %s", number, node.Rules)
			}
		}
	}
}

func recordRoundTrip(t *testing.T, n *Node) *Node {
	t.Helper()
	data, err := json.Marshal(n)
	if err != nil {
		t.Fatal(err)
	}
	out := &Node{}
	if err = json.Unmarshal(data, out); err != nil {
		t.Fatal(err)
	}
	return out
}

// None: no member, a null. Anything else is kept, an unknown version and what is not an object among it: the
// reader's to refuse. The member's name is rules, in these letters; of two, the later one, as the app reads it.
func TestRulesNoneAndWhatIsNotRead(t *testing.T) {
	for members, want := range map[string]string{
		``:                                       ``,
		`, "rules": null`:                        ``,
		`, "rules":  null `:                      ``,
		`, "Rules": {"v": 1}`:                    ``,
		`, "rules": {"v": 2, "preset": "ru"}`:    `{"v":2,"preset":"ru"}`,
		`, "rules": {"v": 1, "preset": "ru"}`:    `{"v":1,"preset":"ru"}`,
		`, "rules": [1, 2]`:                      `[1,2]`,
		`, "rules": {}`:                          `{}`,
		`, "rules": {"v": 1}, "rules": {"v": 3}`: `{"v":3}`,
	} {
		if got := rulesOf(rulesPayload(members)); got != want {
			t.Errorf("%s: got %q, want %q", members, got, want)
		}
	}
	if got := rulesOf([]byte(`not JSON`)); got != "" {
		t.Errorf("got %q", got)
	}
}

// The record holds the text whole: a text over the bound is not kept. Bytes, not characters.
func TestRulesOverTheBound(t *testing.T) {
	field := func(length int) string {
		return `{"v":1,"x":"` + strings.Repeat("a", length-len(`{"v":1,"x":""}`)) + `"}`
	}
	most := field(MaxRules)
	if len(most) != MaxRules || rulesOf(rulesPayload(`, "rules": `+most)) != most {
		t.Fatal("a text of the bound is not kept")
	}
	if got := rulesOf(rulesPayload(`, "rules": ` + field(MaxRules+1))); got != "" {
		t.Fatalf("a text over the bound is kept: %d bytes", len(got))
	}
	cyrillic := `{"v":1,"x":"` + strings.Repeat("я", MaxRules/2) + `"}`
	if got := rulesOf(rulesPayload(`, "rules": ` + cyrillic)); got != "" {
		t.Fatalf("a text over the bound in bytes is kept: %d bytes", len(got))
	}
}

// The record: the text back as it was, whatever is in it (encoding/json writes < as <, and reads it back);
// none in a record written before the field, and no member for none.
func TestRulesInTheRecord(t *testing.T) {
	text := `{"v":1,"note":"a \"quoted\" <b>&</b> \\ ` + " " + ` я","sets":[]}`
	kept := recordRoundTrip(t, &Node{Rules: text})
	if kept.Rules != text {
		t.Fatalf("got %s", kept.Rules)
	}
	kept.Rules = ""
	data, _ := json.Marshal(kept)
	if strings.Contains(string(data), `"rules"`) {
		t.Fatalf("a member for none: %s", data)
	}
	old := &Node{}
	if err := json.Unmarshal([]byte(`{"host": "203.0.113.7"}`), old); err != nil || old.Rules != "" {
		t.Fatalf("%v %q", err, old.Rules)
	}
}
