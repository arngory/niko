package nikorules

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"libcore/nikosig"
)

// The store's operations for the sync, the check against GitHub and the snapshot. Each runs under the lock with the
// state as it is on the disk then, so two processes never act on what the other has changed under them.

// accepted is the version accepted in the build's epoch.
func (s *Store) accepted() Accepted {
	var out Accepted
	_ = s.read(func(x *session) error {
		out = x.st.accepted(s.trust.Epoch)
		return nil
	})
	return out
}

// install puts the manifest of raw in use: the bytes of a manifest.json as fetched, the texts of its signature files
// (ManifestSignatureNames) and its ML-DSA-65 ones, from source (SourceNode, SourceGitHub, SourceSnapshot), with the
// files of it the caller fetched, files, by their name in the manifest to the path of the download.
//
// The manifest is verified under the lock against the version accepted in the build's epoch (VerifyManifest: a lists
// key of the trust, the trusted comment, the epoch; not below the accepted version, nor the accepted version with
// another SHA-256), and on any error nothing changes. Once verified it is in use whatever the clock says (FORMAT.md
// §9 step 6), and the accepted version of the epoch moves to it; a snapshot's never moves it and is verified with no
// floor (SourceSnapshot: when the snapshot is put in use is the snapshot's to say).
//
// "A reader moves to a version's files all together, never to some files of one version and some of another"
// (FORMAT.md §9 step 6): with another manifest every file there is of the new one, those the store had already
// (the same SHA-256 and form) and those given; a set that is in it and is not there yet waits for its file. Every
// file given is checked before it counts (checkSet); one that fails is in refused by its name, is not there, and
// changes nothing else. The same manifest again only adds the files given and the signatures that hold.
func (s *Store) install(raw []byte, sigs []string, mldsa MLDSAFiles, source string, files map[string]string) (m *Manifest, refused map[string]error, err error) {
	refused = map[string]error{}
	switch source {
	case SourceNode, SourceGitHub, SourceSnapshot:
	default:
		return nil, nil, fmt.Errorf("nikorules: install from %q", source)
	}
	err = s.change(func(x *session) error {
		st := x.st
		floor := st.accepted(s.trust.Epoch)
		if source == SourceSnapshot {
			floor = Accepted{}
		}
		var err error
		if m, err = VerifyManifest(s.trust, raw, sigs, mldsa, floor); err != nil {
			return err
		}
		// the signatures kept are those that hold, each on its own, under the trust
		var holding []string
		held := MLDSAFiles{}
		for _, signer := range s.trust.signers() {
			for _, sig := range sigs {
				comments, err := signedComments([]nikosig.Verifier{signer}, []string{sig}, mldsa, raw)
				if err != nil || !slices.Contains(comments, trustedComment(m)) || slices.Contains(holding, sig) {
					continue
				}
				holding = append(holding, sig)
				if file, id := mldsa.of(signer); id != "" {
					held[id] = file
				}
			}
		}
		if in := st.Manifest; in != nil && in.SHA256 == m.SHA256 {
			for _, sig := range holding {
				if !slices.Contains(in.Sigs, sig) {
					in.Sigs = append(in.Sigs, sig)
				}
			}
			if in.MLDSA == nil && len(held) > 0 {
				in.MLDSA = MLDSAFiles{}
			}
			maps.Copy(in.MLDSA, held)
		} else {
			// what is there already, by the file's path: a file of the old version with the bytes of the new one's
			// is the new one's, once held to the new one's entry (its size, its srs_version)
			had := map[string]bool{}
			if in != nil {
				for name, p := range in.Files {
					if _, form, ok := SplitName(name); ok {
						had[setRel(p.SHA256, form)] = true
					}
				}
			}
			next := &inUse{Version: m.Version, SHA256: m.SHA256, Source: source, Sigs: holding, MLDSA: held, Files: map[string]present{}}
			for _, f := range m.Files {
				if rel := setRel(f.SHA256, f.Form); had[rel] {
					if kinds, err := s.checkSet(s.path(rel), f); err == nil {
						next.Files[f.Name] = present{SHA256: f.SHA256, Kinds: kinds}
					}
				}
			}
			if err := s.writeFile(manifestRel(m.SHA256), raw); err != nil {
				return err
			}
			st.Manifest = next
			st.Freshness.Install(m)
		}
		x.m, s.cache = m, m
		if source != SourceSnapshot {
			if st.Accepted == nil {
				st.Accepted = map[string]acceptedVersion{}
			}
			st.Accepted[epochKey(s.trust.Epoch)] = acceptedVersion{Version: m.Version, SHA256: m.SHA256}
		}

		names := make([]string, 0, len(files))
		for name := range files {
			names = append(names, name)
		}
		sort.Strings(names)
		in := st.Manifest
		for _, name := range names {
			f, ok := fileByName(m, name)
			if !ok {
				refused[name] = fmt.Errorf("%w: %s is not a file of manifest %d", ErrFormat, name, m.Version)
				continue
			}
			if p, ok := in.Files[name]; ok && p.SHA256 == f.SHA256 {
				continue
			}
			rel := setRel(f.SHA256, f.Form)
			// the same bytes under another name of the manifest are there already: held to this name's entry
			if presentAt(in, rel) {
				kinds, bad := s.checkSet(s.path(rel), f)
				if bad != nil {
					refused[name] = bad
				} else {
					in.Files[name] = present{SHA256: f.SHA256, Kinds: kinds}
				}
				continue
			}
			kinds, bad, err := s.take(files[name], f, rel)
			if err != nil {
				return err
			}
			if bad != nil {
				refused[name] = bad
				continue
			}
			in.Files[name] = present{SHA256: f.SHA256, Kinds: kinds}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return m, refused, nil
}

// presentAt says whether a file of the manifest there is at rel.
func presentAt(in *inUse, rel string) bool {
	for name, p := range in.Files {
		if _, form, ok := SplitName(name); ok && setRel(p.SHA256, form) == rel {
			return true
		}
	}
	return false
}

// take copies the download at src to tmp/, checks the copy as the manifest's file f, and places it at rel. bad is why
// the file was refused; err a failure of the store's own disk, which stops the change. A file already at rel (kept or
// held from before) is taken as it is when it is f, so nothing is renamed over a file a core may be reading.
func (s *Store) take(src string, f File, rel string) (kinds int, bad error, err error) {
	if kinds, err := s.checkSet(s.path(rel), f); err == nil {
		return kinds, nil, nil
	}
	in, openErr := os.Open(src)
	if openErr != nil {
		return 0, openErr, nil
	}
	defer in.Close()
	// a byte past the manifest's size, so that CheckFile sees a longer file is longer
	staged, err := s.stage(func(w io.Writer) error {
		_, err := io.Copy(w, io.LimitReader(in, f.Size+1))
		return err
	})
	if err != nil {
		return 0, nil, err
	}
	if kinds, bad = s.checkSet(staged, f); bad != nil {
		_ = os.Remove(staged)
		return 0, bad, nil
	}
	return kinds, nil, s.place(staged, rel)
}

// offer takes a timestamp.json and the text of its .minisig for the manifest in use: verified under the manifest's
// freshness keys (VerifyTimestamp) and offered to its freshness (Freshness.Offer). The latest signed of those that
// verified and were not refused is kept with the manifest, checked again at Open. The freshness's own refusal
// (ErrSignedAhead) is answered after its state is kept.
func (s *Store) offer(raw []byte, sig string) (*Timestamp, error) {
	var ts *Timestamp
	var refused error
	err := s.change(func(x *session) error {
		m, err := x.manifest()
		if err != nil {
			return err
		}
		if m == nil {
			return fmt.Errorf("%w: no manifest in use", ErrTimestampManifest)
		}
		if ts, err = VerifyTimestamp(m, raw, sig); err != nil {
			return err
		}
		if refused = x.st.Freshness.Offer(s.clock, ts); refused == nil {
			if kept := x.st.Manifest.Timestamp; kept == nil || ts.Signed > kept.Signed {
				x.st.Manifest.Timestamp = &keptTimestamp{Raw: string(raw), Sig: sig, Signed: ts.Signed}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ts, refused
}

// reference takes a Date just read from GitHub for the freshness (Freshness.Reference). Its refusal (ErrDateBehind)
// is answered after the count of it is kept.
func (s *Store) reference(date time.Time) error {
	var refused error
	err := s.change(func(x *session) error {
		refused = x.st.Freshness.Reference(s.clock, date)
		return nil
	})
	if err != nil {
		return err
	}
	return refused
}

// setOwn makes a node's own sets those of sets that are own (FieldSet.Own) and there: one built before from the same
// text (by its SHA-256 and size), or one whose text the caller fetched, texts by the SHA-256 to the path of the
// download. A text is held to the subscription's size and SHA-256, read strictly (parseText, MaxOwnSetLines lines at
// most) and built into a rule-set by Core.Build, which Core.Check must take as holding what the text has; one that
// fails is in refused by its tag and is not there. Over the bounds (MaxOwnSets sets, MaxOwnSetSize each,
// MaxOwnSetsTotal in all) none is taken, as the field's parser does. A set not fetched is not there: its rules wait.
func (s *Store) setOwn(node string, sets []FieldSet, texts map[string]string) (refused map[string]error, err error) {
	refused = map[string]error{}
	var own []FieldSet
	var total int64
	for _, set := range sets {
		if set.Own {
			own = append(own, set)
			total += max(set.Size, 0)
		}
	}
	err = s.change(func(x *session) error {
		st := x.st
		if len(own) > MaxOwnSets || total > MaxOwnSetsTotal {
			for _, set := range own {
				refused[set.Tag] = fmt.Errorf("%w: %d own sets of %d bytes in all, at most %d and %d", ErrTooLarge,
					len(own), total, MaxOwnSets, MaxOwnSetsTotal)
			}
			delete(st.Own, node)
			return nil
		}
		built := map[string]ownSet{}
		for _, list := range st.Own {
			for _, o := range list {
				built[o.SHA256] = o
			}
		}
		var next []ownSet
		seen := map[string]bool{}
		for _, set := range own {
			switch {
			case !ownTag(set.Tag) || seen[set.Tag]:
				refused[set.Tag] = fmt.Errorf("%w: the own set's tag %q", ErrFormat, set.Tag)
				continue
			case !isSHA256(set.SHA256):
				refused[set.Tag] = fmt.Errorf("%w: %s: sha256 is not 64 lower-case hex digits", ErrFormat, set.Tag)
				continue
			case set.Size < 0 || set.Size > MaxOwnSetSize:
				refused[set.Tag] = fmt.Errorf("%w: %s of %d bytes, at most %d", ErrTooLarge, set.Tag, set.Size, MaxOwnSetSize)
				continue
			}
			seen[set.Tag] = true
			if o, ok := built[set.SHA256]; ok && o.Size == set.Size {
				o.Tag = set.Tag
				next = append(next, o)
				continue
			}
			src, ok := texts[set.SHA256]
			if !ok {
				continue
			}
			o, bad, err := s.build(set, src)
			if err != nil {
				return err
			}
			if bad != nil {
				refused[set.Tag] = bad
				continue
			}
			built[o.SHA256] = o
			next = append(next, o)
		}
		if st.Own == nil {
			st.Own = map[string][]ownSet{}
		}
		if len(next) == 0 {
			delete(st.Own, node)
		} else {
			st.Own[node] = next
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return refused, nil
}

// errNoBuilder: the store was opened with no Core.Build.
var errNoBuilder = errors.New("nikorules: no builder of a node's own sets (OpenCore with Core.Build)")

// build makes the rule-set of an own set from the text at src. bad is why the set was refused; err a failure of the
// store's own disk, which stops the change.
func (s *Store) build(set FieldSet, src string) (o ownSet, bad error, err error) {
	if s.core.Build == nil {
		return ownSet{}, errNoBuilder, nil
	}
	in, openErr := os.Open(src)
	if openErr != nil {
		return ownSet{}, openErr, nil
	}
	defer in.Close()
	text, err := s.stage(func(w io.Writer) error {
		_, err := io.Copy(w, io.LimitReader(in, set.Size+1))
		return err
	})
	if err != nil {
		return ownSet{}, nil, err
	}
	defer os.Remove(text)
	if bad := CheckFile(text, File{Name: set.Tag, Form: FormText, SHA256: set.SHA256, Size: set.Size}); bad != nil {
		return ownSet{}, bad, nil
	}
	raw, err := os.ReadFile(text)
	if err != nil {
		return ownSet{}, nil, err
	}
	parsed, bad := parseText(raw, MaxOwnSetLines)
	if bad != nil {
		return ownSet{}, fmt.Errorf("%s: %w", set.Tag, bad), nil
	}
	var buildErr error
	srs, err := s.stage(func(w io.Writer) error {
		// the builder's failure is the set's, not the disk's
		buildErr = s.core.Build(w, parsed.Suffixes, parsed.cidrs())
		return nil
	})
	if err != nil {
		return ownSet{}, nil, err
	}
	if buildErr != nil {
		_ = os.Remove(srs)
		return ownSet{}, fmt.Errorf("%w: %s: %v", ErrFormat, set.Tag, buildErr), nil
	}
	o = ownSet{Tag: set.Tag, SHA256: set.SHA256, Size: set.Size, Names: len(parsed.Suffixes), Subnets: len(parsed.Prefixes)}
	o.IPv4, o.IPv6 = coverage(parsed.Prefixes)
	kinds, checkErr := s.core.Check(srs)
	switch want := ownKinds(o.Names, o.Subnets); {
	case checkErr != nil:
		bad = fmt.Errorf("%w: %s: %v", ErrFormat, set.Tag, checkErr)
	case kinds != want:
		bad = fmt.Errorf("%w: %s built into the kinds %d, its text has %d", ErrFormat, set.Tag, kinds, want)
	}
	if bad != nil {
		_ = os.Remove(srs)
		return ownSet{}, bad, nil
	}
	o.Kinds = kinds
	if o.SRS, o.SRSSize, err = sha256File(srs); err != nil {
		return ownSet{}, nil, err
	}
	// the same rule-set built before and still there (kept or held): left as it is, not renamed over
	if sum, size, err := sha256File(s.path(ownRel(o.SHA256))); err == nil && sum == o.SRS && size == o.SRSSize {
		return o, nil, os.Remove(srs)
	}
	return o, nil, s.place(srs, ownRel(o.SHA256))
}

// have is what the store holds for a node, as Resolve takes it: the sets of the manifest in use whose rule-set is
// there and checked, with its records when the manifest has them (the packages come from those), and the node's own
// sets that are there. Packages is left to the caller, who checks the certificates (entries).
func (s *Store) have(node string) Have {
	out := Have{Sets: map[string]HaveSet{}}
	_ = s.read(func(x *session) error {
		out = x.have(node)
		return nil
	})
	return out
}

func (x *session) have(node string) Have {
	out := Have{Sets: map[string]HaveSet{}}
	if m, err := x.manifest(); err == nil && m != nil {
		in := x.st.Manifest
		there := func(f File) (present, bool) {
			p, ok := in.Files[f.Name]
			return p, ok && p.SHA256 == f.SHA256
		}
		for _, f := range m.Files {
			if f.Form != FormSRS {
				continue
			}
			p, ok := there(f)
			if !ok {
				continue
			}
			// a set with records counts with them: its rule is not to be in force by its names alone, nor beside the
			// records of another version
			if e, listed := m.Find(f.Tag, FormEntries); listed {
				if _, ok := there(e); !ok {
					continue
				}
			}
			out.Sets[f.Tag] = HaveSet{Path: x.s.path(setRel(f.SHA256, FormSRS)), Kinds: p.Kinds}
		}
	}
	for _, o := range x.st.Own[node] {
		out.Sets[o.Tag] = HaveSet{Path: x.s.path(ownRel(o.SHA256)), Kinds: o.Kinds}
	}
	return out
}

// settle holds a node's plan to the files there now, and names the node in it (Plan.Node: Resolve has no node's
// id). A rule that does something keeps doing it only when its set is there for the node, at the plan's path, of the
// plan's kinds, and the file is on the disk; another does nothing (DoNone, no path) and waits. The generators rely on
// it: do ≠ none comes only with a file that is there and checked.
func (s *Store) settle(node string, p Plan) Plan {
	_ = s.read(func(x *session) error {
		p, _ = x.settle(node, p)
		return nil
	})
	return p
}

// hold settles the plan a caller builds the config of a core from (settle) and holds the files it names for slot,
// the caller's name of that config ("bg", "daemon"), in place of what slot held: no change removes a file a running
// core's config names. The files of the config before stay held until this call, which is made for the next
// config; release lets them go when the core stops. In one step under the lock, so no change comes between the plan
// and its files held.
func (s *Store) hold(slot, node string, p Plan) (Plan, error) {
	err := s.change(func(x *session) error {
		var rels []string
		p, rels = x.settle(node, p)
		if len(rels) == 0 {
			delete(x.st.Held, slot)
			return nil
		}
		if x.st.Held == nil {
			x.st.Held = map[string][]string{}
		}
		x.st.Held[slot] = rels
		return nil
	})
	return p, err
}

// release lets go the files slot held: its core stopped. They stay a while (keepFor) and go when nothing names them.
func (s *Store) release(slot string) error {
	return s.change(func(x *session) error {
		delete(x.st.Held, slot)
		return nil
	})
}

// settle is the plan held to the files there, and the paths in the directory of those it names.
func (x *session) settle(node string, p Plan) (Plan, []string) {
	p.Node = node
	p.Rules = slices.Clone(p.Rules)
	h := x.have(node)
	var rels []string
	for i, r := range p.Rules {
		if r.Do == DoNone {
			continue
		}
		set, ok := h.Sets[r.Set]
		if ok && set.Path == r.Path && set.Kinds == r.Kinds {
			rel, err := filepath.Rel(x.s.dir, r.Path)
			info, statErr := os.Stat(r.Path)
			if err == nil && statErr == nil && info.Mode().IsRegular() {
				if rel = filepath.ToSlash(rel); !slices.Contains(rels, rel) {
					rels = append(rels, rel)
				}
				continue
			}
		}
		r.Do, r.Path = DoNone, ""
		if r.State == StateOK {
			r.State = StateWaiting
		}
		p.Rules[i] = r
	}
	sort.Strings(rels)
	return p, rels
}

// entries is the records of a set of the manifest in use, when its <tag>.entries.json is there.
func (s *Store) entries(tag string) ([]Entry, error) {
	var out []Entry
	err := s.read(func(x *session) error {
		m, err := x.manifest()
		if err != nil {
			return err
		}
		f, ok := m.Find(tag, FormEntries)
		if !ok {
			return fmt.Errorf("%w: %s has no records in the manifest in use", os.ErrNotExist, tag)
		}
		if p, ok := x.st.Manifest.Files[f.Name]; !ok || p.SHA256 != f.SHA256 {
			return fmt.Errorf("%w: %s is not there", os.ErrNotExist, f.Name)
		}
		raw, err := readAtMost(x.s.path(setRel(f.SHA256, FormEntries)), MaxFileSize)
		if err != nil {
			return err
		}
		out, err = ParseEntries(raw)
		return err
	})
	return out, err
}

// status is the store's part of the status: the manifest in use, its freshness, and what Open refused. The sync and
// the check add the nodes, their own alarms and the check.
func (s *Store) status() Status {
	out := Status{
		Active:    Active,
		Epoch:     s.trust.Epoch,
		Freshness: StatusFreshness{State: FreshnessUnconfirmed},
		Alarms:    []Alarm{},
		Nodes:     map[string]NodeStatus{},
	}
	_ = s.read(func(x *session) error {
		m, err := x.manifest()
		if err != nil || m == nil {
			return nil
		}
		out.Manifest = StatusManifest{Version: m.Version, Issued: m.Issued, Source: x.st.Manifest.Source}
		if f := x.st.Freshness; f.Version == m.Version && f.SHA256 == m.SHA256 {
			out.Freshness = f.Status(s.clock)
		}
		return nil
	})
	// written by Open alone, before the Store is anyone's
	out.Alarms = append(out.Alarms, s.refused...)
	return out
}

// ownSets is the node's own sets there, for the screen (the number of names, the space covered).
func (s *Store) ownSets(node string) []ownSet {
	var out []ownSet
	_ = s.read(func(x *session) error {
		out = slices.Clone(x.st.Own[node])
		return nil
	})
	return out
}
