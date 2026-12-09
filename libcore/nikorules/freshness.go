package nikorules

import (
	"errors"
	"fmt"
	"sort"
	"time"
)

// Freshness is FORMAT.md §9 step 7 (rules-v1 §3.5 step 7, §7.3): whether the lists in use are known to be current,
// decided apart from the manifest, which is installed whatever the clock says, from the timestamp's signatures and a
// time the device's owner and the node cannot set.
//
// It is a state machine with no I/O: the store keeps it (it is written as JSON) and feeds it three things — the
// manifest installed (Install), a verified timestamp of that manifest (Offer), a Date just read from GitHub
// (Reference) — and reads Status. The rules:
//
//   - The reference time is the last Date of GitHub plus the time since by the boot clock (Clock.Boot), which counts
//     through sleep and which nobody sets. A signature is confirmed against it alone, never against the device's own
//     clock (Clock.Wall).
//   - A signature is confirmed when its signed time was held against the reference time and is no more than 2 days
//     ahead of it (MaxSignedAhead). Further ahead, it is refused: only a reference refuses.
//   - With no reference (after a reboot, before the next check against GitHub) a signature waits, kept with the
//     boot clock's reading at its receipt. When a reference comes, the signature is held against the reference
//     carried back to that receipt: "иначе подпись «+10 дней», прождавшая неделю, прошла бы предел в 2 дня".
//   - A reboot drops what waits and the reference: both are readings of a clock that started again. A reboot is
//     known by the boot's identifier, never by the clock having gone back: "после перезагрузки они могут обогнать
//     сохранённое значение". An identifier that cannot be read is a reboot.
//   - The freshness is the manifest's own: installing another manifest starts from nothing, and "a confirmed
//     signature of an older manifest never extends a newer one's freshness". It is ordered by the manifest's
//     version; a timestamp has no number.
//   - Of one manifest's confirmed signatures the later signed counts (with the exact term of 14 days it is also the
//     later to expire). A signed time is not required to grow: a signature «of 2099» that waits does not push out
//     honest ones, and one that was refused leaves nothing behind.
//   - What is confirmed stays confirmed across a reboot: it is a fact about the signature. Whether its term has
//     passed is read from the reference time. With no reference in this boot it is read from the later of two
//     times the present is not before, as far as the device knows: the latest Date ever read from GitHub, which is
//     kept, and the device's own clock. So a device kept from GitHub after a restart does not call its lists fresh
//     without end: the clock set back does not go below the kept Date, the clock set ahead only expires sooner, and
//     the status says there is no reference (StatusFreshness.Reference) until a check brings a Date, which decides:
//     "когда expires прошёл по часам устройства, клиент сверяет его с Date от GitHub. Решает Date".
//   - The time read from GitHub does not go back: a Date behind this boot's reference time by more than the slack
//     of a transfer moves nothing and is counted (ErrDateBehind), and the time known is never below the latest Date
//     kept (Latest), in any boot. A skewed or replayed answer cannot bring an expired signature back.
//   - A Date counts as far as signed data reaches: a day past the greatest term of a confirmed signature (Verified).
//     The latest Date kept is not raised past that, so a wrong Date far ahead (a server's clock, once) expires what
//     was confirmed and no more: past the bound everything had expired anyway, and a signature with a later term is
//     fresh again. Such a Date is this boot's reference only until the next Date is read, and does not hold that
//     one back. The honest Dates after it are behind the Date kept: they are taken as the boot's reference all the
//     same, the time known stays at the kept Date until the boot's time reaches it, and until then the status reads
//     as with no reference. With nothing confirmed yet there is no bound, and no Date is kept.
type Freshness struct {
	// Version and SHA256 are the manifest the state is about: the one installed.
	Version uint64 `json:"version"`
	SHA256  string `json:"sha256"`
	// Confirmed is the manifest's confirmed signature with the latest signed time; nil with none.
	Confirmed *FreshSignature `json:"confirmed,omitempty"`
	// Pending is the signatures that wait for a reference, by their signed time.
	Pending []PendingSignature `json:"pending,omitempty"`
	// Ref is the last Date of GitHub taken and where the boot clock stood at it; nil before the first. It is a
	// reference in the boot it names only.
	Ref *Reference `json:"reference,omitempty"`
	// Latest is the latest Date read from GitHub and kept, unix seconds; 0 with none: the present is not before it.
	// A Date is kept as far as a day past Verified, and none is kept while Verified is 0. It outlives a reboot and
	// a change of the manifest.
	Latest int64 `json:"latest_date,omitempty"`
	// Verified is the greatest expires of a signature ever confirmed, of whatever manifest, unix seconds; 0 before
	// the first. A signature that waits, or was refused as signed ahead, does not count: one «of 2099» would lift
	// the bound for good.
	Verified int64 `json:"verified_expires,omitempty"`
	// Behind counts the Dates that came behind the time already known by more than the slack: behind this boot's
	// reference time (not taken), or behind the latest Date kept (taken: see Reference).
	Behind uint64 `json:"dates_behind,omitempty"`
	// Capped counts the Dates that came later than a day past Verified, and were kept only as far as that.
	Capped uint64 `json:"dates_capped,omitempty"`
}

