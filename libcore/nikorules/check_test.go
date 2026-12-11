package nikorules

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// ghTime is the store's time in a test: the Dates it was given, and the present it says
type ghTime struct {
	dates   []time.Time
	present time.Time
	answer  error
}

func (t *ghTime) Reference(date time.Time) error {
	t.dates = append(t.dates, date)
	return t.answer
}

func (t *ghTime) Present() time.Time { return t.present }

// the present of the tests' checks: 2026-01-01 00:00:10, github.com's Date
var ghNow = time.Date(2026, 1, 1, 0, 0, 10, 0, time.UTC)

func runCheck(f *fakeGitHub, l ghLists, acc Accepted, state CheckState, now time.Time) (CheckResult, *ghTime) {
	clock := &ghTime{present: now}
	result := RunCheck(context.Background(), f.reader(), CheckInput{Trust: l.trust, Accepted: acc, State: state}, clock)
	return result, clock
}

func mustComplete(t *testing.T, result CheckResult) {
	t.Helper()
	if result.Err != nil || result.State.Last != CheckOK || result.State.Error != "" {
		t.Fatalf("the check did not complete: %v (%+v)", result.Err, result.State)
	}
}

// manifestsFetched is the versions whose manifest.json the check read, in order
func manifestsFetched(f *fakeGitHub, upTo uint64) []uint64 {
	var out []uint64
	for _, path := range f.fetched() {
		for v := uint64(1); v <= upTo; v++ {
			if path == commitOf(fmt.Sprintf("m1.%d", v))+"/manifest.json" {
				out = append(out, v)
			}
		}
	}
	return out
}

func alarmCodes(alarms []Alarm) []string {
	var out []string
	for _, a := range alarms {
		code := a.Code
		if a.Node != "" {
			code += ":" + a.Node
		}
		out = append(out, code)
	}
	return out
}

func TestCheckCompletes(t *testing.T) {
	for _, v2 := range []bool{true, false} {
		t.Run(fmt.Sprintf("protocol 2 %v", v2), func(t *testing.T) {
			f, l, all := published(t, 3)
			f.v2 = v2
			acc := Accepted{Version: 2, SHA256: all[1].SHA256}
			result, clock := runCheck(f, l, acc, CheckState{}, ghNow)
			mustComplete(t, result)
			state := result.State
			if state.LastOK != ghNow.Unix() || state.LastTry != ghNow.Unix() || state.First != ghNow.Unix() || state.Failures != 0 {
				t.Errorf("state %+v", state)
			}
			want := CheckFound{Named: 3, NamedSHA256: all[2].SHA256, Newest: 3, NewestSince: ghNow.Unix()}
			if fmt.Sprint(state.Found) != fmt.Sprint(want) {
				t.Errorf("found %+v, want %+v", state.Found, want)
			}
			if result.Install == nil || result.Install.Tag != "m1.3" || result.Install.Commit != commitOf("m1.3") ||
				result.Install.Manifest.SHA256 != all[2].SHA256 || len(result.Install.Sigs) != 1 {
				t.Errorf("install %+v", result.Install)
			}
			ts := result.Timestamp
			if ts == nil || ts.Timestamp.Version != 3 || ts.Timestamp.Signed != someSigned || ts.Version != result.Install {
				t.Errorf("timestamp %+v", ts)
			}
			// the Date of github.com's info/refs only, not of ls-refs, not of raw.githubusercontent.com
			if len(clock.dates) != 1 || !clock.dates[0].Equal(ghNow) || !result.Date.Equal(ghNow) {
				t.Errorf("the Dates taken: %v", clock.dates)
			}
			// the manifests of the tags above the accepted version, the named one among them; none below
			if got := manifestsFetched(f, 3); !slices.Equal(got, []uint64{3}) {
				t.Errorf("manifests read: %v", got)
			}
			if alarms := CheckAlarms(state, acc, map[string]uint64{"node": 3}, StatusFreshness{}, ghNow.Add(30*24*time.Hour)); len(alarms) != 1 || alarms[0].Code != AlarmCouldNotVerify {
				// a month later, with no check since: only could-not-verify
				t.Errorf("alarms %+v", alarms)
			}
			if alarms := CheckAlarms(state, acc, map[string]uint64{"node": 3}, StatusFreshness{}, ghNow); alarms == nil || len(alarms) != 0 {
				t.Errorf("alarms %#v", alarms)
			}
			// with the version accepted, nothing to install
			result, _ = runCheck(f, l, Accepted{Version: 3, SHA256: all[2].SHA256}, state, ghNow)
			mustComplete(t, result)
			if result.Install != nil {
				t.Errorf("install %+v", result.Install)
			}
		})
	}
}

