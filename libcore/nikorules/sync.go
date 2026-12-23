package nikorules

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"libcore/nikosig"
)

// partSync is the sync's part of the state: what each node's last Sync left, by the node's id.
const partSync = "sync"

// maxSigSize bounds a signature file fetched (a .minisig is some 300 bytes).
const maxSigSize = 4 << 10

// syncNode is a node as its last Sync left it. The plan is not kept: Plan resolves the field again against the store
// as it is then, so a set fetched later (by another node's sync, by the check against GitHub) counts at once, and a
// set gone stops counting.
type syncNode struct {
	// Field is the node's rules field as the subscription had it.
	Field *Field `json:"field"`
	// Relays is the node's relays, for the relay rules (rules-v1 §6.2).
	Relays []RelayInfo `json:"relays,omitempty"`
	// Alarms is what this node's last sync refused (a manifest, a file).
	Alarms []Alarm `json:"alarms,omitempty"`
}

// partUse is when the lists came into use on this device (useState): the check's alarms count from no earlier.
const partUse = "use"

// useState is the lists' use, store-wide. Since is when a node's field first made them of use, unix s; Unused when the
// last field went, 0 while some node has one. Since moves only after the lists were unused for CheckUnverified
// whole: a node that drops its field and gives it again does not restart the count (and so cannot keep
// could-not-verify from showing while GitHub is out of reach), and a device whose lists lay unused for weeks, with
// no check run meanwhile, is not alarmed for those weeks.
type useState struct {
	Since  int64 `json:"since"`
	Unused int64 `json:"unused,omitempty"`
}

// SetPackages gives the store the device's check of a set's records: the Android packages among entries that are
// installed and signed with a certificate the record lists (HaveSet.Packages), sorted. Without it, as on a desktop, no
// set has packages. Set it before the store is used.
func (s *Store) SetPackages(check func(tag string, entries []Entry) []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.packages = check
}

// Sync brings the store in step with a node's field after its subscription was stored, and keeps the field for the
// node's plan (Plan). f nil (a subscription without the field): the node's plan is empty and its own sets go.
//
// What it fetches, from the first of sources that has a file (rules-v1 §5: "Файл с хешем, который есть в манифесте
// клиента, берётся с ноды; другой — с GitHub или из своей копии"):
//
//   - sources[0] is the node's subscription port: the paths are the field's (its manifest, the manifest's signature
//     files beside it, its timestamp, its sets);
//   - the others take a file's name in the manifest (GitHub at the release's commit, a copy).
//
// The manifest the field names, when it is not the one in use: verified under the trust (VerifyManifest) against the
// accepted version, not below it; refused, the one in use stays and the node has an alarm. Then the files of the sets
// the field's enforce rules name (the rule-set and, when the manifest has them, its records), those not there yet,
// all installed with the manifest together (install: a reader moves to a version's files all together). A set's file
// from the node only when the field's sets[] give it with the manifest's SHA-256; the store checks every file against
// the manifest whatever its source. The node's timestamp is offered to the freshness of the manifest in use. The
// node's own sets: those whose text is not there yet fetched from the node, all set together (setOwn).
//
// A fetch that fails is not an error: the rule of a set not there waits («downloading»), and the next sync or the
// check fetches it. It answers the status after (Status).
func (s *Store) Sync(ctx context.Context, node string, f *Field, relays []RelayInfo, sources []Source) Status {
	if !Active {
		return s.Status()
	}
	s.sync(ctx, node, f, relays, sources)
	return s.Status()
}

