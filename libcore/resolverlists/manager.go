// Package resolverlists holds the signed resolver lists of arngory/niko-resolvers for an app: the snapshot embedded in
// the build, the release a check installed in the app's directory, the pick of resolvers for an engine from the one in
// force, and the daily check that goes through a running connection. The reading, the verifying and the ranking are
// libcore/nikoresolvers'; this is the state around them, and the rules of spec §8.1: at most once a day, only when
// asked for (lazily), only through a connection the caller gives, bound by a deadline, and never in a way that can
// fail a Connect.
package resolverlists

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"libcore/nikoresolvers"
)

const (
	// CheckInterval is how long after a check that completed the next may start: "at most once a day" (spec §8.1).
	CheckInterval = 24 * time.Hour
	// RetryInterval is how long after a check that did not complete (GitHub unreachable through the tunnel, its limits,
	// the deadline) the next may start. Not a day: a network that was not up cannot be allowed to hold the list back for
	// one; not often either, each is a request through a tunnel.
	RetryInterval = 6 * time.Hour
)

// Manager is the lists of one app (or one daemon): a directory of its own, the keys, the snapshot of the build.
type Manager struct {
	dir      string
	keys     nikoresolvers.Keys
	embedded *nikoresolvers.Release
	now      func() time.Time
	// checker has the keys and the floor; Client is set per check. Tests point its bases at a fake server.
	checker nikoresolvers.Checker
	notes   []string

	mu sync.Mutex
	// held is the highest of the stored release and the snapshot: what a check goes above. serving is what Pick reads
	// and changes only in Adopt: a config that runs was built from one list, and a release arriving does not change
	// what its tunnels would take until the next config is built (a tunnel whose resolvers change restarts the core).
	held, serving *nikoresolvers.Release
	checking      bool
	// last is the last check of this process, kept here as well as on disk: a store that can not be written (a read-only
	// directory, a full disk) never makes a process check more often than the intervals say. warned: the failure to
	// write was said once.
	last   checked
	warned bool
}

// New opens the store in dir, creating nothing yet. embedded is the build's snapshot (Embedded), nil when none. The
// stored release is verified against keys; one that does not verify, or was written by something else, is passed over
// (Notes says so) and the snapshot answers until a check installs a release over it.
func New(dir string, keys nikoresolvers.Keys, embedded *nikoresolvers.Release) *Manager {
	m := &Manager{dir: dir, keys: keys, embedded: embedded, now: time.Now}
	m.checker = nikoresolvers.Checker{Keys: keys, Embedded: floorOf(embedded)}
	m.held = embedded
	if release, err := load(dir, keys); err != nil {
		m.notes = append(m.notes, err.Error())
	} else if release != nil && newer(release, m.held) {
		m.held = release
	}
	m.serving = m.held
	return m
}

func floorOf(r *nikoresolvers.Release) nikoresolvers.Held {
	if r == nil {
		return nikoresolvers.Held{}
	}
	return r.Held()
}

func newer(a, b *nikoresolvers.Release) bool {
	return b == nil || a.Epoch > b.Epoch || a.Epoch == b.Epoch && a.Version > b.Version
}

// Note adds a line to Notes.
func (m *Manager) Note(line string) { m.notes = append(m.notes, line) }

// Point makes the checks read another repository on other servers: for tests, which run a fake GitHub. Nothing of the
// app calls it, and the libcore API does not expose it.
func (m *Manager) Point(repository, gitBase, rawBase string) {
	m.checker.Repository, m.checker.GitBase, m.checker.RawBase = repository, gitBase, rawBase
}

// Notes are what was passed over when the store opened: lines for the log.
func (m *Manager) Notes() []string { return append([]string(nil), m.notes...) }

// Release is the release in force: what Pick reads; nil when there is none (no snapshot, nothing installed).
func (m *Manager) Release() *nikoresolvers.Release {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.serving
}

// Adopt makes the newest release held the one in force, and says whether that changed anything. A config is built from
// one list: the caller adopts when it starts building one.
func (m *Manager) Adopt() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	changed := m.serving != m.held
	m.serving = m.held
	return changed
}

// Choices are the resolvers of the release in force for an engine ([ChoicesOf]); nothing when there is no release or it
// has no entries of the country.
func (m *Manager) Choices(engine, country string, mobile, v4, v6 bool) []Choice {
	r := m.Release()
	if r == nil {
		return nil
	}
	return ChoicesOf(r.List, engine, country, mobile, v4, v6)
}