// "Per check, fetch the manifests of at most the 4 highest tags above your accepted version, and always the
// manifest of the version the timestamp names" (FORMAT.md §1)
func TestCheckFourHighest(t *testing.T) {
	f, l, all := published(t, 10)
	acc := Accepted{Version: 2, SHA256: all[1].SHA256}
	result, _ := runCheck(f, l, acc, CheckState{}, ghNow)
	mustComplete(t, result)
	if got := manifestsFetched(f, 20); !slices.Equal(got, []uint64{10, 9, 8, 7}) {
		t.Errorf("the timestamp names the highest: read %v", got)
	}

	f, l, all = published(t, 10)
	f.timestamp(l, all[2], someSigned)
	result, _ = runCheck(f, l, acc, CheckState{}, ghNow)
	mustComplete(t, result)
	if got := manifestsFetched(f, 20); !slices.Equal(got, []uint64{3, 10, 9, 8, 7}) {
		t.Errorf("the timestamp names 3: read %v", got)
	}
	if result.State.Found.Newest != 10 || result.Install.Manifest.Version != 10 || result.Timestamp.Timestamp.Version != 3 {
		t.Errorf("found %+v", result.State.Found)
	}

	// four false tags above the real version: read, false, an alarm; the real one is the named one, and found
	f, l, _ = published(t, 10)
	for v := uint64(11); v <= 14; v++ {
		f.setRef(fmt.Sprintf("refs/tags/m1.%d", v), commitOf(fmt.Sprintf("m1.%d", v)), "")
	}
	result, _ = runCheck(f, l, acc, CheckState{}, ghNow)
	mustComplete(t, result)
	if got := manifestsFetched(f, 20); !slices.Equal(got, []uint64{10, 14, 13, 12, 11}) {
		t.Errorf("four false tags: read %v", got)
	}
	found := result.State.Found
	if found.Newest != 10 || len(found.False) != 4 || found.False[0].Name != "m1.14" || !strings.Contains(found.False[0].Why, "no manifest.json") {
		t.Errorf("found %+v", found)
	}
	if codes := alarmCodes(CheckAlarms(result.State, acc, nil, StatusFreshness{}, ghNow)); !slices.Equal(codes, []string{AlarmListsCI}) {
		t.Errorf("alarms %v", codes)
	}
}

