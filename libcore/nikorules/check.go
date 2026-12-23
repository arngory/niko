package nikorules

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"libcore/nikosig"
)

// The client's own check of what its node serves, against the lists' repository on GitHub, through the tunnel
// (rules-v1 §7.3, §2.6, §3.5 «Независимая сверка»; FORMAT.md §1, §9): "Раз в 7 дней, без часов: клиент сам берёт
// timestamp.json с GitHub через туннель и сам находит последний тег m<эпоха>.<версия> своей эпохи".
//
// One check (RunCheck) reads the list of tags and the timestamp branch's head from github.com (its Date is the
// reference time's only source), the timestamp and its signature at that head, and the manifests of at most the 4
// highest tags above the accepted version and always of the version the timestamp names, each at its tag's commit.
// It completes only when, in that one cycle, the list was read whole and the timestamp verified under the manifest it
// names (the format decisions of 2026-12-05, g); then what it found replaces what the last completed check found.
// The alarms (CheckAlarms) are read from that, held against what is accepted and what each node serves at the time
// they are read: none is latched ("Тревога — итог последней завершённой сверки, а не защёлка").
//
// Nothing here touches the store: RunCheck answers the new state, the Date, the verified timestamp and the newest
// verified version, and the store keeps the state, feeds the freshness and installs (Store.Check).

// How a try ended (CheckState.Last).
const (
	CheckOK      = "ok"
	CheckFailed  = "failed"
	CheckLimited = "limited"
)

const (
	// CheckInterval is the time from a check that completed to the next: "Раз в 7 дней" (rules-v1 §7.3).
	CheckInterval = 7 * 24 * time.Hour
	// CheckRetry is the time from a try that did not complete to the next: "403 или 429 от пределов — «повторить на
	// следующий день»" (rules-v1 §2.6); a failed try waits as long, so that two failures in a row are two days.
	CheckRetry = 24 * time.Hour
	// CheckUnverified: "Две неудачи подряд или 14 дней без удачной — «списки, возможно, устарели: проверить не
	// удалось»" (rules-v1 §7.3); the 14 days run "при любом числе таких ответов" of GitHub's limits.
	CheckUnverified = 14 * 24 * time.Hour
	// NodeLag is how long a node may go on serving a version below the newest on GitHub, from the check that first
	// found that version, before node-serves-old-lists: a node reads the timestamp once a day (rules-v1 §4.2), so for
	// a day after a release an honest node still serves the version before it.
	NodeLag = 2 * 24 * time.Hour

	// "Две неудачи подряд"
	failuresAlarm = 2
	// "три таких дня подряд — неудавшаяся сверка" (rules-v1 §2.6)
	limitedDays = 3
	// two answers of GitHub's limits less than this apart are of one day
	limitedDayGap = 20 * time.Hour
	// "the manifests of at most the 4 highest tags above your accepted version" (FORMAT.md §1)
	tagsAbove = 4
	// the false tags a state keeps, those that count longest first
	maxFalseTags = 8
	// a present this far behind the last try: the time known went back, and a check is due
	timeWentBack = time.Hour
)

// CheckState is the check's state the store keeps between checks (in state.json). LastOK, LastTry and Failures are
// the status's (StatusCheck); the times are unix seconds of the present the store knows (CheckTime.Present).
type CheckState struct {
	LastOK  int64 `json:"last_ok"`
	LastTry int64 `json:"last_try"`
	// Failures is the failed checks in a row. GitHub's limits (403, 429) are not one, unless they come three days in
	// a row: then those days are one failed check.
	Failures int `json:"failures"`
	// First is the first try: while no check has completed, the 14 days of CheckUnverified run from it.
	First int64 `json:"first,omitempty"`
	// Last is how the last try ended: CheckOK, CheckFailed, CheckLimited.
	Last string `json:"last,omitempty"`
	// Error says why the last try did not complete, for the log and nikoctl; empty after one that did.
	Error string `json:"error,omitempty"`
	// Limited counts the days in a row GitHub answered with its limits; LimitedAt is the try that counted the last.
	Limited   int   `json:"limited,omitempty"`
	LimitedAt int64 `json:"limited_at,omitempty"`
	// Found is what the last completed check found.
	Found CheckFound `json:"found"`
}

