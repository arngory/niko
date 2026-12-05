package nikorules

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// fakeClock is a device: its wall clock, which anybody sets, and its boot clock with the boot's identifier
type fakeClock struct {
	wall    time.Time
	boot    string
	elapsed time.Duration
	noBoot  bool
}

func (c *fakeClock) Wall() time.Time { return c.wall }

func (c *fakeClock) Boot() (string, time.Duration, bool) {
	if c.noBoot {
		return "", 0, false
	}
	return c.boot, c.elapsed, true
}

// pass lets time pass on both clocks
func (c *fakeClock) pass(d time.Duration) {
	c.wall = c.wall.Add(d)
	c.elapsed += d
}

// reboot starts the boot clock again under another identifier; the wall clock goes on
func (c *fakeClock) reboot(id string, elapsed time.Duration) {
	c.boot, c.elapsed = id, elapsed
}

const (
	day = 24 * time.Hour
	// the true time the tests start at, unix seconds: what GitHub's Date says
	t0 = int64(1767225600)
)

func at(unix int64) time.Time { return time.Unix(unix, 0) }

func days(n int64) int64 { return n * 86400 }

var (
	manifestOne = &Manifest{Version: 41, SHA256: strings.Repeat("1", 64)}
	manifestTwo = &Manifest{Version: 42, SHA256: strings.Repeat("2", 64)}
)

// stamp is a verified timestamp of m signed at a time, with the term of 14 days
func stamp(m *Manifest, signed int64) *Timestamp {
	return &Timestamp{Version: m.Version, SHA256: m.SHA256, Signed: signed, Expires: signed + days(14)}
}

// device is a clock an hour after its boot, whose wall clock is right, and the freshness of manifestOne
func device() (*fakeClock, *Freshness) {
	c := &fakeClock{wall: at(t0), boot: "boot_id:a", elapsed: time.Hour}
	f := &Freshness{}
	f.Install(manifestOne)
	return c, f
}

// mustReference gives the state a Date it is to take
func mustReference(t *testing.T, f *Freshness, c Clock, date time.Time) {
	t.Helper()
	if err := f.Reference(c, date); err != nil {
		t.Fatalf("the Date %d: %v", date.Unix(), err)
	}
}

func wantState(t *testing.T, f *Freshness, c Clock, state string, signed int64) {
	t.Helper()
	got := f.Status(c)
	_, referenced := f.now(c)
	want := StatusFreshness{State: state, Signed: signed, Reference: referenced}
	if signed != 0 {
		want.Expires = signed + days(14)
	}
	if got != want {
		t.Fatalf("the freshness is %+v, want %+v", got, want)
	}
}

func TestFreshnessConfirmedAgainstAReference(t *testing.T) {
	c, f := device()
	wantState(t, f, c, FreshnessUnconfirmed, 0)
	mustReference(t, f, c, at(t0))
	if err := f.Offer(c, stamp(manifestOne, t0-3600)); err != nil {
		t.Fatal(err)
	}
	wantState(t, f, c, FreshnessConfirmed, t0-3600)
	if len(f.Pending) != 0 {
		t.Errorf("%d signatures wait beside a reference", len(f.Pending))
	}
	// it holds for its term by the reference time, and not a second longer
	c.pass(14*day - time.Hour - time.Second)
	wantState(t, f, c, FreshnessConfirmed, t0-3600)
	c.pass(time.Second)
	wantState(t, f, c, FreshnessExpired, t0-3600)
	c.pass(365 * day)
	wantState(t, f, c, FreshnessExpired, t0-3600)
	// a later signature of the same manifest counts in its place
	mustReference(t, f, c, at(t0+days(380)))
	if err := f.Offer(c, stamp(manifestOne, t0+days(380))); err != nil {
		t.Fatal(err)
	}
	wantState(t, f, c, FreshnessConfirmed, t0+days(380))
}

// "signed more than 2 days ahead of the reader's reference time leaves it unconfirmed": refused, and nothing of it kept
func TestFreshnessTwoDaysAhead(t *testing.T) {
	c, f := device()
	mustReference(t, f, c, at(t0))
	c.pass(time.Hour) // the reference time is now t0 + 1 h
	now := t0 + 3600
	if err := f.Offer(c, stamp(manifestOne, now+days(2)+1)); !errors.Is(err, ErrSignedAhead) {
		t.Fatalf("2 days and a second ahead: %v", err)
	}
	wantState(t, f, c, FreshnessUnconfirmed, 0)
	if f.Confirmed != nil || len(f.Pending) != 0 {
		t.Fatalf("a refused signature left %+v", f)
	}
	if err := f.Offer(c, stamp(manifestOne, now+days(2))); err != nil {
		t.Fatalf("2 days ahead: %v", err)
	}
	wantState(t, f, c, FreshnessConfirmed, now+days(2))
	// a signature from the past is confirmed as well, and reads as expired when its term has passed
	c2, f2 := device()
	mustReference(t, f2, c2, at(t0))
	if err := f2.Offer(c2, stamp(manifestOne, t0-days(20))); err != nil {
		t.Fatal(err)
	}
	wantState(t, f2, c2, FreshnessExpired, t0-days(20))
}