// Tags of other epochs, branches of a tag's name and names that are not canonical
func TestCheckTagsOfOtherEpochsAndJunkNames(t *testing.T) {
	f, l, all := published(t, 3)
	ignored := map[string]string{"refs/tags/m2.99": "m2.99", "refs/tags/m10.5": "m10.5", "refs/tags/m01.7": "m01.7",
		"refs/heads/m1.99": "branch", "refs/tags/m1": "m1", "refs/tags/n1.5": "n1.5"}
	for name, commit := range ignored {
		f.setRef(name, commitOf(commit), "")
	}
	f.setRef("refs/tags/m1.08", commitOf("m1.3"), "")
	f.setRef("refs/tags/m1.x", commitOf("m1.3"), "")
	f.setRef("refs/tags/m1.9007199254740993", commitOf("m1.3"), "")
	f.setRef("refs/tags/m1.0", commitOf("m1.3"), "")
	f.setRef("refs/tags/m1.9007199254740992", commitOf("2^53"), "")
	acc := Accepted{Version: 2, SHA256: all[1].SHA256}
	result, _ := runCheck(f, l, acc, CheckState{}, ghNow)
	mustComplete(t, result)
	for _, path := range f.fetched() {
		for _, commit := range ignored {
			if strings.HasPrefix(path, commitOf(commit)) {
				t.Errorf("read %s", path)
			}
		}
	}
	var names []string
	for _, falseTag := range result.State.Found.False {
		names = append(names, falseTag.Name)
	}
	// no number first, then the highest; m1.0 does not count above version 2
	want := []string{"m1.9007199254740993", "m1.x", "m1.9007199254740992", "m1.08"}
	if !slices.Equal(names, want) {
		t.Errorf("false tags %q, want %q", names, want)
	}
	if result.State.Found.Newest != 3 {
		t.Errorf("found %+v", result.State.Found)
	}
	ci := func(acc Accepted) string {
		for _, a := range CheckAlarms(result.State, acc, nil, StatusFreshness{}, ghNow) {
			if a.Code == AlarmListsCI {
				return a.Detail
			}
		}
		return ""
	}
	if detail := ci(acc); !strings.Contains(detail, `"m1.08"`) || !strings.Contains(detail, `"m1.x"`) {
		t.Errorf("lists-ci: %q", detail)
	}
	// "A false tag stops counting once a real version above its number is accepted"; one with no number does not
	if detail := ci(Accepted{Version: 8}); strings.Contains(detail, `"m1.08"`) || !strings.Contains(detail, `"m1.x"`) {
		t.Errorf("lists-ci with 8 accepted: %q", detail)
	}
}

func TestCheckTimestampRefused(t *testing.T) {
	stranger := newSigner(t, 0x33)
	cases := []struct {
		name  string
		setUp func(f *fakeGitHub, l ghLists, all []*Manifest)
		want  error
	}{
		{"of another epoch", func(f *fakeGitHub, l ghLists, all []*Manifest) {
			raw := fmt.Sprintf(`{"epoch":2,"expires":%d,"manifest":{"sha256":"%s","version":2},"signed":%d,"v":1}`,
				someSigned+fortnight, all[1].SHA256, someSigned)
			f.timestampRaw(l, []byte(raw), timestampComment(2, 2, someSigned))
		}, ErrEpoch},
		{"signed by a key the manifest does not name", func(f *fakeGitHub, l ghLists, all []*Manifest) {
			raw := ownTimestamp(all[1], someSigned)
			commit := commitOf("stranger's timestamp")
			f.put(commit, "timestamp.json", raw)
			f.put(commit, "timestamp.json.minisig", []byte(stranger.sign("ED", raw, timestampComment(1, 2, someSigned))))
			f.setRef("refs/heads/timestamp-e1", commit, "")
		}, ErrSignature},
		{"naming a version with no tag", func(f *fakeGitHub, l ghLists, all []*Manifest) {
			f.timestamp(l, &Manifest{Epoch: 1, Version: 7, SHA256: all[1].SHA256}, someSigned)
		}, ErrGitHubNotFound},
		{"naming a version whose manifest no lists key signed", func(f *fakeGitHub, l ghLists, all []*Manifest) {
			f.timestamp(l, f.release(l, 3, &stranger), someSigned)
		}, ErrSignature},
		{"naming another manifest of its version", func(f *fakeGitHub, l ghLists, all []*Manifest) {
			f.timestamp(l, &Manifest{Epoch: 1, Version: 2, SHA256: all[0].SHA256}, someSigned)
		}, ErrTimestampManifest},
		{"with no timestamp branch", func(f *fakeGitHub, l ghLists, all []*Manifest) {
			f.refs = slices.DeleteFunc(f.refs, func(r ghRef) bool { return r.name == "refs/heads/timestamp-e1" })
		}, ErrGitHubNotFound},
		{"with no signature", func(f *fakeGitHub, l ghLists, all []*Manifest) {
			delete(f.files, f.refs[len(f.refs)-1].oid+"/timestamp.json.minisig")
		}, ErrGitHubNotFound},
		{"garbled", func(f *fakeGitHub, l ghLists, all []*Manifest) {
			f.timestampRaw(l, []byte(`{"v":1,`), "x")
		}, ErrFormat},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, l, all := published(t, 2)
			c.setUp(f, l, all)
			before := CheckState{Found: CheckFound{Named: 1, Newest: 1, NewestSince: 5}, LastOK: 5, First: 5}
			result, _ := runCheck(f, l, Accepted{Version: 1, SHA256: all[0].SHA256}, before, ghNow)
			if !errors.Is(result.Err, c.want) {
				t.Fatalf("%v, want %v", result.Err, c.want)
			}
			// a check that did not complete: one failure, and what the last completed one found stays
			state := result.State
			if state.Last != CheckFailed || state.Failures != 1 || state.LastOK != 5 || state.LastTry != ghNow.Unix() ||
				state.Found.NewestSince != 5 || state.Error == "" || result.Install != nil || result.Timestamp != nil {
				t.Errorf("state %+v", state)
			}
		})
	}
}