// FreshSignature is the times of a verified timestamp, unix seconds.
type FreshSignature struct {
	Signed  int64 `json:"signed"`
	Expires int64 `json:"expires"`
}

// PendingSignature is a verified timestamp that waits for a reference time, with the boot it was received in and the
// boot clock's reading then.
type PendingSignature struct {
	FreshSignature
	Boot    string        `json:"boot"`
	Elapsed time.Duration `json:"elapsed"`
}

// Reference is a Date read from GitHub (unix seconds), the boot it was read in and the boot clock's reading then.
type Reference struct {
	Date    int64         `json:"date"`
	Boot    string        `json:"boot"`
	Elapsed time.Duration `json:"elapsed"`
}

var (
	// ErrSignedAhead: a timestamp signed more than 2 days ahead of the reference time. It is not kept.
	ErrSignedAhead = errors.New("nikorules: signed more than 2 days ahead of the reference time")
	// ErrDateBehind: a Date of GitHub behind this boot's reference time. It is not taken.
	ErrDateBehind = errors.New("nikorules: a Date behind the reference time")
)

// dateSlack is how far behind the time already known a Date may be and not be an event. A Date is stamped when the
// server answers, and the boot clock is read when the answer has come: between two answers the difference is the
// length of a transfer through the tunnel, the distance of two servers' clocks, and what the device's boot clock
// gained since the last check (100 parts in a million are a minute a week). Within it the fresh Date is taken, so
// the reference never moves back by more than the slack, and never below the latest Date kept.
const dateSlack = 5 * time.Minute

// pastSigned is how far past the greatest confirmed term a Date is kept, in seconds: a day. Up to there a Date
// tells something: that the term has passed. Further, everything confirmed has expired whatever the Date says, so
// keeping it at the bound loses nothing, and a wrong Date costs what was confirmed and not what is signed next.
const pastSigned = int64(24 * 60 * 60)

// maxPending bounds what waits. A node hands over one timestamp at a subscription's update, so honest use keeps a
// few; past the bound the signature signed latest goes, so that signatures «of 2099» (a leaked freshness key) never
// push out an honest one. Old signatures offered again can then push out the newest honest one, which gains a node
// nothing over withholding it.
const maxPending = 32

const aheadSeconds = int64(MaxSignedAhead / time.Second)

// Install says which manifest is installed. Another manifest than the state is about starts its freshness from
// nothing: no signature of the former one counts for it. The reference, the latest Date kept and the greatest term
// confirmed stay: they are facts about time.
func (f *Freshness) Install(m *Manifest) {
	if m == nil || f.Version == m.Version && f.SHA256 == m.SHA256 {
		return
	}
	f.Version, f.SHA256 = m.Version, m.SHA256
	f.Confirmed, f.Pending = nil, nil
}

// reference is this boot's reference time by its Date alone: the last Date taken plus the boot clock's time since,
// when the boot is the same.
func (f *Freshness) reference(c Clock) (int64, bool) {
	if f.Ref == nil {
		return 0, false
	}
	boot, elapsed, ok := c.Boot()
	if !ok || boot == "" || boot != f.Ref.Boot || elapsed < f.Ref.Elapsed {
		return 0, false
	}
	return f.Ref.Date + int64((elapsed-f.Ref.Elapsed)/time.Second), true
}

