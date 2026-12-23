package nikorules

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The store: the lists on a device's disk and their state (rules-v1 §7, FORMAT.md §8, §9 step 6).
//
// Its directory is the caller's (Android: the app's files dir; the desktop daemon: the user's store dir); the store
// never chooses it, and two users never share one. In it:
//
//	state.json                       the state: the accepted version of each epoch, the manifest in use and its
//	                                 files there, the nodes' own sets, the freshness, the other parts' state
//	manifest/<sha256>.json           a verified manifest, its bytes as fetched
//	sets/<sha256><suffix>            a file of the lists, named by its SHA-256 and its form's suffix (.srs,
//	                                 .entries.json, .txt)
//	own/<sha256>.srs                 the rule-set built from a node's own set, named by the SHA-256 of its text
//	tmp/                             the store's own temporary files, written under the lock only
//	incoming/                        the callers' downloads (incomingFile)
//	lock                             the lock
//
// No file is named by a tag ("own:con" and "nul" are tags, and reserved names on Windows) or by a node's id.
//
// Every file but state.json is written once under its final name and never changed: written in tmp/, synced, renamed
// into place, its directory synced. state.json is the one root: it names what is in use, and it is replaced the same
// way, so its rename is the moment a change happens. A crash at any point leaves the state before or the state after,
// never a mix: what was placed and is not named yet goes at the next change.
//
// So a version reaches the core whole. A running core keeps the files of its config, which never change under it (a
// stable path rewritten set by set would be reloaded by the core set by set, a version beside another); a set that
// changes changes its path, so the plan changes and the core starts again with all the files of the new version
// ("A plan change restarts the core"). A set the same in two versions keeps its path. A file the config of a running
// core names is held (hold) and never removed; what a change let go and nobody holds stays a while (keepFor), for a
// config built just before, and then goes.
//
// Every change, and every read that must be consistent, runs under an exclusive file lock (flock on unix, LockFileEx
// on Windows), and reads the state from the disk again: Android's UI and its :bg service open one directory, and a
// daemon may run twice.
//
// For the other parts of the package (the sync, the check against GitHub, the snapshot) the store has, each under the
// lock: accepted, install (a verified manifest and the files of it fetched; the files of a version switch together),
// offer and reference (a timestamp and a Date for the freshness), setOwn (a node's own sets), have (what Resolve
// takes), settle (a plan held to the files there), hold and release (the files of a running config), entries, status,
// incomingFile, and the parts' own state in state.json (session.part and session.setPart, through change and read).

// Core is what the store needs of the core: the package imports none, so the caller gives it (libcore/ruleset's
// CheckEnforced and WriteEnforced).
type Core struct {
	// Check says whether the file at path is a rule-set of the lists as the core reads it, and what it holds, in the
	// bits of libcore/ruleset (1 names, 2 subnets): exactly one headless default rule of names and/or subnets (none
	// for an empty set) with nothing else in it (no query_type, no package, no invert), in a format the core loads. A
	// set's names and subnets must be in that one rule: a rule of subnets alone beside one of names would take every
	// name in a DNS rule. Required.
	Check func(path string) (kinds int, err error)
	// Build writes the rule-set of a node's own set, read from its text, to w: one headless default rule of the
	// suffixes (domain_suffix) and the prefixes (ip_cidr), none for an empty set, which Check takes. Without it a
	// node's own set is never there.
	Build func(w io.Writer, suffixes, cidrs []string) error
}

// Store is the lists on disk and their state: the accepted version of the epoch, the manifest in use, the sets, the
// freshness and the check against GitHub. Its fields are its own; the callers hold a pointer and use its methods.
type Store struct {
	dir   string // absolute
	trust Trust
	clock Clock
	core  Core

	// mu: one operation of this Store at a time; the file lock orders them with other processes and other Stores
	mu sync.Mutex
	// cut is the tests' crash: called before each step of a write, an error stops the change there
	cut func(step string) error
	// refused is what Open found broken and dropped, for the status
	refused []Alarm
	// cache is the manifest in use as last verified, by its SHA-256: its file never changes under its name
	cache *Manifest
	// packages is the device's check of a set's records (SetPackages); nil: no set has packages
	packages func(tag string, entries []Entry) []string
}

