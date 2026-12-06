// Package nikoresolvers reads the signed resolver lists of arngory/niko-resolvers (docs/RELEASES.md there; "the
// spec" below): the releases from which Niko takes the resolvers of its DNS tunnels (dnstt, MasterDnsVPN,
// slipstream) in place of a hardcoded map per country.
//
// The package is the reader and nothing else. It keeps no state on disk, reads no clock, starts no timer and never
// dials: the caller gives the Checker an *http.Client whose connections run through the running connection, installs
// what the Checker returns (the three files of a Release, together, atomically) and holds it. What it holds, and the
// build-embedded snapshot, come back as a Held, the floor under which no release is taken.
//
// The parts:
//
//   - Verify and its two steps, VerifyManifest and VerifyResolvers: a release's bytes, checked as the spec's §3.4
//     says (sizes, minisign's prehashed form and the exact trusted comment, the strict JSON of §2.2, SHA-256), into a
//     Release;
//   - Checker.Check: the tags of the repository listed by libcore/gittags, the highest acceptable release above the
//     held one fetched by its commit's SHA and verified, with the alarms of the check;
//   - List.Pick: the candidates of §7 for a country and an engine, in order, as the engines take them (§6);
//   - Keys: epoch to key(s); BuildKeys is the table of this build, with no epoch 0.
//
// What it does not decide: when to check (at most once a day, only through a running connection, §8.1), where a
// Release is kept, and which candidate works on a network (dnsprobe-v1 decides that).
package nikoresolvers
