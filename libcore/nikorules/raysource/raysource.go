// Package raysource is a raycontrol node's subscription port as a source of the rules-v1 lists (nikorules.Source): what
// the app's binding (libcore/rules.go) and the desktop daemon (libcore/nikoservice) fetch a node's lists by. Apart from
// nikorules, which knows no network of its own but GitHub's.
package raysource

import (
	"context"
	"errors"
	"fmt"
	"time"

	"libcore/nikorules"
	"libcore/raysub"
)

// Fetch is raysub.RulesFile; another in a test.
type Fetch func(ctx context.Context, r raysub.Request, path, out, etag string, max int64) (time.Time, error)

// Node is a node's subscription port as a source of the lists: its /rules/v1/ files through the subscription's
// request (raysub.RulesFile). The node's Date is never given: the freshness is measured from github.com's alone.
type Node struct {
	// the node directly, then through each of its relays (the subscription's ways, RaySubscription.directOrViaRelay)
	requests []raysub.Request
	// the way that brought the last file: the next ones go there first
	at    int
	fetch Fetch
}

// New is the source of a node by its subscription's requests, the direct one first; fetch nil: raysub.RulesFile.
func New(requests []raysub.Request, fetch Fetch) *Node {
	if fetch == nil {
		fetch = raysub.RulesFile
	}
	return &Node{requests: requests, fetch: fetch}
}

// Get takes the file the way the last one came, then each other way in turn (the direct one again after the last
// relay), while the node does not answer: its port stays closed, the answer broke off, or a key other than the pinned
// one answered (a middlebox on that path). A relay reaches the same node, so its answer (not held, too large, busy, a
// refusal) is not asked again elsewhere.
func (n *Node) Get(ctx context.Context, path string, max int64, out string) (time.Time, error) {
	var first error
	for k := range n.requests {
		i := (n.at + k) % len(n.requests)
		_, err := n.fetch(ctx, n.requests[i], path, out, "", max)
		if err == nil {
			n.at = i
			return time.Time{}, nil
		}
		if first == nil {
			first = err
		}
		if errors.Is(err, raysub.ErrRulesNotHeld) {
			return time.Time{}, fmt.Errorf("%w: %w", nikorules.ErrNotHeld, err)
		}
		if ctx.Err() != nil || !(errors.Is(err, raysub.ErrNoAnswer) || errors.Is(err, raysub.ErrBroken) ||
			errors.Is(err, raysub.ErrPin)) {
			return time.Time{}, err
		}
	}
	if first == nil {
		first = errors.New("rules: no way to the node")
	}
	return time.Time{}, first
}
