// Package nikoredact is the log's redaction, the app's (libcore's RedactLog and SetLogRedactions) and the desktop
// daemon's (nikod's boxdd.Options.LogFilter): what the log and its debug export must never carry — the secrets of
// profiles and of the core's own config (passwords, UUIDs, keys, tokens, seeds), credentials in URLs, and the
// addresses of the user's own raycontrol nodes and the tokens of their subscriptions (SetLiterals, Literals). Applied
// where the log is written (every writer goes through it) and to the whole debug export (Log).
package nikoredact

import (
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
)

var (
	// "key": "value" in JSON, the core's config and the app's dumps
	redactJSON = regexp.MustCompile(`(?i)"(password|uuid|private_key|pre_shared_key|psk|secret|token|auth_str|auth|` +
		`obfs_password|encryption_key|device_key|device_key_ref|seed|public_key_seed|private_key_hex|key_hex|` +
		`server_password|users_password|credentials?|port_key|short_id|dns_probe_key|probe_key|key)"(\s*:\s*)"[^"]*"`)
	// user:password@ in URLs and share links
	redactUserinfo = regexp.MustCompile(`([a-z][a-z0-9+.\-]*://)[^/@\s"']+@`)
	// secret query parameters of share links (niko-ygg carries the device's mesh seed after ';')
	redactQuery = regexp.MustCompile(`(?i)([?&](?:password|obfs-password|pbk|sid|pqv|auth|token|key|niko-dnskey|` +
		`niko-ygg|encryption|psk|seed)=)[^&\s"'#]*`)
	// URLs, for the token-like segments of their paths (subscription links of panels: /sub/<token>)
	redactURL = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.\-]*://[^\s"'<>]+`)
	// a path segment that looks like a credential: long, and mixing letters with digits
	tokenSegment = regexp.MustCompile(`^[A-Za-z0-9_\-=.~%]{16,}$`)
	longWord     = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
	// hex of 16 digits and more: Yggdrasil's keys (the endpoint's own in full, ironwood's lines with the first 8 bytes
	// of a peer's), the device's and the nodes'; a run of digits alone (a time, a count) stays
	redactHex = regexp.MustCompile(`\b[0-9a-fA-F]{16,}\b`)
	// literal strings the app registered (node hosts), as case-insensitive alternations of literalsPerPattern each,
	// longest first
	redactLiterals atomic.Pointer[[]*regexp.Regexp]
)

const (
	// maxLiteral is the longest literal kept (a DNS name is 253 at most; a subscription's token is shorter): a longer
	// one is no name of a node's
	maxLiteral = 512
	// literalsPerPattern is how many literals one pattern holds, so that no pattern is too large to compile however
	// many there are; how many there are is bounded where they come from (nikoservice: per node, per subscription),
	// so that one source's many cannot push another's out
	literalsPerPattern = 256
)

// SetLiterals sets the literal strings left out of the log from now on (the user's node hosts), one per line. The
// strings come from the nodes' signed data and the user's subscriptions: none of them can make it fail.
func SetLiterals(list string) {
	var out []string
	seen := map[string]bool{}
	for _, s := range strings.Split(list, "\n") {
		if s = strings.TrimSpace(s); len(s) >= 3 && len(s) <= maxLiteral && !seen[strings.ToLower(s)] {
			seen[strings.ToLower(s)] = true
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		redactLiterals.Store(nil)
		return
	}
	// longest first: an alternation takes the first that matches, so a host that contains another goes whole, and the
	// patterns go in that order too
	sort.SliceStable(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	var patterns []*regexp.Regexp
	for start := 0; start < len(out); start += literalsPerPattern {
		chunk := out[start:min(start+literalsPerPattern, len(out))]
		quoted := make([]string, len(chunk))
		for i, s := range chunk {
			quoted[i] = regexp.QuoteMeta(s)
		}
		// matched on the text's own bytes: no case-folded copy whose offsets could differ (non-ASCII, bad UTF-8)
		pattern, err := regexp.Compile(`(?i)(?:` + strings.Join(quoted, "|") + `)`)
		if err != nil {
			// not with literals of maxLiteral at most; were it so, each literal alone
			for _, s := range quoted {
				if one, err := regexp.Compile(`(?i)` + s); err == nil {
					patterns = append(patterns, one)
				}
			}
			continue
		}
		patterns = append(patterns, pattern)
	}
	redactLiterals.Store(&patterns)
}

// Log is text without secrets and the registered literals, for the log and the debug export.
func Log(text string) string {
	text = redactJSON.ReplaceAllString(text, `"$1"$2"<redacted>"`)
	// paths first: the userinfo placeholder would end the URL match early
	text = redactURL.ReplaceAllStringFunc(text, redactURLPath)
	text = redactUserinfo.ReplaceAllString(text, `$1<redacted>@`)
	text = redactQuery.ReplaceAllString(text, `$1<redacted>`)
	text = redactHex.ReplaceAllStringFunc(text, func(s string) string {
		if strings.IndexAny(s, "abcdefABCDEF") < 0 {
			return s
		}
		return "<key>"
	})
	if patterns := redactLiterals.Load(); patterns != nil {
		for _, re := range *patterns {
			text = re.ReplaceAllLiteralString(text, "<node>")
		}
	}
	return text
}

// redactURLPath replaces the token-like segments of a URL's path (a Go url.Error quotes the whole request URL).
func redactURLPath(u string) string {
	scheme := strings.Index(u, "://")
	slash := strings.IndexByte(u[scheme+3:], '/')
	if slash < 0 {
		return u
	}
	slash += scheme + 3
	path, rest := u[slash:], ""
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path, rest = path[:i], path[i:]
	}
	segments := strings.Split(path, "/")
	changed := false
	for i, segment := range segments {
		// letters with digits from 16 chars on, or one unbroken word of 24 and more (a token without digits);
		// names like geosite-category-ads-all.srs have separators and stay
		mixed := strings.ContainsAny(segment, "0123456789") &&
			strings.IndexFunc(segment, func(r rune) bool { return r >= 'A' && r <= 'z' && (r <= 'Z' || r >= 'a') }) >= 0
		if tokenSegment.MatchString(segment) && (mixed || len(segment) >= 24 && longWord.MatchString(segment)) {
			segments[i] = "<redacted>"
			changed = true
		}
	}
	if !changed {
		return u
	}
	return u[:slash] + strings.Join(segments, "/") + rest
}