// now is the time known in a boot with a reference: the reference time, and not below the latest Date kept.
func (f *Freshness) now(c Clock) (int64, bool) {
	at, ok := f.reference(c)
	if !ok {
		return 0, false
	}
	return max(at, f.Latest), true
}

// reached says whether signed data reaches a Date: it is no later than a day past the greatest term confirmed. With
// nothing confirmed there is no bound to hold it against.
func (f *Freshness) reached(date int64) bool {
	return f.Verified == 0 || date <= f.Verified+pastSigned
}

// sweep drops what waits from another boot: "После перезагрузки ждущая подпись отбрасывается и берётся заново".
func (f *Freshness) sweep(c Clock) {
	boot, elapsed, ok := c.Boot()
	kept := f.Pending[:0]
	for _, p := range f.Pending {
		// a reading ahead of the clock's present one is not of this boot either, whatever the identifier says
		if ok && boot != "" && p.Boot == boot && p.Elapsed <= elapsed {
			kept = append(kept, p)
		}
	}
	f.Pending = kept
	if len(f.Pending) == 0 {
		f.Pending = nil
	}
}

// confirm counts a signature held against a reference: "of one manifest's confirmed signatures the later counts".
func (f *Freshness) confirm(s FreshSignature) {
	if f.Confirmed == nil || s.Signed > f.Confirmed.Signed {
		f.Confirmed = &s
	}
	f.Verified = max(f.Verified, s.Expires)
}

// Offer takes a timestamp VerifyTimestamp verified for the installed manifest. With a reference time it is confirmed,
// or refused with ErrSignedAhead; with none it waits. A timestamp of another manifest than the installed one is
// ErrTimestampManifest and changes nothing.
func (f *Freshness) Offer(c Clock, ts *Timestamp) error {
	if ts == nil || ts.Version != f.Version || ts.SHA256 != f.SHA256 {
		return fmt.Errorf("%w: the freshness is of version %d", ErrTimestampManifest, f.Version)
	}
	f.sweep(c)
	signature := FreshSignature{Signed: ts.Signed, Expires: ts.Expires}
	if now, ok := f.now(c); ok {
		if signature.Signed-now > aheadSeconds {
			return fmt.Errorf("%w: signed %d, the reference time is %d", ErrSignedAhead, signature.Signed, now)
		}
		f.confirm(signature)
		return nil
	}
	boot, elapsed, ok := c.Boot()
	if !ok || boot == "" {
		// nothing to keep it with: it is fetched again when there is a reference
		return nil
	}
	for _, p := range f.Pending {
		if p.Signed == signature.Signed {
			// it waits already, from its first receipt
			return nil
		}
	}
	f.Pending = append(f.Pending, PendingSignature{signature, boot, elapsed})
	sort.SliceStable(f.Pending, func(i, j int) bool { return f.Pending[i].Signed < f.Pending[j].Signed })
	if len(f.Pending) > maxPending {
		f.Pending = f.Pending[:maxPending]
	}
	return nil
}