// The device's own clock confirms nothing and refuses nothing, and beside a reference time it decides nothing: with it
// in 2099 or in 1970 the outcome is the same.
func TestFreshnessWallClockDecidesNothing(t *testing.T) {
	for name, wall := range map[string]time.Time{
		"in 2099":            time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC),
		"in 1970":            time.Unix(0, 0),
		"ten days ahead":     at(t0 + days(10)),
		"a fortnight behind": at(t0 - days(14)),
	} {
		c, f := device()
		c.wall = wall
		// with no reference, a signature the wall clock finds current still waits
		if err := f.Offer(c, stamp(manifestOne, wall.Unix())); err != nil {
			t.Fatal(err)
		}
		wantState(t, f, c, FreshnessUnconfirmed, 0)
		mustReference(t, f, c, at(t0))
		if err := f.Offer(c, stamp(manifestOne, t0)); err != nil {
			t.Fatalf("the wall clock %s: %v", name, err)
		}
		if err := f.Offer(c, stamp(manifestOne, t0+days(10))); !errors.Is(err, ErrSignedAhead) {
			t.Fatalf("the wall clock %s, a signature ten days ahead: %v", name, err)
		}
		c.pass(13 * day)
		wantState(t, f, c, FreshnessConfirmed, t0)
		c.pass(day)
		wantState(t, f, c, FreshnessExpired, t0)
	}
}

// "иначе подпись «+10 дней», прождавшая неделю, прошла бы предел в 2 дня": it stays unconfirmed however long one
// waits with no reference, and when a reference comes it is held against the time of its receipt
func TestFreshnessTenDaysAheadNeverConfirmedByWaiting(t *testing.T) {
	c, f := device()
	ahead := stamp(manifestOne, t0+days(10))
	if err := f.Offer(c, ahead); err != nil {
		t.Fatal(err)
	}
	wantState(t, f, c, FreshnessUnconfirmed, 0)
	if len(f.Pending) != 1 {
		t.Fatalf("%d signatures wait", len(f.Pending))
	}
	waited := time.Duration(0)
	for _, more := range []time.Duration{time.Hour, day, 7 * day, 30 * day, 365 * day, 10 * 365 * day} {
		c.pass(more)
		waited += more
		// offered again and again while it waits: its receipt stays the first
		if err := f.Offer(c, ahead); err != nil {
			t.Fatal(err)
		}
		wantState(t, f, c, FreshnessUnconfirmed, 0)
		if len(f.Pending) != 1 || f.Pending[0].Elapsed != time.Hour {
			t.Fatalf("after %v: %+v", waited, f.Pending)
		}
	}

	// the case of the specification: it waits 8 days and 1 hour, the reference comes, and the signature is by then
	// less than 2 days ahead of the present; at its receipt it was 10 days ahead
	c, f = device()
	if err := f.Offer(c, ahead); err != nil {
		t.Fatal(err)
	}
	c.pass(8*day + time.Hour)
	mustReference(t, f, c, at(t0+days(8)+3600))
	wantState(t, f, c, FreshnessUnconfirmed, 0)
	if len(f.Pending) != 0 {
		t.Fatalf("it still waits: %+v", f.Pending)
	}
	// fetched again now, with the reference, it is what it is now: less than 2 days ahead
	if err := f.Offer(c, ahead); err != nil {
		t.Fatal(err)
	}
	wantState(t, f, c, FreshnessConfirmed, t0+days(10))

	// the limit, to the second, carried back to the receipt
	for _, c2 := range []struct {
		aheadAtReceipt int64
		confirmed      bool
	}{{days(2), true}, {days(2) + 1, false}, {0, true}, {-days(3), true}} {
		c, f := device()
		ts := stamp(manifestOne, t0+c2.aheadAtReceipt)
		if err := f.Offer(c, ts); err != nil {
			t.Fatal(err)
		}
		c.pass(5 * day)
		mustReference(t, f, c, at(t0+days(5)))
		if got := f.Status(c).State != FreshnessUnconfirmed; got != c2.confirmed {
			t.Errorf("%d seconds ahead at its receipt: confirmed %v", c2.aheadAtReceipt, got)
		}
	}
}