// sync is Sync whatever Active says: what the tests hold.
func (s *Store) sync(ctx context.Context, node string, f *Field, relays []RelayInfo, sources []Source) {
	var alarms []Alarm
	alarm := func(code, detail string) { alarms = append(alarms, Alarm{Code: code, Node: node, Detail: detail}) }
	var downloads []string
	defer func() {
		for _, path := range downloads {
			_ = os.Remove(path)
		}
	}()
	// fetch gets path from src into a new download
	fetch := func(src Source, path string, max int64) (string, error) {
		if src == nil || path == "" {
			return "", ErrNotHeld
		}
		out, err := s.incomingFile()
		if err != nil {
			return "", err
		}
		downloads = append(downloads, out)
		_, err = src.Get(ctx, path, max, out)
		return out, err
	}
	// get is fetch with "" when it could not
	get := func(src Source, path string, max int64) string {
		out, err := fetch(src, path, max)
		if err != nil {
			return ""
		}
		return out
	}
	readOr := func(src Source, path string, max int64) ([]byte, error) {
		out, err := fetch(src, path, max)
		if err != nil {
			return nil, err
		}
		return readAtMost(out, max)
	}
	read := func(src Source, path string, max int64) []byte {
		b, err := readOr(src, path, max)
		if err != nil {
			return nil
		}
		return b
	}
	var nodeSrc Source
	if len(sources) > 0 {
		nodeSrc = sources[0]
	}

	if f != nil && nodeSrc != nil {
		// the timestamp first: offered once the manifest it names may be in use
		var stampRaw []byte
		var stampSig string
		if f.Timestamp != nil {
			if stampRaw = read(nodeSrc, f.Timestamp.Path, MaxTimestampSize); stampRaw != nil {
				stampSig = string(read(nodeSrc, f.Timestamp.Sig, maxSigSize))
			}
		}
		s.syncManifest(f, alarm, func(name, nodePath string, max int64) string {
			if nodePath != "" {
				if out := get(nodeSrc, nodePath, max); out != "" {
					return out
				}
			}
			for _, src := range sources[1:] {
				if out := get(src, name, max); out != "" {
					return out
				}
			}
			return ""
		}, func(path string, max int64) ([]byte, error) { return readOr(nodeSrc, path, max) })
		if stampRaw != nil && stampSig != "" {
			// another manifest than the one in use (refused, older): no error of the sync
			_, _ = s.offer(stampRaw, stampSig)
		}
	}

	// the node's own sets: the texts not there yet, from the node
	var sets []FieldSet
	texts := map[string]string{}
	if f != nil {
		sets = f.Sets
		there := map[string]bool{}
		for _, o := range s.ownSets(node) {
			there[o.SHA256+fmt.Sprint(o.Size)] = true
		}
		for _, set := range f.Sets {
			if !set.Own || there[set.SHA256+fmt.Sprint(set.Size)] || set.Size > MaxOwnSetSize {
				continue
			}
			if out := get(nodeSrc, set.Path, set.Size); out != "" {
				texts[set.SHA256] = out
			}
		}
	}
	refused, err := s.setOwn(node, sets, texts)
	for _, tag := range sortedKeys(refused) {
		alarm(AlarmFileRefused, fmt.Sprintf("%s: %v", tag, refused[tag]))
	}
	if err != nil {
		alarm(AlarmFileRefused, fmt.Sprintf("the node's own sets: %v", err))
	}

	// the present outside the change: it takes the store's lock itself
	now := storeTime{s}.Present().Unix()
	_ = s.change(func(x *session) error {
		nodes := map[string]syncNode{}
		if _, err := x.part(partSync, &nodes); err != nil {
			nodes = map[string]syncNode{}
		}
		hadField := anyFieldOf(nodes)
		if f == nil {
			delete(nodes, node)
		} else {
			nodes[node] = syncNode{Field: f, Relays: relays, Alarms: alarms}
		}
		if has := anyFieldOf(nodes); has != hadField {
			var use useState
			_, _ = x.part(partUse, &use)
			switch {
			case !has:
				use.Unused = now
			case use.Since == 0 || (use.Unused != 0 && now-use.Unused >= int64(CheckUnverified/time.Second)):
				use = useState{Since: now}
			default:
				use.Unused = 0
			}
			if err := x.setPart(partUse, use); err != nil {
				return err
			}
		}
		if len(nodes) == 0 {
			return x.setPart(partSync, nil)
		}
		return x.setPart(partSync, nodes)
	})
}