// A tag whose manifest no lists key signed, or whose manifest is another version's, is false; it hides nothing
func TestCheckFalseTagsAboveTheTimestamp(t *testing.T) {
	f, l, all := published(t, 4)
	stranger := newSigner(t, 0x33)
	f.release(l, 5, &stranger)
	f.setRef("refs/tags/m1.6", commitOf("m1.4"), "")
	f.put(commitOf("m1.7"), "manifest.json", make([]byte, MaxManifestSize+1))
	f.setRef("refs/tags/m1.7", commitOf("m1.7"), "")
	acc := Accepted{Version: 3, SHA256: all[2].SHA256}
	result, _ := runCheck(f, l, acc, CheckState{}, ghNow)
	mustComplete(t, result)
	found := result.State.Found
	if found.Named != 4 || found.Newest != 4 || result.Install.Manifest.Version != 4 || len(found.False) != 3 {
		t.Fatalf("found %+v", found)
	}
	why := map[string]string{}
	for _, falseTag := range found.False {
		why[falseTag.Name] = falseTag.Why
	}
	if !strings.Contains(why["m1.5"], "no trusted signature") || !strings.Contains(why["m1.6"], "its manifest is m1.4") ||
		!strings.Contains(why["m1.7"], "over the size limit") {
		t.Errorf("why: %q", why)
	}
	if codes := alarmCodes(CheckAlarms(result.State, acc, nil, StatusFreshness{}, ghNow)); !slices.Equal(codes, []string{AlarmListsCI}) {
		t.Errorf("alarms %v", codes)
	}
	// once the client accepts a real version above them, they stop counting
	if alarms := CheckAlarms(result.State, Accepted{Version: 7}, nil, StatusFreshness{}, ghNow); len(alarms) != 0 {
		t.Errorf("alarms %+v", alarms)
	}
}

// "если выпуск новее, чем называет timestamp.json, — тревога о CI списков"; the newer version is installed
func TestCheckReleaseAboveTheTimestamp(t *testing.T) {
	f, l, all := published(t, 5)
	f.timestamp(l, all[3], someSigned)
	acc := Accepted{Version: 3, SHA256: all[2].SHA256}
	result, _ := runCheck(f, l, acc, CheckState{}, ghNow)
	mustComplete(t, result)
	if result.Install.Manifest.Version != 5 || result.Timestamp.Timestamp.Version != 4 {
		t.Errorf("install %d, timestamp %d", result.Install.Manifest.Version, result.Timestamp.Timestamp.Version)
	}
	alarms := CheckAlarms(result.State, acc, nil, StatusFreshness{}, ghNow)
	if len(alarms) != 1 || alarms[0].Code != AlarmListsCI || !strings.Contains(alarms[0].Detail, "version 5 is on GitHub, timestamp.json names 4") {
		t.Errorf("alarms %+v", alarms)
	}
	// not latched: the next completed check, with the timestamp caught up, says nothing
	f.timestamp(l, all[4], someSigned+86400)
	result, _ = runCheck(f, l, Accepted{Version: 5, SHA256: all[4].SHA256}, result.State, ghNow.Add(CheckInterval))
	mustComplete(t, result)
	if alarms := CheckAlarms(result.State, acc, nil, StatusFreshness{}, ghNow.Add(CheckInterval)); len(alarms) != 0 {
		t.Errorf("alarms %+v", alarms)
	}
}