// an honest signature that waited is confirmed when the reference comes, against the time of its receipt
func TestFreshnessPendingConfirmed(t *testing.T) {
	c, f := device()
	if err := f.Offer(c, stamp(manifestOne, t0-3600)); err != nil {
		t.Fatal(err)
	}
	c.pass(6 * day)
	wantState(t, f, c, FreshnessUnconfirmed, 0)
	mustReference(t, f, c, at(t0+days(6)))
	wantState(t, f, c, FreshnessConfirmed, t0-3600)
	if len(f.Pending) != 0 {
		t.Errorf("%+v still waits", f.Pending)
	}
	// and one that waited past its term is confirmed and expired
	c, f = device()
	if err := f.Offer(c, stamp(manifestOne, t0)); err != nil {
		t.Fatal(err)
	}
	c.pass(15 * day)
	mustReference(t, f, c, at(t0+days(15)))
	wantState(t, f, c, FreshnessExpired, t0)
}

// "После перезагрузки ждущая подпись отбрасывается и берётся заново"
func TestFreshnessRebootDropsPending(t *testing.T) {
	for name, reboot := range map[string]func(c *fakeClock){
		"the boot clock starts again":         func(c *fakeClock) { c.reboot("boot_id:b", time.Minute) },
		"the boot clock cannot be read":       func(c *fakeClock) { c.noBoot = true },
		"the boot's identifier is empty":      func(c *fakeClock) { c.boot = "" },
		"the same identifier, the clock back": func(c *fakeClock) { c.elapsed = time.Minute },
	} {
		c, f := device()
		if err := f.Offer(c, stamp(manifestOne, t0)); err != nil {
			t.Fatal(err)
		}
		if len(f.Pending) != 1 {
			t.Fatalf("%s: %d signatures wait before the reboot", name, len(f.Pending))
		}
		c.pass(time.Hour)
		reboot(c)
		// whatever comes first after the reboot finds nothing waiting
		wantState(t, f, c, FreshnessUnconfirmed, 0)
		mustReference(t, f, c, at(t0+3600))
		wantState(t, f, c, FreshnessUnconfirmed, 0)
		if len(f.Pending) != 0 || f.Confirmed != nil {
			t.Errorf("%s: after the reboot %+v", name, f)
		}
	}
}

// "Перезагрузку узнают по сохранённому идентификатору загрузки, а не по тому, что монотонные часы пошли назад: после
// перезагрузки они могут обогнать сохранённое значение"
func TestFreshnessChangedBootIDIsAReboot(t *testing.T) {
	c, f := device()
	if err := f.Offer(c, stamp(manifestOne, t0+days(10))); err != nil {
		t.Fatal(err)
	}
	// the new boot's clock is already past the reading kept with the signature: only the identifier tells
	c.reboot("boot_id:b", 30*day)
	mustReference(t, f, c, at(t0+days(40)))
	wantState(t, f, c, FreshnessUnconfirmed, 0)
	if len(f.Pending) != 0 {
		t.Fatalf("%+v waits over a reboot", f.Pending)
	}

	// the reference does not outlive the boot either: a signature offered after the reboot waits, though the clock
	// reads more than at the reference
	c, f = device()
	mustReference(t, f, c, at(t0))
	c.reboot("boot_id:b", 2*time.Hour)
	ahead := stamp(manifestOne, t0+days(10))
	if err := f.Offer(c, ahead); err != nil {
		t.Fatalf("with the former boot's reference: %v", err)
	}
	wantState(t, f, c, FreshnessUnconfirmed, 0)
	if len(f.Pending) != 1 || f.Pending[0].Boot != "boot_id:b" {
		t.Fatalf("%+v", f.Pending)
	}
	// the identifier's source changed (BOOT_COUNT for boot_id): a reboot
	c.boot = "boot_count:7"
	mustReference(t, f, c, at(t0+7200))
	wantState(t, f, c, FreshnessUnconfirmed, 0)
	// and the same value under another source is another identifier
	c, f = device()
	c.boot = "boot_id:7"
	if err := f.Offer(c, stamp(manifestOne, t0)); err != nil {
		t.Fatal(err)
	}
	c.boot = "boot_count:7"
	mustReference(t, f, c, at(t0))
	wantState(t, f, c, FreshnessUnconfirmed, 0)
}