// syncManifest puts in use the manifest the field names, with the files its enforce rules need, or adds those files
// to the manifest in use when it is the one named. A field that names no manifest, or one older than the accepted
// version, gets the files of the manifest in use: the node's under the same SHA-256, the rest from the other sources
// (the node lags a day behind GitHub's check, and its rules wait for nothing in the meantime). fetch gets a file by its name in the manifest, from the node's
// path first when there is one; read gets the bytes of a path of the node.
func (s *Store) syncManifest(f *Field, alarm func(code, detail string), fetch func(name, nodePath string, max int64) string,
	read func(path string, max int64) ([]byte, error)) {
	cur, curRaw, curSigs, curMLDSA := s.inUse()
	var raw []byte
	var sigs []string
	var mldsa MLDSAFiles
	var m *Manifest
	switch {
	case f.Manifest == nil || f.Manifest.Version < s.accepted().Version:
		// no manifest named, or older lists than this device has: the node's are not taken (the check says so to the
		// user), the files of the manifest in use are
		if cur == nil {
			return
		}
		m, raw, sigs, mldsa = cur, curRaw, curSigs, curMLDSA
	case cur != nil && cur.SHA256 == f.Manifest.SHA256:
		m, raw, sigs, mldsa = cur, curRaw, curSigs, curMLDSA
	default:
		var err error
		if raw, err = read(f.Manifest.Path, MaxManifestSize); err != nil {
			return
		}
		mldsa = MLDSAFiles{}
		for _, signer := range s.trust.signers() {
			// a key that did not sign this version: 404
			sig, err := read(signatureName(signer.Minisign, f.Manifest.Path), maxSigSize)
			if err != nil {
				continue
			}
			sigs = append(sigs, string(sig))
			// a pair's file that could not be fetched is not one that is not there: this manifest waits for the next
			// sync, as when it could not be fetched itself
			if err := fetchMLDSA(signer, f.Manifest.Path, mldsa, func(name string) ([]byte, error) {
				return read(name, nikosig.MaxFileSize)
			}); err != nil {
				return
			}
		}
		if m, err = VerifyManifest(s.trust, raw, sigs, mldsa, s.accepted()); err != nil {
			alarm(AlarmManifestRefused, fmt.Sprintf("version %d from the node: %v", f.Manifest.Version, err))
			return
		}
	}
	// the files the enforce rules need that are not there
	nodePaths := map[string]string{}
	for _, set := range f.Sets {
		if !set.Own {
			nodePaths[set.Tag+"\x00"+set.SHA256] = set.Path
		}
	}
	files := map[string]string{}
	seen := map[string]bool{}
	for _, rule := range f.Enforce {
		if seen[rule.Set] || rule.Set == "" || strings.HasPrefix(rule.Set, OwnPrefix) {
			continue
		}
		seen[rule.Set] = true
		for _, form := range []string{FormSRS, FormEntries} {
			file, ok := m.Find(rule.Set, form)
			if !ok || s.hasFile(file) {
				continue
			}
			nodePath := ""
			if form == FormSRS {
				nodePath = nodePaths[rule.Set+"\x00"+file.SHA256]
			}
			if out := fetch(file.Name, nodePath, file.Size); out != "" {
				files[file.Name] = out
			}
		}
	}
	if m == cur && len(files) == 0 {
		return
	}
	_, refused, err := s.install(raw, sigs, mldsa, SourceNode, files)
	if err != nil {
		code := AlarmFileRefused
		if errors.Is(err, ErrSignature) || errors.Is(err, ErrTrustedComment) || errors.Is(err, ErrEpoch) ||
			errors.Is(err, ErrRollback) || errors.Is(err, ErrOtherManifest) || errors.Is(err, ErrFormat) ||
			errors.Is(err, ErrTooLarge) {
			code = AlarmManifestRefused
		}
		alarm(code, fmt.Sprintf("version %d: %v", m.Version, err))
		return
	}
	for _, name := range sortedKeys(refused) {
		alarm(AlarmFileRefused, fmt.Sprintf("%s: %v", name, refused[name]))
	}
}

// inUse is the manifest in use, its bytes and the signatures of both kinds kept with it; nil with none.
func (s *Store) inUse() (*Manifest, []byte, []string, MLDSAFiles) {
	var m *Manifest
	var raw []byte
	var sigs []string
	var mldsa MLDSAFiles
	_ = s.read(func(x *session) error {
		var err error
		if m, err = x.manifest(); err != nil || m == nil {
			m = nil
			return nil
		}
		if raw, err = readAtMost(x.s.path(manifestRel(x.st.Manifest.SHA256)), MaxManifestSize); err != nil {
			m = nil
			return nil
		}
		sigs, mldsa = slices.Clone(x.st.Manifest.Sigs), maps.Clone(x.st.Manifest.MLDSA)
		return nil
	})
	return m, raw, sigs, mldsa
}

