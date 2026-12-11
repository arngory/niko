package nikoservice

import (
	"strings"

	"libcore/nikoredact"
)

// The log's redaction (BG-10): nikod's core log and its reports go through nikoredact.Log (cmd/nikod,
// boxdd.Options.LogFilter), as the app's log does. The literals it leaves out are what RayNodes.syncLogRedactions
// gives the app's: every open user's nodes' names (nikoredact.NodeHosts of the host, the DoH and the rows' links; the
// DNS name; the known addresses) and the path tokens of their subscriptions. The core is one for all the users, so
// are its literals: a user whose traffic names another's node sees it as <node>, as their own, and learns no more
// than that it is someone's here; a report read later, whoever's core it was, has every node out of it. They are set again whenever a store opens and whenever a user's nodes or groups change, by
// redactLoop: a store's change is told under no lock of the daemon's, and the stores are read away from it.

// redactionsChanged asks redactLoop to set the literals again; it never blocks.
func (u *users) redactionsChanged() {
	select {
	case u.redact <- struct{}{}:
	default:
	}
}

func (u *users) redactLoop() {
	for {
		select {
		case <-u.ctx.Done():
			return
		case <-u.redact:
			nikoredact.SetLiterals(u.redactions())
		}
	}
}

const (
	// maxNodeLiterals is the most literals one node gives, its host and DoH first (NodeHosts), then its DNS name and
	// known addresses: a node's data names a few, and a node that names thousands pushes no other node's out
	maxNodeLiterals = 64
	// maxSubscriptionLiterals is the most path tokens one subscription's link gives
	maxSubscriptionLiterals = 8
)

// redactions are the literals of all open users, one per line.
func (u *users) redactions() string {
	var out []string
	seen := map[string]bool{}
	add := func(names ...string) {
		for _, name := range names {
			if name = strings.TrimSpace(name); name != "" && !strings.ContainsAny(name, "\r\n") && !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	for _, opened := range u.opened() {
		for _, stored := range opened.store.Nodes() {
			node := stored.Node
			var links []string
			for _, row := range node.Links {
				links = append(links, row.Link)
				if row.Next != "" {
					links = append(links, row.Next)
				}
			}
			names := append(nikoredact.NodeHosts(node.Host, node.DoH, links), node.DNSName)
			add(firstOf(append(names, node.KnownAddrs()...), maxNodeLiterals)...)
		}
		for _, group := range opened.store.Groups() {
			if group.Subscription != nil {
				add(firstOf(nikoredact.SubscriptionSecrets(group.Subscription.Link), maxSubscriptionLiterals)...)
			}
		}
	}
	return strings.Join(out, "\n")
}

func firstOf(list []string, n int) []string {
	if len(list) > n {
		return list[:n]
	}
	return list
}
