package nikoservice

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"

	"libcore/nikoconf"
	"libcore/nikoresolvers"
	"libcore/resolverlists"

	"github.com/sagernet/sing-box/log"
)

// The signed resolver lists of arngory/niko-resolvers (libcore/resolverlists) for the DNS tunnels of a computer: the
// build's snapshot and the release the daily check installs, in the daemon's own directory, <its working directory>/
// resolver-lists, beside boxdd's owner.json and not in a user's: the lists are public data the same for every user, and
// nothing in them is a user's. Behind the computer's own resolvers (nikoconf.Input.Resolvers), masterdns and slipstream
// take the lists' public ones for the computer's country (Input.PublicResolvers) where the release has entries for it;
// the hardcoded Yandex stays otherwise. dnstt on a computer has no per-network pick (dnsprobe is the phone's) and keeps
// its default resolver, so the lists have nothing to give it here.
//
// The check goes through the running core of the user who owns it, as the rule-sets' downloads do (ruleSetCore, owns):
// never from the computer's own address, never through another user's core, and with no core it asks no server. It is
// due once a day, at a connection (Connect) and by the timed round of the rule-sets (autoRuleSets); a release it finds
// is taken by the next config built (Adopt), so a core that runs keeps the list it was built from.

// resolverListsDir is the lists' directory in the daemon's working directory.
const resolverListsDir = "resolver-lists"

// checkListsDelay is how long after a connection the check waits: the core has settled, and a connect is not slowed
// by it.
const checkListsDelay = 15 * time.Second

// resolverManager is the daemon's lists, opened at the first use; nil with no directory (a test's server) or no key.
func (s *server) resolverManager() *resolverlists.Manager {
	s.listsOnce.Do(func() {
		if s.lists != nil || s.listsDir == "" {
			return
		}
		keys, err := nikoresolvers.BuildKeys()
		if err != nil {
			s.listNote(log.LevelWarn, err.Error())
			return
		}
		embedded, err := resolverlists.Embedded(keys)
		if err != nil {
			s.listNote(log.LevelWarn, "the embedded snapshot: "+err.Error())
		}
		s.lists = resolverlists.New(s.listsDir, keys, embedded)
		for _, note := range s.lists.Notes() {
			s.listNote(log.LevelWarn, note)
		}
		s.listNote(log.LevelInfo, "in force: "+s.lists.Describe())
	})
	return s.lists
}

func (s *server) listNote(level log.Level, line string) {
	if s.slip.say != nil {
		s.slip.say(level, "resolver lists: "+line)
	}
}

// inputResolvers gives the build the computer's own resolvers and the lists' for its country.
func (s *server) inputResolvers(in *nikoconf.Input) {
	if s.resolvers != nil {
		in.Resolvers = s.resolvers()
	} else {
		in.Resolvers = systemResolvers()
	}
	in.PublicResolvers = s.publicResolvers()
}

// publicResolvers are the lists' resolvers for masterdns and slipstream here, by engine; nil where the lists have none
// (no release, or none with entries for the computer's country). The release in force changes here, for the config
// that is built now.
func (s *server) publicResolvers() map[string][]string {
	m := s.resolverManager()
	if m == nil {
		return nil
	}
	if m.Adopt() {
		s.listNote(log.LevelInfo, "in force: "+m.Describe())
	}
	country := s.country
	if country == nil {
		country = systemCountry
	}
	families := s.families
	if families == nil {
		families = interfaceFamilies
	}
	v4, v6 := families()
	var out map[string][]string
	for _, engine := range []string{resolverlists.EngineMasterDNS, resolverlists.EngineSlipstream} {
		for _, c := range m.Choices(engine, country(), false, v4, v6) {
			if out == nil {
				out = map[string][]string{}
			}
			out[engine] = append(out[engine], c.Resolver)
		}
	}
	return out
}

// checkResolverListsSoon looks for a newer release in the background, if a check is due, through the running core of
// u, which must be the one this daemon's core runs (ruleSetCore: the owner's). With no core, or another user's, it does
// nothing and asks no server.
func (s *server) checkResolverListsSoon(u *user) {
	m := s.resolverManager()
	if m == nil || !m.Due() || s.ruleSetsWait(u) != nil {
		return
	}
	go func() {
		select {
		case <-time.After(s.listsDelay):
		case <-s.users.context().Done():
			return
		}
		// asked again: the core may have stopped meanwhile
		if s.ruleSetsWait(u) != nil {
			return
		}
		client := &http.Client{Transport: s.coreTransport(u)}
		defer client.CloseIdleConnections()
		ctx, cancel := context.WithTimeout(s.users.context(), nikoresolvers.DefaultCheckTimeout)
		defer cancel()
		report, err := m.Check(ctx, client, false)
		for _, event := range report.Events {
			s.listNote(log.LevelWarn, "event: "+event)
		}
		for _, alarm := range report.Alarms {
			if !strings.Contains(strings.Join(report.Events, "\n"), alarm) {
				s.listNote(log.LevelWarn, "alarm: "+alarm)
			}
		}
		switch {
		case err != nil:
			s.listNote(log.LevelWarn, "the check did not complete: "+err.Error())
		case report.Installed != nil:
			s.listNote(log.LevelInfo, "installed "+report.Installed.Tag+", the next config takes it")
		}
	}()
}

// countryOfLocale is the country of a locale name as a system gives it, "ru_RU.UTF-8", "ru-RU" or "en_US@x": its two
// letters in lower case; "" for "C", "POSIX", a language alone or anything else.
func countryOfLocale(locale string) string {
	locale = strings.SplitN(strings.SplitN(locale, ".", 2)[0], "@", 2)[0]
	_, region, ok := strings.Cut(strings.ReplaceAll(locale, "-", "_"), "_")
	if !ok || len(region) != 2 {
		return ""
	}
	region = strings.ToLower(region)
	if region[0] < 'a' || region[0] > 'z' || region[1] < 'a' || region[1] > 'z' {
		return ""
	}
	return region
}

// envCountry is the country of the first of the locale variables that is set, as the C library takes them.
func envCountry() string {
	for _, name := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := os.Getenv(name); v != "" {
			return countryOfLocale(v)
		}
	}
	return ""
}

// interfaceFamilies are the IP families this computer has an address of that goes beyond it: IPv4 but link-local and
// loopback, IPv6 global and not a private (unique local) one, the core's TUN's among them. Neither is taken as both.
func interfaceFamilies() (v4, v6 bool) {
	addrs, err := interfaceAddrs()
	if err != nil {
		return false, false
	}
	for _, a := range addrs {
		prefix, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		addr, ok := netip.AddrFromSlice(prefix.IP)
		if !ok {
			continue
		}
		addr = addr.Unmap()
		switch {
		case addr.Is4() && addr.IsGlobalUnicast():
			v4 = true
		case addr.Is6() && addr.IsGlobalUnicast() && !addr.IsPrivate():
			v6 = true
		}
	}
	return v4, v6
}