// hasFile says whether the manifest's file is a checked file of the manifest in use under its SHA-256, and on the
// disk. A file there for another version (held, or kept a while) is not: install takes it from the disk when it is
// given, so it is fetched (take uses the file there without writing it again).
func (s *Store) hasFile(f File) bool {
	in := false
	_ = s.read(func(x *session) error {
		if x.st.Manifest != nil {
			p, ok := x.st.Manifest.Files[f.Name]
			in = ok && p.SHA256 == f.SHA256
		}
		return nil
	})
	if !in {
		return false
	}
	info, err := os.Stat(s.path(setRel(f.SHA256, f.Form)))
	return err == nil && info.Mode().IsRegular() && info.Size() == f.Size
}

// Plan is the node's plan for the config of a core: its field as the last Sync kept it, resolved against the manifest
// in use and the sets there now (Resolve), held to the files there (settle). The zero Plan with no field, and while
// Active is false.
func (s *Store) Plan(node string) Plan {
	if !Active {
		return Plan{}
	}
	return s.plan(node, nil)
}

// plan is Plan whatever Active says: what the tests hold.
func (s *Store) plan(node string, packages map[string][]string) Plan {
	n, ok := s.syncNode(node)
	if !ok || n.Field == nil {
		return Plan{}
	}
	m, _, _, _ := s.inUse()
	return s.settle(node, resolve(n.Field, m, s.haveWithPackages(node, n.Field, packages), n.Relays))
}

// Hold is Plan held for slot, the caller's name of the config a core runs ("bg", "daemon"): no change of the store
// removes a file that config names until the next Hold of the slot or Release (hold).
func (s *Store) Hold(slot, node string) (Plan, error) {
	if !Active {
		return Plan{}, s.release(slot)
	}
	n, ok := s.syncNode(node)
	if !ok || n.Field == nil {
		return Plan{}, s.release(slot)
	}
	m, _, _, _ := s.inUse()
	return s.hold(slot, node, resolve(n.Field, m, s.haveWithPackages(node, n.Field, nil), n.Relays))
}

// Release lets go the files slot held: its core stopped.
func (s *Store) Release(slot string) error {
	return s.release(slot)
}

// haveWithPackages is have with each set's packages from the device's check of its records (SetPackages).
func (s *Store) haveWithPackages(node string, f *Field, cache map[string][]string) Have {
	h := s.have(node)
	s.mu.Lock()
	check := s.packages
	s.mu.Unlock()
	if check == nil {
		return h
	}
	// only the sets the node's rules name: records are read and checked for nothing else
	for _, rule := range f.Enforce {
		tag := rule.Set
		set, ok := h.Sets[tag]
		if !ok || strings.HasPrefix(tag, OwnPrefix) || set.Packages != nil {
			continue
		}
		packages, done := cache[tag]
		if !done {
			entries, err := s.entries(tag)
			if err == nil && len(entries) > 0 {
				packages = check(tag, entries)
				sort.Strings(packages)
			}
			if cache != nil {
				cache[tag] = packages
			}
		}
		if packages == nil {
			continue
		}
		set.Packages = packages
		h.Sets[tag] = set
	}
	return h
}

func (s *Store) syncNode(node string) (syncNode, bool) {
	var n syncNode
	var ok bool
	_ = s.read(func(x *session) error {
		nodes := map[string]syncNode{}
		if _, err := x.part(partSync, &nodes); err != nil {
			return nil
		}
		n, ok = nodes[node]
		return nil
	})
	return n, ok
}