// "a confirmed signature of an older manifest never extends a newer one's freshness"
func TestFreshnessIsTheManifestsOwn(t *testing.T) {
	c, f := device()
	mustReference(t, f, c, at(t0))
	old := stamp(manifestOne, t0)
	if err := f.Offer(c, old); err != nil {
		t.Fatal(err)
	}
	wantState(t, f, c, FreshnessConfirmed, t0)
	// installed again, the same manifest keeps what it has
	f.Install(manifestOne)
	f.Install(nil)
	wantState(t, f, c, FreshnessConfirmed, t0)

	f.Install(manifestTwo)
	wantState(t, f, c, FreshnessUnconfirmed, 0)
	// the older manifest's signature, offered again, is not this manifest's
	if err := f.Offer(c, old); !errors.Is(err, ErrTimestampManifest) {
		t.Fatalf("the older manifest's signature: %v", err)
	}
	later := stamp(manifestOne, t0+days(1))
	if err := f.Offer(c, later); !errors.Is(err, ErrTimestampManifest) {
		t.Fatalf("a later signature of the older manifest: %v", err)
	}
	wantState(t, f, c, FreshnessUnconfirmed, 0)
	// its number with another manifest's hash, its hash with another number
	if err := f.Offer(c, &Timestamp{Version: 42, SHA256: manifestOne.SHA256, Signed: t0, Expires: t0 + days(14)}); !errors.Is(err, ErrTimestampManifest) {
		t.Fatalf("%v", err)
	}
	if err := f.Offer(c, &Timestamp{Version: 41, SHA256: manifestTwo.SHA256, Signed: t0, Expires: t0 + days(14)}); !errors.Is(err, ErrTimestampManifest) {
		t.Fatalf("%v", err)
	}
	if err := f.Offer(c, nil); !errors.Is(err, ErrTimestampManifest) {
		t.Fatalf("%v", err)
	}
	wantState(t, f, c, FreshnessUnconfirmed, 0)
	// its own counts
	if err := f.Offer(c, stamp(manifestTwo, t0-days(1))); err != nil {
		t.Fatal(err)
	}
	wantState(t, f, c, FreshnessConfirmed, t0-days(1))

	// what waited for the older manifest does not turn into the newer one's when the reference comes
	c, f = device()
	if err := f.Offer(c, old); err != nil {
		t.Fatal(err)
	}
	f.Install(manifestTwo)
	mustReference(t, f, c, at(t0))
	wantState(t, f, c, FreshnessUnconfirmed, 0)
	// nor does going back to the older manifest bring its freshness back
	c, f = device()
	mustReference(t, f, c, at(t0))
	if err := f.Offer(c, old); err != nil {
		t.Fatal(err)
	}
	f.Install(manifestTwo)
	f.Install(manifestOne)
	wantState(t, f, c, FreshnessUnconfirmed, 0)
}

// "Время подписи клиент не считает монотонным: иначе однажды принятая подпись «из 2099 года» заблокировала бы все
// честные обновления после неё"
func TestFreshnessSignatureOf2099BlocksNothing(t *testing.T) {
	year2099 := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC).Unix()
	honest := stamp(manifestOne, t0-3600)

	// with a reference: refused, nothing kept, the honest one confirmed after it
	c, f := device()
	mustReference(t, f, c, at(t0))
	if err := f.Offer(c, stamp(manifestOne, year2099)); !errors.Is(err, ErrSignedAhead) {
		t.Fatalf("%v", err)
	}
	if err := f.Offer(c, honest); err != nil {
		t.Fatal(err)
	}
	wantState(t, f, c, FreshnessConfirmed, t0-3600)

	// with no reference: both wait, "ждущая честные подписи не вытесняет", and the reference settles each
	for _, first := range []bool{true, false} {
		c, f := device()
		offers := []*Timestamp{stamp(manifestOne, year2099), honest}
		if !first {
			offers[0], offers[1] = offers[1], offers[0]
		}
		for _, ts := range offers {
			if err := f.Offer(c, ts); err != nil {
				t.Fatal(err)
			}
		}
		if len(f.Pending) != 2 {
			t.Fatalf("%d signatures wait", len(f.Pending))
		}
		c.pass(3 * day)
		mustReference(t, f, c, at(t0+days(3)))
		wantState(t, f, c, FreshnessConfirmed, t0-3600)
		if len(f.Pending) != 0 {
			t.Fatalf("%+v still waits", f.Pending)
		}
		// and the next day's honest signature counts after it
		c.pass(day)
		if err := f.Offer(c, stamp(manifestOne, t0+days(4)-3600)); err != nil {
			t.Fatal(err)
		}
		wantState(t, f, c, FreshnessConfirmed, t0+days(4)-3600)
	}

	// a flood of them, each of another second of 2099, around the honest one: it is still there when the reference
	// comes, and what waits stays bounded
	for _, honestAt := range []int{0, 500, 999} {
		c, f := device()
		for i := 0; i < 1000; i++ {
			if i == honestAt {
				if err := f.Offer(c, honest); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.Offer(c, stamp(manifestOne, year2099+int64(i))); err != nil {
				t.Fatal(err)
			}
		}
		if len(f.Pending) > maxPending {
			t.Fatalf("%d signatures wait", len(f.Pending))
		}
		mustReference(t, f, c, at(t0))
		wantState(t, f, c, FreshnessConfirmed, t0-3600)
	}

	// the furthest a confirmed signature runs ahead of an honest one is 2 days: the honest one of the next day is
	// taken without an error, and the one signed later than it counts
	c, f = device()
	mustReference(t, f, c, at(t0))
	if err := f.Offer(c, stamp(manifestOne, t0+days(2))); err != nil {
		t.Fatal(err)
	}
	c.pass(day)
	if err := f.Offer(c, stamp(manifestOne, t0+days(1))); err != nil {
		t.Fatalf("an honest signature after one 2 days ahead: %v", err)
	}
	wantState(t, f, c, FreshnessConfirmed, t0+days(2))
	c.pass(2 * day)
	if err := f.Offer(c, stamp(manifestOne, t0+days(3))); err != nil {
		t.Fatal(err)
	}
	wantState(t, f, c, FreshnessConfirmed, t0+days(3))
}