func TestCheckNodeServesOldLists(t *testing.T) {
	f, l, all := published(t, 5)
	acc := Accepted{Version: 5, SHA256: all[4].SHA256}
	result, _ := runCheck(f, l, acc, CheckState{}, ghNow)
	mustComplete(t, result)
	nodes := map[string]uint64{"b": 5, "a": 4, "c": 0, "d": 2}
	if alarms := CheckAlarms(result.State, acc, nodes, StatusFreshness{}, ghNow.Add(NodeLag-time.Second)); len(alarms) != 0 {
		t.Errorf("within the node's lag: %+v", alarms)
	}
	alarms := CheckAlarms(result.State, acc, nodes, StatusFreshness{}, ghNow.Add(NodeLag))
	if codes := alarmCodes(alarms); !slices.Equal(codes, []string{AlarmNodeServesOldLists + ":a", AlarmNodeServesOldLists + ":d"}) {
		t.Errorf("alarms %v", codes)
	}
	if !strings.Contains(alarms[0].Detail, "serves version 4, GitHub has 5") {
		t.Errorf("detail %q", alarms[0].Detail)
	}
	// the node catches up: the alarm goes with no new check
	nodes["a"], nodes["d"] = 5, 5
	if alarms := CheckAlarms(result.State, acc, nodes, StatusFreshness{}, ghNow.Add(NodeLag)); len(alarms) != 0 {
		t.Errorf("caught up: %+v", alarms)
	}
	// the same newest a week later keeps the time it was first found; a newer one starts it again
	week := ghNow.Add(CheckInterval)
	result, _ = runCheck(f, l, acc, result.State, week)
	mustComplete(t, result)
	if result.State.Found.NewestSince != ghNow.Unix() {
		t.Errorf("newest since %d", result.State.Found.NewestSince)
	}
	six := f.release(l, 6, nil)
	f.timestamp(l, six, someSigned+86400)
	result, _ = runCheck(f, l, acc, result.State, week.Add(CheckInterval))
	mustComplete(t, result)
	if result.State.Found.NewestSince != week.Add(CheckInterval).Unix() || result.State.Found.Newest != 6 {
		t.Errorf("found %+v", result.State.Found)
	}
}