// CheckFound is what a completed check found on GitHub.
type CheckFound struct {
	// Named is the version timestamp.json named, NamedSHA256 its manifest's SHA-256.
	Named       uint64 `json:"named,omitempty"`
	NamedSHA256 string `json:"named_sha256,omitempty"`
	// Newest is the highest version whose tag and manifest verified: Named, or a tag above it.
	Newest uint64 `json:"newest,omitempty"`
	// NewestSince is the present at the completed check that first found Newest.
	NewestSince int64 `json:"newest_since,omitempty"`
	// False is the false tags of the epoch that counted: a name that is not canonical, or a manifest that does not
	// verify or is not the name's. At most maxFalseTags, those that count longest first.
	False []FalseTag `json:"false,omitempty"`
}

// FalseTag is a tag of the epoch that is not a version: "A false tag (no manifest that verifies, or a name that is
// not its manifest's) is an alarm too, but never hides a real version" (FORMAT.md §1).
type FalseTag struct {
	// Name is the tag's name ("m1.08").
	Name string `json:"name"`
	// Number is the version its name says when it says one of 2^53 or less ("m1.08" says 8); Numbered is false for a
	// name that says none ("m1.x"), which counts until the tag is deleted.
	Number   uint64 `json:"number,omitempty"`
	Numbered bool   `json:"numbered,omitempty"`
	// Why it is false, for the log.
	Why string `json:"why"`
}

// counts says whether the false tag counts with acc accepted: "A false tag stops counting once a real version above
// its number is accepted, or once the owner deletes it" (FORMAT.md §1).
func (f FalseTag) counts(acc Accepted) bool {
	return !f.Numbered || f.Number > acc.Version
}

// Status is the state as the status shows it.
func (s CheckState) Status() StatusCheck {
	return StatusCheck{LastOK: s.LastOK, LastTry: s.LastTry, Failures: s.Failures}
}

// Due says whether a check is due at the present now: none tried yet; a week after one that completed; a day after
// one that did not (a failure or GitHub's limits); or the present is behind the last try (the time known went back:
// no telling how long it has been). The store adds Freshness.WantsCheck to it, and a check the user asks for runs
// whatever Due says.
func (s CheckState) Due(now time.Time) bool {
	if s.LastTry == 0 {
		return true
	}
	present := now.Unix()
	if present < s.LastTry-int64(timeWentBack/time.Second) {
		return true
	}
	wait := CheckRetry
	if s.Last == CheckOK {
		wait = CheckInterval
	}
	return present >= s.LastTry+int64(wait/time.Second)
}

// CheckTime is what a check needs of the store's time: the freshness and the clock the store keeps
// (FreshnessTime).
type CheckTime interface {
	// Reference takes a Date just read from github.com's info/refs (Freshness.Reference); an error is reported, not
	// fatal to the check.
	Reference(date time.Time) error
	// Present is the present as the store knows it: the reference time when there is one in this boot, else the
	// later of the latest Date ever read and the device's clock.
	Present() time.Time
}

// FreshnessTime is the CheckTime of the store's freshness f and clock c.
func FreshnessTime(f *Freshness, c Clock) CheckTime {
	return freshnessTime{f, c}
}

type freshnessTime struct {
	f *Freshness
	c Clock
}

func (t freshnessTime) Reference(date time.Time) error {
	return t.f.Reference(t.c, date)
}

func (t freshnessTime) Present() time.Time {
	if now, ok := t.f.now(t.c); ok {
		return time.Unix(now, 0)
	}
	return time.Unix(max(t.f.Latest, t.c.Wall().Unix()), 0)
}

// CheckInput is what one check needs.
type CheckInput struct {
	// Trust is the build's: its epoch is the one checked, its keys are the lists keys.
	Trust Trust
	// Accepted is the manifest accepted in that epoch (the zero value: none yet).
	Accepted Accepted
	// State is the state the last check left.
	State CheckState
}