// "of one manifest's confirmed signatures the later counts", in whatever order they come
func TestFreshnessLaterSignedCounts(t *testing.T) {
	for _, order := range [][]int64{{0, 1, 2}, {2, 1, 0}, {1, 2, 0}, {2, 0, 1}} {
		c, f := device()
		mustReference(t, f, c, at(t0+days(2)))
		for _, d := range order {
			if err := f.Offer(c, stamp(manifestOne, t0+days(d))); err != nil {
				t.Fatal(err)
			}
		}
		wantState(t, f, c, FreshnessConfirmed, t0+days(2))
		// and among those that waited
		c, f = device()
		for _, d := range order {
			if err := f.Offer(c, stamp(manifestOne, t0+days(d)-days(1))); err != nil {
				t.Fatal(err)
			}
		}
		mustReference(t, f, c, at(t0))
		wantState(t, f, c, FreshnessConfirmed, t0+days(1))
	}
}

// what is confirmed stays confirmed over a reboot; with no reference in the new boot its term is held against the
// later of the latest Date read and the device's clock, so a device kept from GitHub does not call its lists fresh
// without end; and the status says there is no reference, until a check brings a Date, which decides
func TestFreshnessOverAReboot(t *testing.T) {
	year2099 := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	for name, reboot := range map[string]func(c *fakeClock){
		"the boot clock starts again":   func(c *fakeClock) { c.reboot("boot_id:b", time.Minute) },
		"the boot clock cannot be read": func(c *fakeClock) { c.noBoot = true },
	} {
		c, f := device()
		mustReference(t, f, c, at(t0))
		if err := f.Offer(c, stamp(manifestOne, t0)); err != nil {
			t.Fatal(err)
		}
		if got := f.Status(c); got != (StatusFreshness{State: FreshnessConfirmed, Signed: t0, Expires: t0 + days(14), Reference: true}) {
			t.Fatalf("%s: before the reboot %+v", name, got)
		}
		c.pass(3 * day)
		reboot(c)
		confirmed := StatusFreshness{State: FreshnessConfirmed, Signed: t0, Expires: t0 + days(14)}
		expired := StatusFreshness{State: FreshnessExpired, Signed: t0, Expires: t0 + days(14)}
		if got := f.Status(c); got != confirmed {
			t.Fatalf("%s: after the reboot %+v, want %+v", name, got, confirmed)
		}
		// GitHub is not reached, days pass: the device's clock comes to the term, to the second
		c.wall = at(t0 + days(14) - 1)
		if got := f.Status(c); got != confirmed || f.WantsCheck(c) {
			t.Fatalf("%s: a second before the term by the device's clock: %+v", name, got)
		}
		c.wall = at(t0 + days(14))
		if got := f.Status(c); got != expired || !f.WantsCheck(c) {
			t.Fatalf("%s: at the term by the device's clock: %+v, a check wanted %v", name, got, f.WantsCheck(c))
		}
		c.wall = year2099
		if got := f.Status(c); got != expired {
			t.Fatalf("%s: the device's clock in 2099: %+v", name, got)
		}
		// the clock set back does not go below the latest Date read, which is before the term here
		for _, wall := range []time.Time{at(t0 - days(400)), time.Unix(0, 0), {}} {
			c.wall = wall
			if got := f.Status(c); got != confirmed {
				t.Fatalf("%s: the device's clock set back to %v: %+v", name, wall, got)
			}
		}
		if c.noBoot {
			continue
		}
		// the check brings a Date: it decides, whatever the device's clock says
		c.wall = year2099
		mustReference(t, f, c, at(t0+days(10)))
		confirmed.Reference, expired.Reference = true, true
		if got := f.Status(c); got != confirmed {
			t.Fatalf("%s: with a Date inside the term and the clock in 2099: %+v", name, got)
		}
		c.wall = time.Unix(0, 0)
		c.pass(4 * day)
		if got := f.Status(c); got != expired {
			t.Fatalf("%s: with the reference past the term and the clock in 1970: %+v", name, got)
		}
	}

	// the latest Date read was already past the term: expired after the reboot too, though the device's clock, set
	// back, says it is fresh
	c, f := device()
	mustReference(t, f, c, at(t0))
	if err := f.Offer(c, stamp(manifestOne, t0)); err != nil {
		t.Fatal(err)
	}
	c.pass(15 * day)
	mustReference(t, f, c, at(t0+days(15)))
	wantState(t, f, c, FreshnessExpired, t0)
	c.reboot("boot_id:b", time.Minute)
	for _, wall := range []time.Time{at(t0), at(t0 + days(1)), time.Unix(0, 0)} {
		c.wall = wall
		if got := f.Status(c); got != (StatusFreshness{State: FreshnessExpired, Signed: t0, Expires: t0 + days(14)}) {
			t.Fatalf("the device's clock set back to %v after a Date past the term: %+v", wall, got)
		}
		if !f.WantsCheck(c) {
			t.Errorf("expired by the latest Date read, and no check wanted")
		}
	}
	// the reference lost from the state (the latest Date is kept apart): the same
	f.Ref = nil
	wantState(t, f, c, FreshnessExpired, t0)

	// nothing confirmed: the device's clock makes nothing of it, in 2099 either
	c, f = device()
	c.wall = year2099
	if got := f.Status(c); got != (StatusFreshness{State: FreshnessUnconfirmed}) {
		t.Fatalf("%+v", got)
	}
}

