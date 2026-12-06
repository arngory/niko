package libcore

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"libcore/nikoresolvers"
	"libcore/resolverlists"
)

// ResolverLists is the app's signed resolver lists (libcore/resolverlists, from arngory/niko-resolvers): the build's
// snapshot, the release the daily check installed in the directory it was opened with, and the resolvers of an engine
// picked from the one in force. They replace the app's hardcoded per-country map behind the network's own resolvers,
// for a country the release has entries for. The app keeps one for the process.
type ResolverLists struct {
	m *resolverlists.Manager
}

// OpenResolverLists opens the lists in dir, the app's files directory for them (created when a release is first
// installed). The build's snapshot is read and verified here; a snapshot or a stored release that does not verify is
// passed over and Notes says so. Never an error for what is missing: a build with no snapshot and no stored release has
// no list, and Pick has nothing.
func OpenResolverLists(dir string) (*ResolverLists, error) {
	keys, err := nikoresolvers.BuildKeys()
	if err != nil {
		return nil, err
	}
	// an embedded snapshot that does not verify is none (and a note), never a library that does not open
	embedded, err := resolverlists.Embedded(keys)
	r := &ResolverLists{m: resolverlists.New(dir, keys, embedded)}
	if err != nil {
		r.m.Note("the embedded snapshot: " + err.Error())
	}
	return r, nil
}

// Notes are lines for the log about what was passed over when the lists were opened, one per line.
func (r *ResolverLists) Notes() string { return strings.Join(r.m.Notes(), "\n") }

// Pick is the resolvers of the list in force for an engine ("dnstt", "masterdns" or "slipstream"), in the order to try
// them, one per line as "<transport>\t<resolver>": the transport "udp", "tcp", "dot" or "doh" (never an address), the
// resolver in the form the engine's setting takes. Nothing (an empty string) when the app's hardcoded map is to answer:
// no list, an engine this does not know, or no entries of the country in the list (spec §7). country is the two
// letters of the network's country (any other, none known, gives nothing); mobile says the network is a mobile one; v4 and v6
// the families it has.
func (r *ResolverLists) Pick(engine, country string, mobile, v4, v6 bool) string {
	var b strings.Builder
	for _, c := range r.m.Choices(engine, country, mobile, v4, v6) {
		b.WriteString(c.Transport + "\t" + c.Resolver + "\n")
	}
	return b.String()
}

// Adopt makes the newest release held the one in force and says whether that changed it. The app calls it when it
// starts to build a config: what Pick says does not change under a config that runs.
func (r *ResolverLists) Adopt() bool { return r.m.Adopt() }

// Describe is the release in force for the diagnostics: its tag, how old its manifest says it is, and where it came
// from; "none" when there is none.
func (r *ResolverLists) Describe() string { return r.m.Describe() }

// CheckDue says whether the daily check may start now (at most one a day; a failed one is tried again in hours).
func (r *ResolverLists) CheckDue() bool { return r.m.Due() }

// Check looks for a newer release through core, the running one, if one is due (force: whether due or not), and stores
// what it finds. Only through the core: its requests are the router's connections coming in (as the rule-set
// downloads', ThroughCore), by its route rules, never from the device's own address; with no core running (nil, not
// started, stopping) it does nothing and says so, and asks no server. It is bound by two minutes, and the caller runs
// it off its main thread and never waits for it to connect. The result is lines for the log: "installed <tag>",
// "skipped", and one "alarm: ..." or "event: ..." for each of the check's (a false tag, a refused release, a manifest
// that is not the held one's); the error is a check that did not complete.
func (r *ResolverLists) Check(core *BoxInstance, force bool) (string, error) {
	client, err := resolversClient(core)
	if err != nil {
		return "", err
	}
	// as long as the core: one that stops ends the check as a cancelled one, which is not recorded as failed
	ctx, cancel := context.WithCancel(core.ctx)
	defer cancel()
	return r.check(ctx, client, force)
}

func (r *ResolverLists) check(ctx context.Context, client *http.Client, force bool) (string, error) {
	report, err := r.m.Check(ctx, client, force)
	var lines []string
	if report.StoreError != nil {
		lines = append(lines, "alarm: the record of the check is not kept: "+report.StoreError.Error())
	}
	if report.Installed != nil {
		lines = append(lines, "installed "+report.Installed.Tag)
	}
	if report.Skipped {
		lines = append(lines, "skipped")
	}
	for _, event := range report.Events {
		lines = append(lines, "event: "+event)
	}
	for _, alarm := range report.Alarms {
		if !contains(report.Events, alarm) {
			lines = append(lines, "alarm: "+alarm)
		}
	}
	return strings.Join(lines, "\n"), err
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// resolversClient is the client of a check: every request through core's router (ThroughCore) and no other way, over
// TLS 1.2 or later, with the redirect rule of the app's other clients (never from https to http). core nil, not
// started or stopping is an error and no client: nothing is asked for it.
func resolversClient(core *BoxInstance) (*http.Client, error) {
	if core == nil {
		return nil, errors.New("no connection: the lists are checked through the running core")
	}
	// the core held now, not only at each dial: a check that has no core to go through is not started
	release, held := core.hold()
	if !held {
		return nil, errors.New("no connection: the core is not running")
	}
	release()
	client := NewHttpClient().(*httpClient)
	client.ModernTLS()
	client.KeepAlive()
	if err := ThroughCore(client, core); err != nil {
		return nil, fmt.Errorf("resolver lists: %w", err)
	}
	return &client.h1h2Client, nil
}