// GitHubVersion is a version of the lists verified on GitHub: its tag, the tag's commit (where its files are, see
// GitHub.Commit), the manifest's bytes and signatures as fetched, and what VerifyManifest made of them under the
// build's trust with no accepted version: the store verifies them again against its own accepted one to install.
type GitHubVersion struct {
	Tag      string
	Commit   string
	Raw      []byte
	Sigs     []string
	MLDSA    MLDSAFiles
	Manifest *Manifest
}

// GitHubTimestamp is the timestamp.json of the branch timestamp-e<epoch> at Commit, verified under the manifest it
// names (Version).
type GitHubTimestamp struct {
	Commit    string
	Raw       []byte
	Sig       string
	Timestamp *Timestamp
	Version   *GitHubVersion
}

// CheckResult is what one check gives the store.
type CheckResult struct {
	// State is the state to keep.
	State CheckState
	// Date is the Date of github.com's info/refs, given to CheckTime.Reference already, and DateErr what that answered
	// (ErrDateBehind: the Date was not taken); the zero time when none came.
	Date    time.Time
	DateErr error
	// Timestamp is GitHub's timestamp, verified: for Freshness.Offer when the manifest it names is the installed one.
	Timestamp *GitHubTimestamp
	// Install is the newest version verified on GitHub when it is above the accepted one: "Если там версия манифеста
	// новее …, клиент берёт её (с теми же проверками §3.5)", installed whatever the timestamp names (FORMAT.md §9 step
	// 6), its files from the node or from GitHub at Install.Commit.
	Install *GitHubVersion
	// Err says why the check did not complete; nil when it did.
	Err error
}

// RunCheck is one check against GitHub through gh. The Date of github.com's info/refs goes to t.Reference as soon as
// it is read, and the state's times are t.Present after it. The check completes only when the list of tags was read
// whole with a Date, the timestamp verified under the manifest it names, and each manifest it fetched was either
// verified or found false by what GitHub itself serves; any other error leaves it incomplete, and a 403 or 429 of
// GitHub's is a limited try (CheckState).
func RunCheck(ctx context.Context, gh *GitHub, in CheckInput, t CheckTime) CheckResult {
	var result CheckResult
	refs, err := gh.Refs(ctx, in.Trust.Epoch)
	if !refs.Date.IsZero() {
		result.Date = refs.Date
		result.DateErr = t.Reference(refs.Date)
	}
	now := t.Present().Unix()
	if err == nil && refs.Date.IsZero() {
		err = badAnswer("github.com answered info/refs with no Date to read")
	}
	var found CheckFound
	if err == nil {
		c := &cycle{ctx: ctx, gh: gh, in: in, refs: refs}
		found, result.Timestamp, result.Install, err = c.run()
	}
	result.Err = err
	result.State = in.State.after(err, found, now)
	return result
}

// after is the state after a try that ended in err (nil: completed, with found) at the present now.
func (s CheckState) after(err error, found CheckFound, now int64) CheckState {
	if s.First == 0 {
		s.First = now
	}
	s.LastTry = now
	switch {
	case err == nil:
		if found.Newest == s.Found.Newest && s.Found.NewestSince != 0 {
			found.NewestSince = s.Found.NewestSince
		} else {
			found.NewestSince = now
		}
		s.Found = found
		s.LastOK, s.Last, s.Error = now, CheckOK, ""
		s.Failures, s.Limited, s.LimitedAt = 0, 0, 0
	case errors.Is(err, ErrGitHubLimited):
		s.Last, s.Error = CheckLimited, err.Error()
		if s.LimitedAt == 0 || now < s.LimitedAt || now-s.LimitedAt >= int64(limitedDayGap/time.Second) {
			s.Limited++
			s.LimitedAt = now
			if s.Limited >= limitedDays {
				// the third day in a row: those days are one failed check, and the next three are another
				s.Failures++
				s.Limited = 0
				s.Last = CheckFailed
			}
		}
	default:
		s.Last, s.Error = CheckFailed, err.Error()
		s.Failures++
		// a day that was not GitHub's limits ends their run
		s.Limited, s.LimitedAt = 0, 0
	}
	return s
}