// GitHub's limits: "повтор на следующий день … пока их не три дня подряд (тогда это неудача)", the 14 days stay
func TestCheckLimited(t *testing.T) {
	f, l, all := published(t, 3)
	acc := Accepted{Version: 3, SHA256: all[2].SHA256}
	f.git = func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Retry-After", "3600")
		http.Error(w, "rate limited", http.StatusTooManyRequests)
		return true
	}
	result, clock := runCheck(f, l, acc, CheckState{}, ghNow)
	if !errors.Is(result.Err, ErrGitHubLimited) || result.State.Last != CheckLimited || result.State.Failures != 0 ||
		result.State.Limited != 1 {
		t.Errorf("a 429 of github.com: %v, %+v", result.Err, result.State)
	}
	// the Date of an answer that is not the list is not a reference
	if len(clock.dates) != 0 {
		t.Errorf("Dates taken: %v", clock.dates)
	}
	f.git = nil
	f.raw = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasSuffix(r.URL.Path, "/manifest.json") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return true
		}
		return false
	}
	result, _ = runCheck(f, l, acc, result.State, ghNow.Add(CheckRetry))
	if !errors.Is(result.Err, ErrGitHubLimited) || result.State.Limited != 2 || result.State.Failures != 0 {
		t.Errorf("a 403 of raw: %v, %+v", result.Err, result.State)
	}

	// the state, day by day
	limited := fmt.Errorf("x: %w", &GitHubError{Host: gitHost, Status: 429})
	failed := errors.New("the network")
	run := func(start CheckState, steps ...any) CheckState {
		s := start
		at := ghNow.Unix()
		for _, step := range steps {
			switch step := step.(type) {
			case time.Duration:
				at += int64(step / time.Second)
			case error:
				s = s.after(step, CheckFound{}, at)
			case nil:
				s = s.after(nil, CheckFound{Named: 1, Newest: 1}, at)
			}
		}
		return s
	}
	d := CheckRetry
	cases := []struct {
		name     string
		steps    []any
		failures int
		last     string
	}{
		{"three days in a row are one failure", []any{limited, d, limited, d, limited}, 1, CheckFailed},
		{"six are two", []any{limited, d, limited, d, limited, d, limited, d, limited, d, limited}, 2, CheckFailed},
		{"a check in between starts them again", []any{limited, d, limited, d, nil, d, limited}, 0, CheckLimited},
		{"two in one day are one day", []any{limited, time.Hour, limited, d, limited}, 0, CheckLimited},
		{"they are not a failure between two", []any{failed, d, limited, d, failed}, 2, CheckFailed},
		{"a failure ends their run", []any{limited, d, limited, d, failed, d, limited}, 1, CheckLimited},
	}
	for _, c := range cases {
		s := run(CheckState{}, c.steps...)
		if s.Failures != c.failures || s.Last != c.last {
			t.Errorf("%s: %+v", c.name, s)
		}
		alarmed := slices.Contains(alarmCodes(CheckAlarms(s, Accepted{}, nil, StatusFreshness{}, time.Unix(s.LastTry, 0))), AlarmCouldNotVerify)
		if alarmed != (c.failures >= 2) {
			t.Errorf("%s: could-not-verify %v", c.name, alarmed)
		}
	}
	// "14 дней без удачной" whatever GitHub's limits say: from the last check that completed, or the first try
	s := run(CheckState{}, nil, d, limited, d, limited, 4*d, limited, d, limited)
	for _, c := range []struct {
		after time.Duration
		alarm bool
	}{{CheckUnverified - time.Second, false}, {CheckUnverified, true}} {
		got := slices.Contains(alarmCodes(CheckAlarms(s, Accepted{}, nil, StatusFreshness{}, ghNow.Add(c.after))), AlarmCouldNotVerify)
		if got != c.alarm {
			t.Errorf("%v after the last check: %v (%+v)", c.after, got, s)
		}
	}
	never := run(CheckState{}, limited)
	if !slices.Contains(alarmCodes(CheckAlarms(never, Accepted{}, nil, StatusFreshness{}, ghNow.Add(CheckUnverified))), AlarmCouldNotVerify) {
		t.Errorf("14 days from the first try with none completed: %+v", never)
	}
}

// what github.com says the time is decides; an answer without it does not complete a check
func TestCheckDate(t *testing.T) {
	for _, c := range []struct {
		name, date string
		ok         bool
	}{
		{"absent", "", false},
		{"garbled", "yesterday", false},
		{"in another format", "Thursday, 01-Jan-26 00:00:10 GMT", false},
		{"with a zone", "Thu, 01 Jan 2026 03:00:10 +0300", false},
		{"before 1970", "Wed, 31 Dec 1969 23:59:59 GMT", false},
		{"far ahead", "Fri, 31 Dec 9999 23:59:59 GMT", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, l, all := published(t, 3)
			f.date = c.date
			result, clock := runCheck(f, l, Accepted{Version: 3, SHA256: all[2].SHA256}, CheckState{}, ghNow)
			if !c.ok {
				if !errors.Is(result.Err, ErrGitHubAnswer) || result.State.Last != CheckFailed || len(clock.dates) != 0 {
					t.Errorf("%v, %+v, Dates %v", result.Err, result.State, clock.dates)
				}
				return
			}
			mustComplete(t, result)
			// passed on as it came: what freshness makes of it is freshness's
			if len(clock.dates) != 1 || clock.dates[0].Year() != 9999 {
				t.Errorf("Dates %v", clock.dates)
			}
		})
	}
	// two Dates are none
	f, l, _ := published(t, 3)
	f.git = func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		w.Header()["Date"] = []string{gitDate, gitDate}
		fmt.Fprint(w, f.advertisement())
		return true
	}
	if result, _ := runCheck(f, l, Accepted{}, CheckState{}, ghNow); !errors.Is(result.Err, ErrGitHubAnswer) {
		t.Errorf("two Dates: %v", result.Err)
	}
	// a Date the freshness does not take is reported, and the check completes
	f.git = nil
	clock := &ghTime{present: ghNow, answer: ErrDateBehind}
	result := RunCheck(context.Background(), f.reader(), CheckInput{Trust: l.trust}, clock)
	mustComplete(t, result)
	if !errors.Is(result.DateErr, ErrDateBehind) {
		t.Errorf("DateErr %v", result.DateErr)
	}
}

