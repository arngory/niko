package nikoservice

import (
	"strings"

	"libcore/nikoray"
	"libcore/nikoredact"
)

// The log's redaction (BG-10): nikod's core log and its reports go through nikoredact.Log (cmd/nikod,
// boxdd.Options.LogFilter), as the app's log does. The literals it leaves out are what RayNodes.syncLogRedactions
// gives the app's: every open user's nodes' names (nikoredact.NodeHosts of the host, the DoH and the rows' links; the
// DNS name; the known addresses) and the path tokens of their subscriptions. The core is one for all the users, so
// are its literals: a user whose traffic names another's node sees it as <node>, as their own, and learns no more
// than that it is someone's here; a report read later, whoever's core it was, has every node out of it. They are
// set at once where a core could write before they would come (setRedactions), and again whenever a store opens and
// whenever a user's nodes or groups change, by redactLoop: a store's change is told under its lock, and the stores
// are read away from it.

// setRedactions sets the literals now, from every store open: as the daemon's service is made, before its owner's
// core can be restored (all the stores opened first), before a core starts, and once a node is imported, so that
// no line the core writes meanwhile has a name the log should not.
// One at a time, read and set together: a set read before a change never lands after one read since.
func (u *users) setRedactions() {
	u.redactMu.Lock()
	defer u.redactMu.Unlock()
	nikoredact.SetLiterals(u.redactions())
}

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
			u.setRedactions()
		}
	}
}

const (
	// maxNodeLiterals is the most of a node's known addresses, and of the names its rows' links give, that are kept:
	// a node's data names a few, and a node that names thousands pushes neither its own host nor another node's out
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
			// its own first, each kept whatever else it names: the host, the DoH's host, the DNS name, the
			// addresses its signed data gives; then the names of its rows' links, of which maxNodeLiterals
			add(nikoredact.NodeHosts(node.Host, node.DoH, nil)...)
			add(node.DNSName)
			add(firstOf(node.KnownAddrs(), maxNodeLiterals)...)
			hosts, passwords := relaySecrets(node.Relays)
			add(passwords...)
			add(firstOf(hosts, maxNodeLiterals)...)
			add(firstOf(nikoredact.NodeHosts(node.Host, node.DoH, links), maxNodeLiterals)...)
		}
		for _, group := range opened.store.Groups() {
			if group.Subscription != nil {
				add(firstOf(nikoredact.SubscriptionSecrets(group.Subscription.Link), maxSubscriptionLiterals)...)
			}
		}
	}
	return strings.Join(out, "\n")
}

// relaySecrets is RayNodes.relaySecrets: the relays' addresses, as a link and as the core write them, and their
// entries' passwords (relay-entry-v1).
func relaySecrets(relays []nikoray.Relay) (hosts, passwords []string) {
	for i := range relays {
		hosts = append(hosts, relays[i].Host, strings.Trim(relays[i].Host, "[]"))
		if entry := relays[i].Entry(); entry != nil {
			passwords = append(passwords, entry.Password)
			if entry.Next != nil {
				passwords = append(passwords, entry.Next.Password)
			}
		}
	}
	return hosts, passwords
}

func firstOf(list []string, n int) []string {
	if len(list) > n {
		return list[:n]
	}
	return list
}