// The time read from GitHub does not go back: a Date behind the time already known moves nothing and is counted.
func TestFreshnessDateDoesNotGoBack(t *testing.T) {
	slack := int64(dateSlack / time.Second)
	c, f := device()
	mustReference(t, f, c, at(t0))
	c.pass(day) // the reference time is t0 + 1 day
	kept := *f.Ref
	unchanged := func(what string) {
		t.Helper()
		if *f.Ref != kept || f.Latest != kept.Date {
			t.Fatalf("%s: the reference is %+v, the latest Date %d; they were %+v", what, *f.Ref, f.Latest, kept)
		}
		if now, ok := f.now(c); !ok || now != t0+days(1) {
			t.Fatalf("%s: the reference time is %d %v", what, now, ok)
		}
	}
	// an older Date after a newer one: the one the reference was made of, a day behind the reference time
	if err := f.Reference(c, at(t0)); !errors.Is(err, ErrDateBehind) || f.Behind != 1 {
		t.Fatalf("a Date a day behind: %v, counted %d", err, f.Behind)
	}
	unchanged("a Date a day behind")
	if err := f.Reference(c, time.Unix(1, 0)); !errors.Is(err, ErrDateBehind) || f.Behind != 2 {
		t.Fatalf("a Date of 1970: %v, counted %d", err, f.Behind)
	}
	unchanged("a Date of 1970")
	// a second past the slack
	if err := f.Reference(c, at(t0+days(1)-slack-1)); !errors.Is(err, ErrDateBehind) || f.Behind != 3 {
		t.Fatalf("a Date behind by the slack and a second: %v, counted %d", err, f.Behind)
	}
	unchanged("a Date behind by the slack and a second")
	// within the slack it is no event: the fresh Date is the reference, which so moves back by no more than the
	// slack, and the latest Date read moves on
	mustReference(t, f, c, at(t0+days(1)-slack))
	if f.Behind != 3 || f.Ref.Date != t0+days(1)-slack || f.Ref.Elapsed != day+time.Hour || f.Latest != t0+days(1)-slack {
		t.Fatalf("a Date behind by the slack: %+v, the latest %d, counted %d", f.Ref, f.Latest, f.Behind)
	}
	// the same Date again, and a later one: the boot clock goes on from it as before
	mustReference(t, f, c, at(t0+days(1)-slack))
	mustReference(t, f, c, at(t0+days(1)+7))
	if f.Ref.Date != t0+days(1)+7 || f.Ref.Elapsed != day+time.Hour || f.Latest != t0+days(1)+7 || f.Behind != 3 {
		t.Fatalf("%+v, the latest Date %d", f.Ref, f.Latest)
	}
	c.pass(90 * time.Second)
	if now, ok := f.now(c); !ok || now != t0+days(1)+97 {
		t.Fatalf("%d %v", now, ok)
	}
	// a Date a little behind the latest read, from a server whose clock is behind another's: the reference is not
	// set below the latest Date
	mustReference(t, f, c, at(t0+days(1)+7))
	if f.Ref.Date != t0+days(1)+7 || f.Ref.Elapsed != day+time.Hour+90*time.Second || f.Latest != t0+days(1)+7 {
		t.Fatalf("%+v, the latest Date %d", f.Ref, f.Latest)
	}

	// a boot clock that gains 100 parts in a million, checked once a week for a year: every Date is taken, and the
	// reference time is never more than the week's gain ahead of the Date
	c, f = device()
	mustReference(t, f, c, at(t0))
	for week := int64(1); week <= 52; week++ {
		c.elapsed += 7*day + 7*day/10000
		if now, _ := f.now(c); now-(t0+days(7*week)) > 61 || now < t0+days(7*week) {
			t.Fatalf("week %d: the reference time is %d s ahead of the Date", week, now-(t0+days(7*week)))
		}
		mustReference(t, f, c, at(t0+days(7*week)))
		if now, _ := f.now(c); now != t0+days(7*week) || f.Behind != 0 {
			t.Fatalf("week %d: the reference time is %d, counted %d", week, now, f.Behind)
		}
	}

	// an old Date does not bring an expired signature back
	c, f = device()
	mustReference(t, f, c, at(t0))
	if err := f.Offer(c, stamp(manifestOne, t0)); err != nil {
		t.Fatal(err)
	}
	c.pass(15 * day)
	wantState(t, f, c, FreshnessExpired, t0)
	if err := f.Reference(c, at(t0+days(1))); !errors.Is(err, ErrDateBehind) {
		t.Fatalf("%v", err)
	}
	wantState(t, f, c, FreshnessExpired, t0)

	// after a reboot the floor is the latest Date ever read: a Date behind it is no reference, what waits goes on
	// waiting, and a Date that can be taken settles it
	c, f = device()
	mustReference(t, f, c, at(t0+days(5)))
	c.reboot("boot_id:b", time.Minute)
	if err := f.Offer(c, stamp(manifestOne, t0+days(5))); err != nil {
		t.Fatal(err)
	}
	if err := f.Reference(c, at(t0)); !errors.Is(err, ErrDateBehind) || f.Behind != 1 || f.Latest != t0+days(5) {
		t.Fatalf("after a reboot, a Date behind the latest read: %v, counted %d, the latest %d", err, f.Behind, f.Latest)
	}
	if _, ok := f.now(c); ok || len(f.Pending) != 1 {
		t.Fatalf("a reference made of a Date behind: %+v, %d wait", f.Ref, len(f.Pending))
	}
	if got := f.Status(c); got != (StatusFreshness{State: FreshnessUnconfirmed}) {
		t.Fatalf("%+v", got)
	}
	c.pass(time.Hour)
	mustReference(t, f, c, at(t0+days(5)+3600))
	wantState(t, f, c, FreshnessConfirmed, t0+days(5))
	if f.Latest != t0+days(5)+3600 || f.Ref.Boot != "boot_id:b" {
		t.Fatalf("%+v, the latest %d", f.Ref, f.Latest)
	}

	// after a reboot, a Date a little behind the latest read (two servers' clocks): the reference is made, at the
	// latest Date, not below it
	c, f = device()
	mustReference(t, f, c, at(t0))
	c.reboot("boot_id:b", time.Minute)
	mustReference(t, f, c, at(t0-60))
	if f.Ref.Date != t0 || f.Ref.Boot != "boot_id:b" || f.Latest != t0 || f.Behind != 0 {
		t.Fatalf("%+v, the latest %d, counted %d", f.Ref, f.Latest, f.Behind)
	}

	// the floor outlives the reference (lost, or of a state written before a reboot), another manifest, and a
	// device with no boot clock
	c, f = device()
	mustReference(t, f, c, at(t0+days(5)))
	f.Ref = nil
	f.Install(manifestTwo)
	if err := f.Reference(c, at(t0)); !errors.Is(err, ErrDateBehind) || f.Ref != nil || f.Latest != t0+days(5) {
		t.Fatalf("with the reference lost: %v, %+v, the latest %d", err, f.Ref, f.Latest)
	}
	c.noBoot = true
	if err := f.Reference(c, at(t0)); !errors.Is(err, ErrDateBehind) || f.Latest != t0+days(5) || f.Behind != 2 {
		t.Fatalf("with no boot clock: %v, the latest %d", err, f.Latest)
	}
	mustReference(t, f, c, at(t0+days(6)))
	if f.Latest != t0+days(6) || f.Ref != nil {
		t.Fatalf("with no boot clock, a later Date: the latest %d, %+v", f.Latest, f.Ref)
	}
}