// The layout.
const (
	stateName   = "state.json"
	lockName    = "lock"
	dirManifest = "manifest"
	dirSets     = "sets"
	dirOwn      = "own"
	dirTmp      = "tmp"
	dirIncoming = "incoming"

	stateVersion = 1
)

// keepFor is how long a file a change let go stays: a core that is starting with the plan of before (Android's :bg
// service while the UI syncs) still finds its files. It is held against the device's clock both ways, so a clock
// moved far lets the file go sooner and never keeps it for good.
const keepFor = 10 * time.Minute

// incomingAge is how old a caller's download may be before Open takes it for one a run that ended left.
const incomingAge = 24 * time.Hour

// Open opens the store in dir, making it when it is not there, with the trust of the build, the clock, and the check
// that a file is a rule-set the core loads (libcore/ruleset's, given as a function: this package imports no core).
// A store opened so has no builder of a node's own sets, which are then never there: OpenCore gives both.
func Open(dir string, t Trust, c Clock, checkSRS func(path string) (kinds int, err error)) (*Store, error) {
	return OpenCore(dir, t, c, Core{Check: checkSRS})
}

// OpenCore opens the store in dir as Open does, with what the core gives (Core). On the way it checks again what the
// state names: the manifest in use under the trust given (its signatures, its epoch), its timestamp under the
// manifest's freshness keys, every file's size and SHA-256 as the manifest has them and what the core reads in it,
// every own set's rule-set. What fails is dropped and removed, never used, and is in the status's alarms.
func OpenCore(dir string, t Trust, c Clock, core Core) (*Store, error) {
	if core.Check == nil {
		return nil, errors.New("nikorules: the store needs the core's check of a rule-set")
	}
	if c == nil {
		return nil, errors.New("nikorules: the store needs a clock")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	for _, sub := range []string{"", dirManifest, dirSets, dirOwn, dirTmp, dirIncoming} {
		if err := os.MkdirAll(filepath.Join(abs, sub), 0o700); err != nil {
			return nil, err
		}
	}
	s := &Store{dir: abs, trust: t, clock: c, core: core}
	if err := s.change(func(x *session) error { return x.recheck() }); err != nil {
		return nil, err
	}
	return s, nil
}

// state is state.json. Nothing in it is trusted beyond the device's own memory: every name of a file in it is held to
// its grammar on reading (sane), and what it says of the lists is held again against the verified manifest.
type state struct {
	V int `json:"v"`
	// Accepted is the version accepted last in each epoch, by the epoch in decimal: "The accepted version only grows,
	// and it is kept per epoch" (FORMAT.md §8). Another epoch's stays as it is.
	Accepted map[string]acceptedVersion `json:"accepted,omitempty"`
	// Manifest is the manifest in use and its files there; nil with none.
	Manifest *inUse `json:"manifest,omitempty"`
	// Own is the nodes' own sets that are there, by the node's id.
	Own map[string][]ownSet `json:"own,omitempty"`
	// Held is the files the config of a running core names, by the caller's name of that config (hold): never
	// removed while held.
	Held map[string][]string `json:"held,omitempty"`
	// Keep is the files a change let go, by their path in the directory, with the device's time then (keepFor).
	Keep map[string]int64 `json:"keep,omitempty"`
	// Freshness is the freshness of the manifest in use (freshness.go), kept here whole.
	Freshness Freshness `json:"freshness"`
	// Parts is the other parts' state (the sync, the check against GitHub, the snapshot), each its own JSON.
	Parts map[string]json.RawMessage `json:"parts,omitempty"`
}

type acceptedVersion struct {
	Version uint64 `json:"version"`
	SHA256  string `json:"sha256"`
}

// inUse is the manifest in use: its bytes are manifest/<SHA256>.json.
type inUse struct {
	Version uint64 `json:"version"`
	SHA256  string `json:"sha256"`
	// Source: SourceNode, SourceGitHub or SourceSnapshot.
	Source string `json:"source"`
	// Sigs is the texts of its signature files that hold under the trust, whichever key's.
	Sigs []string `json:"sigs"`
	// MLDSA is the ML-DSA-65 signature files that hold beside them; none in a state written before 1.71.0.
	MLDSA MLDSAFiles `json:"mldsa,omitempty"`
	// Files is the files of the manifest that are there and checked, by their name in the manifest.
	Files map[string]present `json:"files,omitempty"`
	// Timestamp is the verified timestamp of this manifest signed latest; nil with none.
	Timestamp *keptTimestamp `json:"timestamp,omitempty"`
}

// present is a file of the manifest that is there: sets/<SHA256><its form's suffix>.
type present struct {
	SHA256 string `json:"sha256"`
	// Kinds is what the core read in a rule-set (1 names, 2 subnets); 0 for another form.
	Kinds int `json:"kinds"`
}

type keptTimestamp struct {
	Raw    string `json:"raw"`
	Sig    string `json:"sig"`
	Signed int64  `json:"signed"`
}

// ownSet is a node's own set that is there: its rule-set is own/<SHA256>.srs, built from the text of that SHA-256.
type ownSet struct {
	Tag string `json:"tag"`
	// SHA256 and Size are the text's, as the subscription gives them.
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	// SRS and SRSSize are the built rule-set's, held again at Open.
	SRS     string `json:"srs"`
	SRSSize int64  `json:"srs_size"`
	Kinds   int    `json:"kinds"`
	// Names and Subnets count the text's suffix: and cidr: lines; IPv4 and IPv6 are the space they cover (coverage),
	// for the screen.
	Names   int    `json:"names"`
	Subnets int    `json:"subnets"`
	IPv4    uint64 `json:"ipv4"`
	IPv6    uint64 `json:"ipv6_64"`
}

func newState() *state {
	return &state{V: stateVersion}
}

func epochKey(epoch uint64) string {
	return strconv.FormatUint(epoch, 10)
}

func (st *state) accepted(epoch uint64) Accepted {
	a := st.Accepted[epochKey(epoch)]
	return Accepted{Version: a.Version, SHA256: a.SHA256}
}

// The paths of the files in the directory, with "/".
func manifestRel(sha string) string  { return dirManifest + "/" + sha + ".json" }
func setRel(sha, form string) string { return dirSets + "/" + sha + formSuffix[form] }
func ownRel(sha string) string       { return dirOwn + "/" + sha + ".srs" }

func (s *Store) path(rel string) string {
	return filepath.Join(s.dir, filepath.FromSlash(rel))
}

// sane drops from a state read from the disk what no file's name may be built from: a SHA-256 that is not 64
// lower-case hex digits (a path, "..") or a name outside its grammar.
func (st *state) sane() {
	for epoch, a := range st.Accepted {
		if _, err := strconv.ParseUint(epoch, 10, 64); err != nil || a.SHA256 != "" && !isSHA256(a.SHA256) {
			delete(st.Accepted, epoch)
		}
	}
	if in := st.Manifest; in != nil {
		if !isSHA256(in.SHA256) {
			st.Manifest = nil
		} else {
			for name, p := range in.Files {
				if _, _, ok := SplitName(name); !ok || !isSHA256(p.SHA256) {
					delete(in.Files, name)
				}
			}
		}
	}
	for node, list := range st.Own {
		var kept []ownSet
		for _, o := range list {
			if ownTag(o.Tag) && isSHA256(o.SHA256) && isSHA256(o.SRS) {
				kept = append(kept, o)
			}
		}
		if len(kept) == 0 {
			delete(st.Own, node)
		} else {
			st.Own[node] = kept
		}
	}
	for rel := range st.Keep {
		if !managed(rel) {
			delete(st.Keep, rel)
		}
	}
	for slot, list := range st.Held {
		var kept []string
		for _, rel := range list {
			if managed(rel) {
				kept = append(kept, rel)
			}
		}
		if len(kept) == 0 {
			delete(st.Held, slot)
		} else {
			st.Held[slot] = kept
		}
	}
}

// managed says whether rel is the name of a file the store writes in manifest/, sets/ or own/.
func managed(rel string) bool {
	dir, name, ok := strings.Cut(rel, "/")
	if !ok || len(name) < 2*sha256.Size || !isSHA256(name[:2*sha256.Size]) {
		return false
	}
	switch suffix := name[2*sha256.Size:]; dir {
	case dirManifest:
		return suffix == ".json"
	case dirSets:
		return suffix == ".srs" || suffix == ".txt" || suffix == ".entries.json"
	case dirOwn:
		return suffix == ".srs"
	}
	return false
}

// named is every file the state names or holds: what no change removes.
func (st *state) named() map[string]bool {
	out := st.refs()
	for _, list := range st.Held {
		for _, rel := range list {
			out[rel] = true
		}
	}
	return out
}

// refs is every file the state names as the lists'.
func (st *state) refs() map[string]bool {
	out := map[string]bool{}
	if in := st.Manifest; in != nil {
		out[manifestRel(in.SHA256)] = true
		for name, p := range in.Files {
			if _, form, ok := SplitName(name); ok {
				out[setRel(p.SHA256, form)] = true
			}
		}
	}
	for _, list := range st.Own {
		for _, o := range list {
			out[ownRel(o.SHA256)] = true
		}
	}
	return out
}

// ownTag: a node's own set's tag, own:[a-z0-9][a-z0-9-]{0,31} (the format decisions of 2026-12-05, h).
func ownTag(tag string) bool {
	name, ok := strings.CutPrefix(tag, OwnPrefix)
	if !ok || name == "" || len(name) > 32 || name[0] == '-' {
		return false
	}
	for i := 0; i < len(name); i++ {
		if c := name[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// session is one operation under the lock: the state as read from the disk, which a change changes in place.
type session struct {
	s  *Store
	st *state
	// was is the state as read, written out: a change that leaves it so writes nothing
	was []byte
	// old is the files the state named or held when read
	old map[string]bool
	// discard is files let go that go at once, not kept: those found broken
	discard map[string]bool
	// m is the manifest in use, verified, once asked for
	m *Manifest
}

// locked runs fn under the lock with the state as it is on the disk now.
func (s *Store) locked(fn func(x *session) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.OpenFile(filepath.Join(s.dir, lockName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := lockFile(f); err != nil {
		return err
	}
	defer unlockFile(f)
	x, err := s.load()
	if err != nil {
		return err
	}
	return fn(x)
}

// read runs fn under the lock: a consistent read. What fn changes is not written.
func (s *Store) read(fn func(x *session) error) error {
	return s.locked(fn)
}

// change runs fn under the lock and writes the state it leaves, then removes the files no longer named. An error of
// fn writes nothing: the state stays as it was, and what fn placed goes at the next change.
func (s *Store) change(fn func(x *session) error) error {
	return s.locked(func(x *session) error {
		// leftovers of a write that failed or was cut short by a crash: nothing writes there without the lock
		if err := s.clearTmp(); err != nil {
			return err
		}
		if err := fn(x); err != nil {
			return err
		}
		return x.commit()
	})
}

func (s *Store) load() (*session, error) {
	st := newState()
	raw, err := os.ReadFile(filepath.Join(s.dir, stateName))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		var read state
		// a state of another version, or unreadable, is taken as none: the files it named go at the next change, and
		// the accepted versions with it (only a broken disk or a later build's store comes here)
		if json.Unmarshal(raw, &read) == nil && read.V == stateVersion {
			st = &read
			st.sane()
		}
	}
	was, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	return &session{s: s, st: st, was: was, old: st.named(), discard: map[string]bool{}}, nil
}

// commit writes the state when it changed and removes what it no longer names, holds nor keeps. A file found broken
// (discard) goes at once, held or not.
func (x *session) commit() error {
	st := x.st
	now := x.s.clock.Wall().Unix()
	refs := st.named()
	for rel := range x.discard {
		delete(refs, rel)
	}
	if st.Keep == nil {
		st.Keep = map[string]int64{}
	}
	for rel := range x.old {
		if _, kept := st.Keep[rel]; !refs[rel] && !x.discard[rel] && !kept {
			st.Keep[rel] = now
		}
	}
	for rel, at := range st.Keep {
		if since := time.Duration(now-at) * time.Second; refs[rel] || x.discard[rel] || since >= keepFor || since <= -keepFor {
			delete(st.Keep, rel)
		}
	}
	if len(st.Keep) == 0 {
		st.Keep = nil
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if !bytes.Equal(data, x.was) {
		if err := x.s.writeFile(stateName, data); err != nil {
			return err
		}
		x.was = data
	}
	return x.s.collect(refs, st.Keep)
}

// collect removes the files of manifest/, sets/ and own/ that are neither named, held nor kept. A file that cannot be
// removed now (on Windows, while something reads it) goes at a later change.
func (s *Store) collect(refs map[string]bool, keep map[string]int64) error {
	for _, dir := range []string{dirManifest, dirSets, dirOwn} {
		entries, err := os.ReadDir(filepath.Join(s.dir, dir))
		if err != nil {
			return err
		}
		for _, entry := range entries {
			rel := dir + "/" + entry.Name()
			if _, kept := keep[rel]; refs[rel] || kept || entry.IsDir() {
				continue
			}
			if err := s.step("remove " + rel); err != nil {
				return err
			}
			_ = os.Remove(s.path(rel))
		}
	}
	return nil
}

func (s *Store) clearTmp() error {
	dir := filepath.Join(s.dir, dirTmp)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		_ = os.RemoveAll(filepath.Join(dir, entry.Name()))
	}
	return nil
}

// step is a point a crash may come at; the tests' cut stops there.
func (s *Store) step(name string) error {
	if s.cut != nil {
		return s.cut(name)
	}
	return nil
}

// stage writes a new file in tmp/ with write and syncs it.
func (s *Store) stage(write func(w io.Writer) error) (path string, err error) {
	if err := s.step("stage: create"); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Join(s.dir, dirTmp), "w-*")
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			f.Close()
		}
	}()
	if err := s.step("stage: write"); err != nil {
		return "", err
	}
	if err := write(f); err != nil {
		return "", err
	}
	if err := s.step("stage: fsync"); err != nil {
		return "", err
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return f.Name(), nil
}

// place renames a staged file to its final name and syncs the directory, so that the state never names a file a
// crash of the system could take back.
func (s *Store) place(staged, rel string) error {
	if err := s.step(rel + ": rename"); err != nil {
		return err
	}
	final := s.path(rel)
	if err := os.Rename(staged, final); err != nil {
		return err
	}
	if err := s.step(rel + ": fsync dir"); err != nil {
		return err
	}
	return syncDir(filepath.Dir(final))
}

// writeFile writes rel whole, atomically.
func (s *Store) writeFile(rel string, data []byte) error {
	staged, err := s.stage(func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
	if err != nil {
		return err
	}
	return s.place(staged, rel)
}

// refuse keeps what Open found broken, for the status.
func (s *Store) refuse(code, detail string) {
	s.refused = append(s.refused, Alarm{Code: code, Detail: detail})
}

// manifest is the manifest in use, verified under the trust (its signatures, its epoch) and its bytes' SHA-256 the
// state's; nil with none.
func (x *session) manifest() (*Manifest, error) {
	in := x.st.Manifest
	if in == nil {
		return nil, nil
	}
	if x.m != nil {
		return x.m, nil
	}
	if c := x.s.cache; c != nil && c.SHA256 == in.SHA256 {
		x.m = c
		return c, nil
	}
	raw, err := readAtMost(x.s.path(manifestRel(in.SHA256)), MaxManifestSize)
	if err != nil {
		return nil, err
	}
	// the floor of the accepted version was the install's: the manifest in use was not below it then, and the
	// snapshot's may be below it on purpose
	m, err := VerifyManifest(x.s.trust, raw, in.Sigs, in.MLDSA, Accepted{})
	if err != nil {
		return nil, err
	}
	if m.SHA256 != in.SHA256 {
		return nil, fmt.Errorf("%w: manifest/%s.json is %s", ErrFileHash, in.SHA256, m.SHA256)
	}
	x.m, x.s.cache = m, m
	return m, nil
}

// readAtMost reads a file of at most limit bytes; a longer one is ErrTooLarge.
func readAtMost(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("%w: %s is over %d bytes", ErrTooLarge, path, limit)
	}
	return raw, nil
}

// fileByName is the manifest's file of a name.
func fileByName(m *Manifest, name string) (File, bool) {
	for _, f := range m.Files {
		if f.Name == name {
			return f, true
		}
	}
	return File{}, false
}

// recheck is Open's: what the state names is checked again, and what fails is dropped and removed.
func (x *session) recheck() error {
	st := x.st
	if in := st.Manifest; in != nil {
		m, err := x.manifest()
		if err != nil {
			x.s.refuse(AlarmManifestRefused, fmt.Sprintf("version %d: %v", in.Version, err))
			x.discard[manifestRel(in.SHA256)] = true
			for name, p := range in.Files {
				if _, form, ok := SplitName(name); ok {
					x.discard[setRel(p.SHA256, form)] = true
				}
			}
			st.Manifest = nil
		} else {
			in.Version = m.Version
			if ts := in.Timestamp; ts != nil {
				if _, err := VerifyTimestamp(m, []byte(ts.Raw), ts.Sig); err != nil {
					in.Timestamp = nil
				}
			}
			names := make([]string, 0, len(in.Files))
			for name := range in.Files {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				p := in.Files[name]
				_, form, _ := SplitName(name)
				rel := setRel(p.SHA256, form)
				f, ok := fileByName(m, name)
				if !ok || f.SHA256 != p.SHA256 {
					delete(in.Files, name)
					continue
				}
				kinds, err := x.s.checkSet(x.s.path(rel), f)
				if err != nil {
					x.s.refuse(AlarmFileRefused, fmt.Sprintf("%s: %v", name, err))
					x.discard[rel] = true
					delete(in.Files, name)
					continue
				}
				in.Files[name] = present{SHA256: p.SHA256, Kinds: kinds}
			}
			// the freshness is of the manifest in use
			st.Freshness.Install(m)
		}
	}
	nodes := make([]string, 0, len(st.Own))
	for node := range st.Own {
		nodes = append(nodes, node)
	}
	sort.Strings(nodes)
	for _, node := range nodes {
		var kept []ownSet
		for _, o := range st.Own[node] {
			kinds, err := x.s.checkBuilt(o)
			if err != nil {
				x.s.refuse(AlarmFileRefused, fmt.Sprintf("%s of node %s: %v", o.Tag, node, err))
				x.discard[ownRel(o.SHA256)] = true
				continue
			}
			o.Kinds = kinds
			kept = append(kept, o)
		}
		if len(kept) == 0 {
			delete(st.Own, node)
		} else {
			st.Own[node] = kept
		}
	}
	x.s.sweepIncoming()
	return nil
}

// checkSet holds a file of the manifest to it before it counts as there: its size and SHA-256 (CheckFile), then what
// is in it. A rule-set: of the srs_version the manifest gives, one the core loads (1 … MaxSRSVersion; a higher one
// is that set «not available»), of one rule of names and/or subnets as the core reads it (Core.Check). Records: as
// ParseEntries reads them. Text: as parseText reads it.
func (s *Store) checkSet(path string, f File) (kinds int, err error) {
	if err := CheckFile(path, f); err != nil {
		return 0, err
	}
	switch f.Form {
	case FormSRS:
		if f.SRSVersion < 1 || f.SRSVersion > MaxSRSVersion {
			return 0, fmt.Errorf("%w: %s is of the format %d, the core reads 1 to %d", ErrSRSVersion, f.Name, f.SRSVersion, MaxSRSVersion)
		}
		head := make([]byte, 4)
		file, err := os.Open(path)
		if err != nil {
			return 0, err
		}
		_, err = io.ReadFull(file, head)
		file.Close()
		// a rule-set starts "SRS" and its format's number (sing-box common/srs): the manifest's
		if err != nil || string(head[:3]) != "SRS" || uint64(head[3]) != f.SRSVersion {
			return 0, fmt.Errorf("%w: %s is not a rule-set of the format %d", ErrFormat, f.Name, f.SRSVersion)
		}
		kinds, err := s.core.Check(path)
		if err != nil {
			return 0, fmt.Errorf("%w: %s: %v", ErrFormat, f.Name, err)
		}
		if kinds&^3 != 0 {
			return 0, fmt.Errorf("%w: %s holds the kinds %d", ErrFormat, f.Name, kinds)
		}
		return kinds, nil
	case FormEntries:
		raw, err := readAtMost(path, MaxFileSize)
		if err != nil {
			return 0, err
		}
		if _, err := ParseEntries(raw); err != nil {
			return 0, err
		}
	case FormText:
		raw, err := readAtMost(path, MaxFileSize)
		if err != nil {
			return 0, err
		}
		if _, err := parseText(raw, 0); err != nil {
			return 0, err
		}
	default:
		return 0, fmt.Errorf("%w: %s in the form %q", ErrFormat, f.Name, f.Form)
	}
	return 0, nil
}

// checkBuilt holds an own set's rule-set to what was built (its SHA-256 and size) and has the core read it again.
func (s *Store) checkBuilt(o ownSet) (int, error) {
	path := s.path(ownRel(o.SHA256))
	if err := CheckFile(path, File{Name: o.Tag, Form: FormSRS, SHA256: o.SRS, Size: o.SRSSize}); err != nil {
		return 0, err
	}
	kinds, err := s.core.Check(path)
	if err != nil {
		return 0, fmt.Errorf("%w: %s: %v", ErrFormat, o.Tag, err)
	}
	if want := ownKinds(o.Names, o.Subnets); kinds != want {
		return 0, fmt.Errorf("%w: %s holds the kinds %d, built of %d names and %d subnets", ErrFormat, o.Tag, kinds, o.Names, o.Subnets)
	}
	return kinds, nil
}

// ownKinds is what the rule-set of a text holds: 1 with names, 2 with subnets.
func ownKinds(names, subnets int) int {
	kinds := 0
	if names > 0 {
		kinds |= 1
	}
	if subnets > 0 {
		kinds |= 2
	}
	return kinds
}

// sweepIncoming removes the callers' downloads older than incomingAge: a run that ended left them. Their times are
// the system's, and so is the time they are held against.
func (s *Store) sweepIncoming() {
	dir := filepath.Join(s.dir, dirIncoming)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	now := time.Now()
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if age := now.Sub(info.ModTime()); age > incomingAge || age < -incomingAge {
			_ = os.RemoveAll(filepath.Join(dir, entry.Name()))
		}
	}
}

// incomingFile is a new empty file for a caller's download (Source.Get's out) in the store's directory, so that
// install and setOwn copy it on one disk. The caller removes it when done; Open removes those a day old.
func (s *Store) incomingFile() (string, error) {
	f, err := os.CreateTemp(filepath.Join(s.dir, dirIncoming), "get-*")
	if err != nil {
		return "", err
	}
	return f.Name(), f.Close()
}

// part reads the named part's state into v; false when there is none.
func (x *session) part(name string, v any) (bool, error) {
	raw, ok := x.st.Parts[name]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, v)
}

// setPart keeps v as the named part's state; nil removes it.
func (x *session) setPart(name string, v any) error {
	if v == nil {
		delete(x.st.Parts, name)
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if x.st.Parts == nil {
		x.st.Parts = map[string]json.RawMessage{}
	}
	x.st.Parts[name] = raw
	return nil
}

// sha256File is the SHA-256 and the size of a file.
func sha256File(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