// a manifest of a tag the check reads that comes cut short is the network's doing, not a false tag
func TestCheckCutShort(t *testing.T) {
	f, l, all := published(t, 5)
	f.timestamp(l, all[3], someSigned)
	f.raw = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path == "/"+GitHubRepository+"/"+commitOf("m1.5")+"/manifest.json" {
			w.Header().Set("Content-Length", "1000")
			w.Write([]byte(`{"epoch":1,`))
			return true
		}
		return false
	}
	result, _ := runCheck(f, l, Accepted{Version: 3, SHA256: all[2].SHA256}, CheckState{}, ghNow)
	if result.Err == nil || result.State.Last != CheckFailed || len(result.State.Found.False) != 0 {
		t.Errorf("%v, %+v", result.Err, result.State)
	}
	// so is a 5xx
	f.raw = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.Contains(r.URL.Path, commitOf("m1.5")) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return true
		}
		return false
	}
	result, _ = runCheck(f, l, Accepted{Version: 3, SHA256: all[2].SHA256}, CheckState{}, ghNow)
	if !errors.Is(result.Err, ErrGitHubUnavailable) || result.State.Last != CheckFailed {
		t.Errorf("%v, %+v", result.Err, result.State)
	}
}

// a check through a fake whose certificate is of no root built in fails, as any other
func TestCheckUntrustedCertificate(t *testing.T) {
	f, l, _ := published(t, 1)
	g := NewGitHub(f.dial)
	defer g.CloseIdleConnections()
	result := RunCheck(context.Background(), g, CheckInput{Trust: l.trust}, &ghTime{present: ghNow})
	if !errors.Is(result.Err, ErrGitHubCertificate) || result.State.Last != CheckFailed || result.State.Failures != 1 {
		t.Errorf("%v, %+v", result.Err, result.State)
	}
}

// "у одной версии не может быть двух манифестов": GitHub's manifest of the accepted version is another
func TestCheckManifestRefused(t *testing.T) {
	f, l, all := published(t, 3)
	other := Accepted{Version: 3, SHA256: all[0].SHA256}
	result, _ := runCheck(f, l, other, CheckState{}, ghNow)
	mustComplete(t, result)
	if codes := alarmCodes(CheckAlarms(result.State, other, nil, StatusFreshness{}, ghNow)); !slices.Equal(codes, []string{AlarmManifestRefused}) {
		t.Errorf("alarms %v", codes)
	}
	for _, acc := range []Accepted{{Version: 3, SHA256: all[2].SHA256}, {Version: 3}, {Version: 4, SHA256: all[0].SHA256}} {
		if alarms := CheckAlarms(result.State, acc, nil, StatusFreshness{}, ghNow); len(alarms) != 0 {
			t.Errorf("%+v: %+v", acc, alarms)
		}
	}
}

func TestCheckAlarmsExpired(t *testing.T) {
	for _, c := range []struct {
		fresh StatusFreshness
		alarm bool
	}{
		{StatusFreshness{State: FreshnessExpired, Expires: 7, Reference: true}, true},
		// with no reference in this boot the device's clock said it: a hint, "Решает Date"
		{StatusFreshness{State: FreshnessExpired, Expires: 7}, false},
		{StatusFreshness{State: FreshnessConfirmed, Reference: true}, false},
		{StatusFreshness{State: FreshnessUnconfirmed, Reference: true}, false},
	} {
		alarms := CheckAlarms(CheckState{}, Accepted{}, nil, c.fresh, ghNow)
		if got := slices.Contains(alarmCodes(alarms), AlarmExpired); got != c.alarm {
			t.Errorf("%+v: %v", c.fresh, alarms)
		}
	}
}