// Describe says which release is in force and how old it is, for the diagnostics: its tag, its manifest's build time as
// an age, and where it came from. "none" when there is none.
func (m *Manager) Describe() string {
	m.mu.Lock()
	r, held := m.serving, m.held
	m.mu.Unlock()
	if r == nil {
		return "none"
	}
	source := "downloaded"
	if m.embedded != nil && r.Epoch == m.embedded.Epoch && r.Version == m.embedded.Version {
		source = "embedded"
	}
	out := fmt.Sprintf("%s, built %s ago, %s", r.Tag, age(r.Built, m.now()), source)
	if held != r {
		out += fmt.Sprintf("; %s waits for the next start", held.Tag)
	}
	return out
}

// Due says whether a check may start now: none ran in the last day, or a failed one in the last [RetryInterval]. The
// last check is the later of this process's own and the one on disk. A clock that went back makes it due once: the time
// that decides is only ever how often to ask.
func (m *Manager) Due() bool {
	m.mu.Lock()
	c := m.last
	m.mu.Unlock()
	if disk := readChecked(m.dir); disk.At > c.At {
		c = disk
	}
	if c.At == 0 {
		return true
	}
	since := m.now().Sub(time.Unix(c.At, 0))
	if since < 0 {
		return true
	}
	if c.OK {
		return since >= CheckInterval
	}
	return since >= RetryInterval
}

// record notes a check that ended, in memory and on disk; the first failure to write is returned for the caller to log.
func (m *Manager) record(ok bool) error {
	at := m.now()
	m.mu.Lock()
	m.last = checked{At: at.Unix(), OK: ok}
	warned := m.warned
	m.mu.Unlock()
	err := writeChecked(m.dir, at, ok)
	if err == nil || warned {
		return nil
	}
	m.mu.Lock()
	m.warned = true
	m.mu.Unlock()
	return err
}

// Report is what a check did.
type Report struct {
	// Skipped says the check did not run: none was due, or one was running.
	Skipped bool
	// Installed is the release the check put in the store, nil when it found none above the held one.
	Installed *nikoresolvers.Release
	// Alarms and Events are the check's (nikoresolvers.Outcome): lines for the log, never a reason to drop what is held.
	Alarms, Events []string
	// StoreError is the first failure to write the store's record of the check, said once: lines for the log. The check
	// itself is held to its interval in memory whatever the disk says.
	StoreError error
}

// ErrNoClient is a check asked for without a client: the one that goes through the running connection.
var ErrNoClient = errors.New("resolverlists: no connection to check through")

// Check looks for a newer release through client, the caller's, which dials through the running connection and
// nothing else (this package never dials). It does nothing and says Skipped when no check is due, or one is running;
// force skips the first. A completed check, with or without a new release, is recorded and holds the next for a day; a
// failed one, its deadline included, for [RetryInterval]. The one thing not recorded is a ctx that was cancelled
// (context.Canceled: the connection went, or the program is ending), which is not the check's failure: it is asked again
// at the next connection. The release it finds is stored (atomically) and held for the next Adopt: Pick does not change
// under a config that runs. ctx bounds it, as the Checker's own deadline does; a ctx whose deadline is shorter than the
// Checker's ends the check as a failed one, recorded.
func (m *Manager) Check(ctx context.Context, client *http.Client, force bool) (Report, error) {
	if client == nil {
		return Report{}, ErrNoClient
	}
	m.mu.Lock()
	if m.checking {
		m.mu.Unlock()
		return Report{Skipped: true}, nil
	}
	m.mu.Unlock()
	if !force && !m.Due() {
		return Report{Skipped: true}, nil
	}
	m.mu.Lock()
	if m.checking {
		m.mu.Unlock()
		return Report{Skipped: true}, nil
	}
	m.checking = true
	held := floorOf(m.held)
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.checking = false
		m.mu.Unlock()
	}()

	checker := m.checker
	checker.Client = client
	outcome, err := checker.Check(ctx, held)
	report := Report{Alarms: outcome.Alarms, Events: outcome.Events}
	if err != nil {
		if !errors.Is(ctx.Err(), context.Canceled) {
			report.StoreError = m.record(false)
		}
		return report, err
	}
	if release := outcome.Release; release != nil {
		if err := save(m.dir, release); err != nil {
			report.StoreError = m.record(false)
			return report, fmt.Errorf("resolverlists: the release %s is not kept: %w", release.Tag, err)
		}
		m.mu.Lock()
		if newer(release, m.held) {
			m.held = release
		}
		m.mu.Unlock()
		report.Installed = release
	}
	report.StoreError = m.record(true)
	return report, nil
}