// the state is the store's to keep: written and read back mid-way, it goes on as it would have
func TestFreshnessKept(t *testing.T) {
	c, f := device()
	mustReference(t, f, c, at(t0))
	if err := f.Offer(c, stamp(manifestOne, t0-days(1))); err != nil {
		t.Fatal(err)
	}
	c.reboot("boot_id:b", time.Minute)
	if err := f.Offer(c, stamp(manifestOne, t0)); err != nil {
		t.Fatal(err)
	}
	written, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"version":41,"sha256":"` + manifestOne.SHA256 + `","confirmed":{"signed":1767139200,"expires":1768348800},` +
		`"pending":[{"signed":1767225600,"expires":1768435200,"boot":"boot_id:b","elapsed":60000000000}],` +
		`"reference":{"date":1767225600,"boot":"boot_id:a","elapsed":3600000000000},"latest_date":1767225600}`
	if string(written) != want {
		t.Fatalf("written as\n%s\nwant\n%s", written, want)
	}
	read := &Freshness{}
	if err := json.Unmarshal(written, read); err != nil {
		t.Fatal(err)
	}
	c.pass(time.Hour)
	for _, state := range []*Freshness{f, read} {
		wantState(t, state, c, FreshnessConfirmed, t0-days(1))
		mustReference(t, state, c, at(t0+3600))
		wantState(t, state, c, FreshnessConfirmed, t0)
	}
	// the zero state reads as unconfirmed and writes little
	empty, _ := json.Marshal(&Freshness{})
	if string(empty) != `{"version":0,"sha256":""}` {
		t.Errorf("%s", empty)
	}
	wantState(t, &Freshness{}, c, FreshnessUnconfirmed, 0)
}

func TestFreshnessReference(t *testing.T) {
	c, f := device()
	// no Date: nothing changes
	if err := f.Reference(c, time.Time{}); err != nil || f.Ref != nil || f.Latest != 0 {
		t.Fatalf("a reference of no Date: %+v", f.Ref)
	}
	mustReference(t, f, c, at(t0))
	c.pass(day)
	// a newer Date replaces the older, with the clock's reading at it
	mustReference(t, f, c, at(t0+days(1)+5))
	if f.Ref.Date != t0+days(1)+5 || f.Ref.Elapsed != day+time.Hour || f.Ref.Boot != "boot_id:a" {
		t.Fatalf("%+v", f.Ref)
	}
	if now, ok := f.now(c); !ok || now != t0+days(1)+5 {
		t.Fatalf("%d %v", now, ok)
	}
	c.pass(90 * time.Second)
	if now, ok := f.now(c); !ok || now != t0+days(1)+95 {
		t.Fatalf("%d %v", now, ok)
	}
}

// a device with no boot clock: nothing waits, nothing is confirmed, and nothing breaks
func TestFreshnessNoBootClock(t *testing.T) {
	c, f := device()
	c.noBoot = true
	if err := f.Offer(c, stamp(manifestOne, t0)); err != nil {
		t.Fatal(err)
	}
	mustReference(t, f, c, at(t0))
	if err := f.Offer(c, stamp(manifestOne, t0)); err != nil {
		t.Fatal(err)
	}
	wantState(t, f, c, FreshnessUnconfirmed, 0)
	// the Date is kept as the latest read; there is no clock to make a reference of it
	if len(f.Pending) != 0 || f.Confirmed != nil || f.Ref != nil || f.Latest != t0 {
		t.Fatalf("%+v %+v", f, f.Ref)
	}
	if _, ok := f.now(c); ok {
		t.Fatal("a reference time with no boot clock")
	}
}

func TestFreshnessWantsCheck(t *testing.T) {
	c, f := device()
	if f.WantsCheck(c) {
		t.Error("nothing known, and a check wanted at once")
	}
	// a signature that waits, 2 days ahead of the device's clock and a second more
	if err := f.Offer(c, stamp(manifestOne, t0+days(2))); err != nil {
		t.Fatal(err)
	}
	if f.WantsCheck(c) {
		t.Error("2 days ahead of the device's clock")
	}
	if err := f.Offer(c, stamp(manifestOne, t0+days(2)+1)); err != nil {
		t.Fatal(err)
	}
	if !f.WantsCheck(c) {
		t.Error("more than 2 days ahead of the device's clock, and no check wanted")
	}
	// a confirmed signature, to the second of its term by the device's clock
	c, f = device()
	mustReference(t, f, c, at(t0))
	if err := f.Offer(c, stamp(manifestOne, t0)); err != nil {
		t.Fatal(err)
	}
	c.wall = at(t0 + days(14) - 1)
	if f.WantsCheck(c) {
		t.Error("a second before its term")
	}
	c.wall = at(t0 + days(14))
	if !f.WantsCheck(c) {
		t.Error("at its term by the device's clock, and no check wanted")
	}
	// the hint changes nothing: by the reference time it is fresh
	wantState(t, f, c, FreshnessConfirmed, t0)
}