// Status is the lists' state for a person to read: the store's (the manifest in use, its freshness, what Open
// refused), each node's plan with its preset, and what each node's last sync refused.
func (s *Store) Status() Status {
	out := s.status()
	nodes := map[string]syncNode{}
	_ = s.read(func(x *session) error {
		_, _ = x.part(partSync, &nodes)
		return nil
	})
	var part checkPart
	_ = s.read(func(x *session) error {
		_, _ = x.part(partCheck, &part)
		return nil
	})
	out.Check = part.State.Status()
	out.Alarms = append(out.Alarms, part.Alarms...)
	// the records' check once per set for all nodes of this status (the screens ask for it often)
	packages := map[string][]string{}
	served := map[string]uint64{}
	for id, n := range nodes {
		if n.Field != nil && n.Field.Manifest != nil {
			served[id] = n.Field.Manifest.Version
		}
	}
	// the check's alarms are of the lists in use: none while no node has a field (no check runs then), and counted
	// from when the first of the present fields came, not from a check of an earlier time with rules
	var use useState
	_ = s.read(func(x *session) error {
		_, _ = x.part(partUse, &use)
		return nil
	})
	since := use.Since
	if anyFieldOf(nodes) {
		st := part.State
		if since > 0 && st.LastTry < since {
			st.Failures = 0
		}
		if since > 0 && st.LastOK < since && st.First < since {
			st.First = since
			if st.LastOK != 0 {
				st.LastOK = since
			}
		}
		out.Alarms = append(out.Alarms, CheckAlarms(st, s.accepted(), served, out.Freshness, storeTime{s}.Present())...)
	}
	var describe func(*PlanRule)
	for _, id := range sortedKeys(nodes) {
		n := nodes[id]
		out.Alarms = append(out.Alarms, n.Alarms...)
		if !Active || n.Field == nil {
			continue
		}
		if describe == nil {
			describe = s.describer()
		}
		own := map[string]*OwnCoverage{}
		for _, o := range s.ownSets(id) {
			own[o.Tag] = &OwnCoverage{Names: o.Names, Subnets: o.Subnets, IPv4: o.IPv4, IPv6: o.IPv6}
		}
		p := s.plan(id, packages)
		rules := p.Rules
		if rules == nil {
			rules = []PlanRule{}
		}
		for i := range rules {
			describe(&rules[i])
			rules[i].Own = own[rules[i].Set]
		}
		out.Nodes[id] = NodeStatus{Preset: n.Field.Preset, Rules: rules}
	}
	return out
}

// anyFieldOf says whether some node of nodes has a rules field.
func anyFieldOf(nodes map[string]syncNode) bool {
	for _, n := range nodes {
		if n.Field != nil {
			return true
		}
	}
	return false
}

// Retain forgets every node not in keep (a node removed on this device, in this process or another): its field, its
// own sets, the sets only it needed. A sync of a removed node that ended after its removal is undone so.
func (s *Store) Retain(ctx context.Context, keep []string) Status {
	if !Active {
		return s.Status()
	}
	want := map[string]bool{}
	for _, id := range keep {
		want[id] = true
	}
	var gone []string
	_ = s.read(func(x *session) error {
		nodes := map[string]syncNode{}
		_, _ = x.part(partSync, &nodes)
		for id := range nodes {
			if !want[id] {
				gone = append(gone, id)
			}
		}
		for id := range x.st.Own {
			if !want[id] && !slices.Contains(gone, id) {
				gone = append(gone, id)
			}
		}
		return nil
	})
	slices.Sort(gone)
	for _, id := range gone {
		s.sync(ctx, id, nil, nil, nil)
	}
	return s.Status()
}

// describer names a plan rule's set for a person (PlanRule.SetKind, SetCountry, SetNames): from the manifest in use
// and, for an app's set, its records on disk, each set's read once.
func (s *Store) describer() func(*PlanRule) {
	files := map[string]File{}
	if m, _, _, _ := s.inUse(); m != nil {
		for _, f := range m.Files {
			if _, ok := files[f.Tag]; !ok {
				files[f.Tag] = f
			}
		}
	}
	names := map[string][]string{}
	return func(r *PlanRule) {
		if strings.HasPrefix(r.Set, OwnPrefix) {
			return
		}
		f, ok := files[r.Set]
		if !ok {
			return
		}
		r.SetKind, r.SetCountry = f.Kind, f.Country
		if !strings.Contains(r.Set, ".") {
			return
		}
		got, done := names[r.Set]
		if !done {
			if entries, err := s.entries(r.Set); err == nil {
				for _, e := range entries {
					if e.Name != "" && !slices.Contains(got, e.Name) {
						got = append(got, e.Name)
					}
				}
			}
			names[r.Set] = got
		}
		r.SetNames = got
	}
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