func TestCheckDue(t *testing.T) {
	at := ghNow.Unix()
	for _, c := range []struct {
		name  string
		state CheckState
		after time.Duration
		due   bool
	}{
		{"never tried", CheckState{}, 0, true},
		{"a day after a check", CheckState{LastTry: at, Last: CheckOK}, CheckRetry, false},
		{"a week after a check", CheckState{LastTry: at, Last: CheckOK}, CheckInterval, true},
		{"a second short of a week", CheckState{LastTry: at, Last: CheckOK}, CheckInterval - time.Second, false},
		{"a day after a failure", CheckState{LastTry: at, Last: CheckFailed}, CheckRetry, true},
		{"an hour after a failure", CheckState{LastTry: at, Last: CheckFailed}, time.Hour, false},
		{"a day after GitHub's limits", CheckState{LastTry: at, Last: CheckLimited}, CheckRetry, true},
		{"the time went back", CheckState{LastTry: at, Last: CheckOK}, -2 * time.Hour, true},
		{"a minute back", CheckState{LastTry: at, Last: CheckOK}, -time.Minute, false},
	} {
		if got := c.state.Due(ghNow.Add(c.after)); got != c.due {
			t.Errorf("%s: due %v", c.name, got)
		}
	}
}

// the state as the store keeps it, and its part of the status
func TestCheckStateKept(t *testing.T) {
	state := CheckState{LastOK: 1, LastTry: 2, Failures: 3, First: 1, Last: CheckFailed, Error: "x",
		Found: CheckFound{Named: 4, Newest: 5, False: []FalseTag{{Name: "m1.x", Why: "y"}}}}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"last_ok":1`, `"last_try":2`, `"failures":3`, `"named":4`, `"newest":5`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("%s has no %s", raw, key)
		}
	}
	var back CheckState
	if err := json.Unmarshal(raw, &back); err != nil || fmt.Sprint(back) != fmt.Sprint(state) {
		t.Errorf("read back %+v, %v", back, err)
	}
	if state.Status() != (StatusCheck{LastOK: 1, LastTry: 2, Failures: 3}) {
		t.Errorf("%+v", state.Status())
	}
}

// FreshnessTime is the store's freshness: the Date goes to it, and the present is its reference time
func TestFreshnessTime(t *testing.T) {
	c := &fakeClock{wall: at(t0), boot: "boot_id:a", elapsed: time.Hour}
	f := &Freshness{}
	clock := FreshnessTime(f, c)
	if got := clock.Present().Unix(); got != t0 {
		t.Errorf("no Date, no reference: the device's clock, %d", got)
	}
	f.Latest = t0 + days(3)
	if got := clock.Present().Unix(); got != t0+days(3) {
		t.Errorf("the latest Date ahead of the device's clock: %d", got)
	}
	if err := clock.Reference(at(t0 + days(4))); err != nil {
		t.Fatal(err)
	}
	c.pass(time.Hour)
	c.wall = at(0)
	if got := clock.Present().Unix(); got != t0+days(4)+3600 {
		t.Errorf("the reference time: %d", got)
	}
	// through a check: the Date of github.com reaches the freshness, the state's times are its reference time
	fake, l, _ := published(t, 1)
	freshness := &Freshness{}
	device := &fakeClock{wall: at(0), boot: "boot_id:b", elapsed: time.Hour}
	result := RunCheck(context.Background(), fake.reader(), CheckInput{Trust: l.trust}, FreshnessTime(freshness, device))
	mustComplete(t, result)
	if freshness.Ref == nil || freshness.Ref.Date != ghNow.Unix() || result.State.LastOK != ghNow.Unix() {
		t.Errorf("reference %+v, state %+v", freshness.Ref, result.State)
	}
}