// Reference takes a Date just read from GitHub (the zero time: none, nothing changes). It becomes this boot's
// reference, and every signature that waits is settled against it, carried back to the signature's receipt: confirmed
// when its signed time is no more than 2 days ahead of that, dropped otherwise.
//
// The time does not go back. A Date behind this boot's reference time by more than a transfer's length (dateSlack)
// is ErrDateBehind: it is counted and changes nothing. That is so for a reference signed data reaches. One that is
// past it — a wrong Date far ahead, or the Date of a device long away until a signature of the present is confirmed
// — holds no Date back: it is the reference until the next Date is read, whichever way that one lies. Such a
// Date is counted all the same (Behind). Safety does not rest on the reference: the time known never goes below the
// latest Date kept, so a Date put back cannot revive a term that Date has passed.
//
// A Date behind the latest Date kept is counted and taken all the same: it tells where the boot clock stands, the
// time known stays at the kept Date (now), and Status reads as with no reference until the boot's time has reached
// it. The kept Date is ahead of an honest one only after a wrong Date, and then by no more than what a signature's
// term and a day leave: to refuse honest Dates that long would leave the device with no reference at all.
//
// The latest Date kept is raised to the Date, and not past a day after the greatest term confirmed (Capped counts a
// Date later than that); with nothing confirmed ever, no Date is kept.
func (f *Freshness) Reference(c Clock, date time.Time) error {
	if date.IsZero() {
		return nil
	}
	f.sweep(c)
	read := date.Unix()
	slack := int64(dateSlack / time.Second)
	counted := false
	if at, ok := f.reference(c); ok && at-read > slack {
		f.Behind++
		if f.reached(f.Ref.Date) {
			return fmt.Errorf("%w: the Date is %d, the reference time is %d", ErrDateBehind, read, at)
		}
		// the reference is past what signed data reaches: it may be the wrong one, so the Date is taken, but it is
		// counted, as it is behind what this boot knew
		counted = true
	}
	// Taken. Within the slack of the latest Date kept the reference is set at that Date, not below it: a fresh Date
	// puts right a boot clock that runs a little fast, and two servers' clocks differ. Further behind, it is
	// counted, and the reference is set at the Date as read: the boot's time then runs below the kept Date, which
	// the time known does not go under, and comes to it at the true pace.
	anchor := max(read, f.Latest)
	if f.Latest-read > slack {
		if !counted {
			f.Behind++
		}
		anchor = read
	}
	boot, elapsed, ok := c.Boot()
	if ok && boot != "" {
		f.Ref = &Reference{Date: anchor, Boot: boot, Elapsed: elapsed}
		for _, p := range f.Pending {
			// held against the time known, as a signature offered now would be
			atReceipt := max(read, f.Latest) - int64((elapsed-p.Elapsed)/time.Second)
			if p.Signed-atReceipt <= aheadSeconds {
				f.confirm(p.FreshSignature)
			}
		}
		f.Pending = nil
	}
	// The Date is kept, as far as signed data reaches: after what waited was settled, so that the signature a check
	// brought with its Date counts. With no clock to carry it the Date is kept all the same, and nothing waits.
	if f.Verified != 0 {
		bound := f.Verified + pastSigned
		if read > bound {
			f.Capped++
		}
		f.Latest = max(f.Latest, min(read, bound))
	}
	return nil
}

// Status is the freshness of the installed manifest: confirmed, unconfirmed (no signature of this manifest is
// confirmed) or expired (the confirmed signature's term has passed). The term is held against the reference time.
// With no reference in this boot, or with one that has not reached the latest Date kept, it is held against the
// later of that Date and the device's clock, and Reference is false: the state stands until a check brings a Date
// that decides. It changes nothing.
func (f *Freshness) Status(c Clock) StatusFreshness {
	now, referenced := f.reference(c)
	if referenced = referenced && now >= f.Latest; !referenced {
		now = max(f.Latest, c.Wall().Unix())
	}
	out := StatusFreshness{State: FreshnessUnconfirmed, Reference: referenced}
	if f.Confirmed == nil {
		return out
	}
	out.State, out.Signed, out.Expires = FreshnessConfirmed, f.Confirmed.Signed, f.Confirmed.Expires
	if now >= f.Confirmed.Expires {
		out.State = FreshnessExpired
	}
	return out
}

// WantsCheck is the hint that a check against GitHub is worth making now, ahead of its schedule: the confirmed
// signature has expired, by the status or by the device's clock alone ("когда expires прошёл по часам устройства,
// клиент сверяет его с Date от GitHub. Решает Date"), or a signature that waits is more than 2 days ahead of that
// clock. The hint changes nothing.
func (f *Freshness) WantsCheck(c Clock) bool {
	wall := c.Wall().Unix()
	if f.Confirmed != nil && (wall >= f.Confirmed.Expires || f.Status(c).State == FreshnessExpired) {
		return true
	}
	boot, _, ok := c.Boot()
	for _, p := range f.Pending {
		if ok && p.Boot == boot && p.Signed-wall > aheadSeconds {
			return true
		}
	}
	return false
}