// cycle is one check's reading of GitHub
type cycle struct {
	ctx  context.Context
	gh   *GitHub
	in   CheckInput
	refs Refs
}

func (c *cycle) run() (CheckFound, *GitHubTimestamp, *GitHubVersion, error) {
	var found CheckFound
	epoch := c.in.Trust.Epoch
	if c.refs.Timestamp == "" {
		return found, nil, nil, fmt.Errorf("%w: no branch timestamp-e%d", ErrGitHubNotFound, epoch)
	}
	stamp := &GitHubTimestamp{Commit: c.refs.Timestamp}
	var err error
	if stamp.Raw, err = c.gh.File(c.ctx, stamp.Commit, "timestamp.json", MaxTimestampSize); err != nil {
		return found, nil, nil, fmt.Errorf("timestamp.json: %w", err)
	}
	sig, err := c.gh.File(c.ctx, stamp.Commit, "timestamp.json.minisig", MaxSignatureSize)
	if err != nil {
		return found, nil, nil, fmt.Errorf("timestamp.json.minisig: %w", err)
	}
	stamp.Sig = string(sig)
	named, _, err := PeekTimestamp(stamp.Raw)
	if err != nil {
		return found, nil, nil, fmt.Errorf("timestamp.json: %w", err)
	}

	tags, falses := epochTags(c.refs)
	if _, ok := tags[named]; !ok {
		return found, nil, nil, fmt.Errorf("%w: timestamp.json names m%d.%d, and there is no such tag",
			ErrGitHubNotFound, epoch, named)
	}
	// the version the timestamp names, first: without it the check cannot complete; then the 4 highest tags above
	// the accepted version, the named one among them or not
	var above []uint64
	for number := range tags {
		if number > c.in.Accepted.Version {
			above = append(above, number)
		}
	}
	slices.Sort(above)
	slices.Reverse(above)
	want := []uint64{named}
	for _, number := range above[:min(len(above), tagsAbove)] {
		if number != named {
			want = append(want, number)
		}
	}
	versions := map[uint64]*GitHubVersion{}
	for _, number := range want {
		name := fmt.Sprintf("m%d.%d", epoch, number)
		version, why, err := c.version(name, number, tags[number])
		switch {
		case err != nil:
			return found, nil, nil, fmt.Errorf("%s: %w", name, err)
		case why != nil && number == named:
			return found, nil, nil, fmt.Errorf("timestamp.json names %s, which is false: %w", name, why)
		case why != nil:
			falses = append(falses, FalseTag{Name: name, Number: number, Numbered: true, Why: why.Error()})
		default:
			versions[number] = version
		}
	}
	stamp.Version = versions[named]
	if stamp.Timestamp, err = VerifyTimestamp(stamp.Version.Manifest, stamp.Raw, stamp.Sig); err != nil {
		return found, nil, nil, fmt.Errorf("timestamp.json: %w", err)
	}

	// complete
	found.Named, found.NamedSHA256 = named, stamp.Version.Manifest.SHA256
	for number := range versions {
		found.Newest = max(found.Newest, number)
	}
	// those that count longest first: no number, then the highest numbers
	slices.SortFunc(falses, func(a, b FalseTag) int {
		switch {
		case a.Numbered != b.Numbered:
			if a.Numbered {
				return 1
			}
			return -1
		case a.Number != b.Number:
			if a.Number > b.Number {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	for _, f := range falses {
		if f.counts(c.in.Accepted) && len(found.False) < maxFalseTags {
			found.False = append(found.False, f)
		}
	}
	var install *GitHubVersion
	if found.Newest > c.in.Accepted.Version {
		install = versions[found.Newest]
	}
	return found, stamp, install, nil
}

// version reads and verifies the manifest of the tag name (of the version number) at its commit. An answer of
// GitHub's own that makes the tag false (no manifest.json there, one too long, one no trusted key signed, one of
// another version) is why; err is what kept the manifest from being read (the network, GitHub's limits, a 5xx, an
// answer not as asked), and leaves the check incomplete.
func (c *cycle) version(name string, number uint64, commit string) (version *GitHubVersion, why, err error) {
	raw, err := c.gh.File(c.ctx, commit, "manifest.json", MaxManifestSize)
	switch {
	case errors.Is(err, ErrGitHubNotFound):
		return nil, fmt.Errorf("no manifest.json at %s", commit), nil
	case errors.Is(err, ErrTooLarge):
		return nil, err, nil
	case err != nil:
		return nil, nil, err
	}
	var sigs []string
	mldsa := MLDSAFiles{}
	for _, signer := range c.in.Trust.signers() {
		sig, err := c.gh.File(c.ctx, commit, signatureName(signer.Minisign, "manifest.json"), MaxSignatureSize)
		switch {
		case errors.Is(err, ErrGitHubNotFound), errors.Is(err, ErrTooLarge):
			// that key did not sign this version, or what is there is no signature
			continue
		case err != nil:
			return nil, nil, err
		}
		sigs = append(sigs, string(sig))
		err = fetchMLDSA(signer, "manifest.json", mldsa, func(name string) ([]byte, error) {
			return c.gh.File(c.ctx, commit, name, nikosig.MaxFileSize)
		})
		switch {
		case errors.Is(err, ErrTooLarge):
			// it is there and does not hold: not a key with no file
			return nil, err, nil
		case err != nil:
			return nil, nil, err
		}
	}
	m, err := VerifyManifest(c.in.Trust, raw, sigs, mldsa, Accepted{})
	if err != nil {
		return nil, err, nil
	}
	// "The tag name must equal "m" + manifest.epoch + "." + manifest.version byte for byte" (FORMAT.md §1): the epoch
	// is the trust's on both sides (the list's prefix, VerifyManifest), and the number is canonical
	if m.Version != number {
		return nil, fmt.Errorf("its manifest is m%d.%d", m.Epoch, m.Version), nil
	}
	return &GitHubVersion{Tag: name, Commit: commit, Raw: raw, Sigs: sigs, MLDSA: mldsa, Manifest: m}, nil, nil
}

// epochTags sorts the epoch's tags of refs: those with a canonical name m<epoch>.<N> ("decimal without leading zeros,
// each at most 2^53", N ≥ 1) by N, with their commits; and those whose name is not, which are false whatever they
// point at, with the number the name says when it says one ("m1.08 с версией 8 — тревога", rules-v1 §2.6).
func epochTags(refs Refs) (map[uint64]string, []FalseTag) {
	prefix := fmt.Sprintf("m%d.", refs.Epoch)
	tags := map[uint64]string{}
	var falses []FalseTag
	for name, commit := range refs.Tags {
		rest := strings.TrimPrefix(name, prefix)
		number, err := strconv.ParseUint(rest, 10, 64)
		numbered := err == nil && number <= MaxVersion
		if numbered && number >= 1 && rest == strconv.FormatUint(number, 10) {
			tags[number] = commit
			continue
		}
		if !numbered {
			number = 0
		}
		falses = append(falses, FalseTag{Name: name, Number: number, Numbered: numbered,
			Why: "not a canonical name m<epoch>.<version>"})
	}
	return tags, falses
}

// CheckAlarms is the alarms of the check against GitHub at the present now, from what the last completed check found
// (s), what is accepted (acc), the version of the manifest each node serves now, by node id (0: none), and the
// freshness of the manifest in use:
//
//   - node-serves-old-lists, per node: it serves a version below the newest on GitHub, NodeLag after the check that
//     found that version ("Если там версия манифеста новее той, что отдаёт нода, … показывает «нода отдаёт старые
//     списки»", rules-v1 §7.3). It goes as soon as the node serves the newest: the nodes' versions are read now;
//   - could-not-verify: two failed checks in a row, or 14 days without one that completed (from the first try while
//     there is none), "при любом числе таких ответов" of GitHub's limits (rules-v1 §7.3);
//   - lists-ci: a verified tag above the version timestamp.json names ("если выпуск новее, чем называет
//     timestamp.json, — тревога о CI списков"), or a false tag that still counts (FORMAT.md §1);
//   - expired: the freshness has expired by a reference time of this boot, GitHub's Date: "Решает Date";
//   - manifest-refused: GitHub's manifest of the accepted version is another than the accepted one: "у одной версии
//     не может быть двух манифестов" (rules-v1 §3.5).
//
// The array is empty, never nil.
func CheckAlarms(s CheckState, acc Accepted, nodes map[string]uint64, fresh StatusFreshness, now time.Time) []Alarm {
	alarms := []Alarm{}
	present := now.Unix()
	found := s.Found
	if found.Newest > 0 && present >= found.NewestSince+int64(NodeLag/time.Second) {
		ids := make([]string, 0, len(nodes))
		for id := range nodes {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, id := range ids {
			if served := nodes[id]; served > 0 && served < found.Newest {
				alarms = append(alarms, Alarm{Code: AlarmNodeServesOldLists, Node: id,
					Detail: fmt.Sprintf("the node serves version %d, GitHub has %d", served, found.Newest)})
			}
		}
	}
	since := s.LastOK
	if since == 0 {
		since = s.First
	}
	switch {
	case s.Failures >= failuresAlarm:
		alarms = append(alarms, Alarm{Code: AlarmCouldNotVerify,
			Detail: fmt.Sprintf("%d failed checks in a row: %s", s.Failures, s.Error)})
	case since != 0 && present-since >= int64(CheckUnverified/time.Second):
		alarms = append(alarms, Alarm{Code: AlarmCouldNotVerify,
			Detail: fmt.Sprintf("no check completed since %d: %s", since, s.Error)})
	}
	var ci []string
	if found.Newest > found.Named {
		ci = append(ci, fmt.Sprintf("version %d is on GitHub, timestamp.json names %d", found.Newest, found.Named))
	}
	for _, f := range found.False {
		if f.counts(acc) {
			ci = append(ci, fmt.Sprintf("the tag %q is false: %s", f.Name, f.Why))
		}
	}
	if len(ci) > 0 {
		alarms = append(alarms, Alarm{Code: AlarmListsCI, Detail: strings.Join(ci, "; ")})
	}
	if fresh.State == FreshnessExpired && fresh.Reference {
		alarms = append(alarms, Alarm{Code: AlarmExpired, Detail: fmt.Sprintf("expired at %d", fresh.Expires)})
	}
	if found.NamedSHA256 != "" && acc.Version == found.Named && acc.SHA256 != "" && acc.SHA256 != found.NamedSHA256 {
		alarms = append(alarms, Alarm{Code: AlarmManifestRefused, Detail: fmt.Sprintf(
			"version %d is %s on GitHub, accepted as %s", found.Named, found.NamedSHA256, acc.SHA256)})
	}
	return alarms
}

// ErrCheckStopped is the cause a caller cancels a check's context with when it stops the check from outside (its
// core closed): the check then keeps nothing and counts no failure (context.WithCancelCause).
var ErrCheckStopped = errors.New("rules-v1: the check was stopped")

// partCheck is the check's part of the state: its CheckState, and what its last install refused.
const partCheck = "check"

type checkPart struct {
	State  CheckState `json:"state"`
	Alarms []Alarm    `json:"alarms,omitempty"`
}

// storeTime is the CheckTime of the store: the Date taken under the store's lock and kept (reference), the present
// read from the freshness kept. No lock is held across the check's requests.
type storeTime struct{ s *Store }

func (t storeTime) Reference(date time.Time) error { return t.s.reference(date) }

func (t storeTime) Present() time.Time {
	var f Freshness
	_ = t.s.read(func(x *session) error {
		f = x.st.Freshness
		return nil
	})
	return FreshnessTime(&f, t.s.clock).Present()
}

// Check is the client's own check against GitHub through the tunnel (rules-v1 §7.3): the current timestamp.json and
// the newest release tag of the build's epoch, and the alarms they raise. It runs when it is due (CheckState.Due, or
// Freshness.WantsCheck), or at once with force. With RunCheck:
//
//  1. due or not, from the state kept and the present the store knows;
//  2. result := RunCheck(ctx, gh, CheckInput{trust, the epoch's accepted manifest, the kept CheckState}, the
//     store's time): the Date has reached the freshness by then;
//  3. result.Install != nil: that version installed as any other (install verifies it against the accepted one),
//     with the files the synced nodes' rules need from GitHub at its commit, source "github". Without one, the files
//     those rules need and the manifest in use lacks (a set's records, which a node does not serve) come from GitHub
//     at the commit of the version timestamp.json names, when it is the one in use;
//  4. result.Timestamp != nil: offered to the freshness; one that names another manifest is no error of the check;
//  5. result.State kept. The status (Status) has the check's state and CheckAlarms at every read, not only after a
//     check.
func (s *Store) Check(ctx context.Context, gh *GitHub, force bool) Status {
	if !Active {
		return s.Status()
	}
	s.check(ctx, gh, force)
	return s.Status()
}

// check is Check whatever Active says: what the tests hold.
func (s *Store) check(ctx context.Context, gh *GitHub, force bool) {
	var part checkPart
	var fresh Freshness
	_ = s.read(func(x *session) error {
		_, _ = x.part(partCheck, &part)
		fresh = x.st.Freshness
		return nil
	})
	// no node with a rules field, nothing to check the lists for: a device of no such node never asks GitHub (the
	// weekly fetch would tell a third-party proxy's operator that it runs Niko, and raise could-not-verify for nothing)
	if !force && !s.anyField() {
		return
	}
	t := storeTime{s}
	now := t.Present()
	if !force && !part.State.Due(now) && !wantsEarly(part.State, fresh.WantsCheck(s.clock), now) &&
		!wantsFiles(part.State, s.missesNeeded(), now) {
		return
	}
	result := RunCheck(ctx, gh, CheckInput{Trust: s.trust, Accepted: s.accepted(), State: part.State}, t)
	if errors.Is(context.Cause(ctx), ErrCheckStopped) {
		// stopped from outside (the service stopped, its core closed): no try of GitHub's, nothing kept, no failure
		// counted toward could-not-verify. A check that ran out of its time is a failed try as any other: a GitHub
		// (or a path to it) that never finishes an answer is what the alarm is for
		return
	}
	var alarms []Alarm
	need := s.neededSets()
	if v := result.Install; v != nil && v.Manifest != nil {
		files, downloads := s.fetchNeeded(ctx, gh.Commit(v.Commit), v.Manifest, need)
		_, refused, err := s.install(v.Raw, v.Sigs, v.MLDSA, SourceGitHub, files)
		removeAll(downloads)
		if err != nil {
			alarms = append(alarms, Alarm{Code: AlarmManifestRefused, Detail: fmt.Sprintf("version %d from GitHub: %v",
				v.Manifest.Version, err)})
		}
		for _, name := range sortedKeys(refused) {
			alarms = append(alarms, Alarm{Code: AlarmFileRefused, Detail: fmt.Sprintf("%s: %v", name, refused[name])})
		}
	} else if ts := result.Timestamp; ts != nil && ts.Version != nil && ts.Version.Manifest != nil {
		if cur, raw, sigs, mldsa := s.inUse(); cur != nil && cur.SHA256 == ts.Version.Manifest.SHA256 {
			files, downloads := s.fetchNeeded(ctx, gh.Commit(ts.Version.Commit), cur, need)
			if len(files) > 0 {
				_, refused, err := s.install(raw, sigs, mldsa, SourceGitHub, files)
				if err != nil {
					alarms = append(alarms, Alarm{Code: AlarmFileRefused, Detail: err.Error()})
				}
				for _, name := range sortedKeys(refused) {
					alarms = append(alarms, Alarm{Code: AlarmFileRefused, Detail: fmt.Sprintf("%s: %v", name, refused[name])})
				}
			}
			removeAll(downloads)
		}
	}
	if ts := result.Timestamp; ts != nil {
		_, _ = s.offer(ts.Raw, ts.Sig)
	}
	_ = s.change(func(x *session) error {
		return x.setPart(partCheck, checkPart{State: result.State, Alarms: alarms})
	})
}

// wantsEarlyGap is the least time between the tries the freshness asks for ahead of the schedule (WantsCheck).
const wantsEarlyGap = 6 * time.Hour

// wantsEarly says whether the freshness' hint brings the check forward: only after one that completed (a failed one
// waits CheckRetry, or two tries within minutes would read as two days without GitHub), and not more often than
// wantsEarlyGap (lists whose CI stopped signing keep the hint up, and each check asks GitHub for up to five manifests).
func wantsEarly(c CheckState, wants bool, now time.Time) bool {
	return wants && c.Last == CheckOK && now.Unix() >= c.LastTry+int64(wantsEarlyGap/time.Second)
}

// wantsFiles says whether files the synced nodes' rules need, which the manifest in use has and the store lacks,
// bring the check forward: a set's records, which a node does not serve, or a set a node lagging behind serves under
// another SHA-256. Not more often than CheckRetry, whatever the last check's outcome: the rule waits a day at most,
// not the week to the next check.
func wantsFiles(c CheckState, missing bool, now time.Time) bool {
	return missing && now.Unix() >= c.LastTry+int64(CheckRetry/time.Second)
}

// missesNeeded says whether the manifest in use has files the synced nodes' rules need that the store lacks.
func (s *Store) missesNeeded() bool {
	cur, _, _, _ := s.inUse()
	if cur == nil {
		return false
	}
	for _, tag := range s.neededSets() {
		for _, form := range []string{FormSRS, FormEntries} {
			if file, ok := cur.Find(tag, form); ok && !s.hasFile(file) {
				return true
			}
		}
	}
	return false
}

// anyField says whether a synced node has a rules field: the lists are of use to this device.
func (s *Store) anyField() bool {
	nodes := map[string]syncNode{}
	_ = s.read(func(x *session) error {
		_, _ = x.part(partSync, &nodes)
		return nil
	})
	return anyFieldOf(nodes)
}

// neededSets is the sets of the manifest the synced nodes' enforce rules name.
func (s *Store) neededSets() []string {
	nodes := map[string]syncNode{}
	_ = s.read(func(x *session) error {
		_, _ = x.part(partSync, &nodes)
		return nil
	})
	seen := map[string]bool{}
	var out []string
	for _, id := range sortedKeys(nodes) {
		if nodes[id].Field == nil {
			continue
		}
		for _, rule := range nodes[id].Field.Enforce {
			if rule.Set != "" && !strings.HasPrefix(rule.Set, OwnPrefix) && !seen[rule.Set] {
				seen[rule.Set] = true
				out = append(out, rule.Set)
			}
		}
	}
	return out
}

// fetchNeeded fetches from src, by their names, the files of m the sets need that are not on the disk: each set's
// rule-set and, when m has them, its records. It answers them by name, and every download made, for the caller to
// remove.
func (s *Store) fetchNeeded(ctx context.Context, src Source, m *Manifest, sets []string) (map[string]string, []string) {
	files := map[string]string{}
	var downloads []string
	for _, tag := range sets {
		for _, form := range []string{FormSRS, FormEntries} {
			file, ok := m.Find(tag, form)
			if !ok || s.hasFile(file) {
				continue
			}
			out, err := s.incomingFile()
			if err != nil {
				continue
			}
			downloads = append(downloads, out)
			if _, err := src.Get(ctx, file.Name, file.Size, out); err == nil {
				files[file.Name] = out
			}
		}
	}
	return files, downloads
}

func removeAll(paths []string) {
	for _, path := range paths {
		_ = os.Remove(path)
	}
}
