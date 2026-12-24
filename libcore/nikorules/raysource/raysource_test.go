package raysource

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"libcore/nikorules"
	"libcore/raysub"
)

// The node's files directly, then through its relays while the node does not answer; a relay's way, once it brought
// a file, is the first for the next; the node's own answer is not asked again elsewhere.
func TestThroughRelays(t *testing.T) {
	var asked []string
	answers := map[string]error{}
	n := New([]raysub.Request{{Host: "node"}, {Host: "relay1"}, {Host: "relay2"}},
		func(_ context.Context, r raysub.Request, path, _, _ string, _ int64) (time.Time, error) {
			asked = append(asked, r.Host+" "+path)
			return time.Time{}, answers[r.Host]
		})
	get := func(path string) error {
		_, err := n.Get(context.Background(), path, 1, "out")
		return err
	}
	answers["node"] = raysub.ErrPin
	answers["relay1"] = fmt.Errorf("%w: reset", raysub.ErrBroken)
	if err := get("a"); err != nil {
		t.Fatal(err)
	}
	if err := get("b"); err != nil {
		t.Fatal(err)
	}
	want := []string{"node a", "relay1 a", "relay2 a", "relay2 b"}
	if !slices.Equal(asked, want) {
		t.Errorf("asked %v, want %v", asked, want)
	}
	// the relay that brought the last file stops answering: the ways after it, then the direct one again
	asked = nil
	answers["relay2"], answers["node"] = raysub.ErrNoAnswer, nil
	if err := get("b2"); err != nil || !slices.Equal(asked, []string{"relay2 b2", "node b2"}) {
		t.Errorf("the relay gone: %v, asked %v", err, asked)
	}
	answers["relay2"] = nil
	// the node's answer through a relay: not asked further
	asked = nil
	answers["node"] = raysub.ErrRulesNotHeld
	if err := get("c"); !errors.Is(err, raysub.ErrRulesNotHeld) || !errors.Is(err, nikorules.ErrNotHeld) || !slices.Equal(asked, []string{"node c"}) {
		t.Errorf("not held: %v, asked %v", err, asked)
	}
	// no way answers: the direct way's error
	asked = nil
	answers["node"], answers["relay2"] = raysub.ErrNoAnswer, raysub.ErrNoAnswer
	if err := get("d"); !errors.Is(err, raysub.ErrNoAnswer) || errors.Is(err, nikorules.ErrNotHeld) || len(asked) != 3 {
		t.Errorf("no answer: %v, asked %v", err, asked)
	}
	// a cancelled sync asks no further way
	asked = nil
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := n.Get(ctx, "e", 1, "out"); err == nil || len(asked) != 1 {
		t.Errorf("cancelled: %v, asked %v", err, asked)
	}
}
