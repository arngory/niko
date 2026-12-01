package main

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// What the daemon says comes in part from elsewhere: a profile's name, address and type from a subscription or a
// link, a node's host from an invite, the core's log from what it carried. Before it reaches the terminal, its
// control characters go: an escape sequence in a name (a title, the clipboard through OSC 52, a cursor that moves
// over what was printed) is the provider's, not the user's. --json keeps the strings as they are, but writes C1, DEL
// and the format characters as JSON escapes (\uXXXX), which encoding/json leaves as they are (printJSON).

// escapeSequences are the terminal's sequences after ESC: CSI (ESC [ … final byte), OSC, DCS, SOS, PM and APC (up to
// BEL or ST), and the two-byte ones (ESC and one byte).
var escapeSequences = regexp.MustCompile(
	"\x1b\\[[0-?]*[ -/]*[@-~]" + // CSI
		"|\x1b[\\]PX^_][^\x07\x1b]*(?:\x07|\x1b\\\\)?" + // OSC, DCS, SOS, PM, APC up to BEL or ST
		"|\x1b[ -~]") // the rest: ESC and one byte

// plain is a line from the daemon as the terminal may show it: its escape sequences taken out, then every C0 and C1
// control character (a tab, a line's end, a carriage return among them) a space or nothing, and the invisible format
// characters (Cf: the bidirectional overrides and isolates that reorder what is shown, zero-width ones, the BOM) and
// the line and paragraph separators (Zl, Zp) taken out; the printable runes stay.
func plain(s string) string {
	s = escapeSequences.ReplaceAllString(s, "")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			return ' '
		case unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp):
			return -1
		}
		return r
	}, s)
}

// linkHost is a link with its scheme and host alone (no login, path or query, where its token is): "" for none.
func linkHost(link string) string {
	if link == "" {
		return ""
	}
	u, err := url.Parse(link)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "(hidden)"
	}
	return u.Scheme + "://" + u.Host
}

// secretSchemes are links whose text is their secret: a proxy's password or UUID, Niko's sn://.
var secretSchemes = []string{"vmess", "vless", "trojan", "ss", "ssr", "socks", "socks4", "socks5", "hysteria",
	"hysteria2", "hy2", "tuic", "naive+https", "naive+quic", "wireguard", "wg", "anytls", "mieru", "juicity",
	"shadowtls", "sn", "nekoray", "clash"}

// secretLink: an argument that looks like a link with a secret, which the command line shows to other users of
// this computer (/proc/PID/cmdline): a raycontrol node's invite or device package, a proxy's link, a link with a login
// or a query, a subscription's address with a path (often its token).
func secretLink(arg string) bool {
	arg = strings.TrimSpace(arg)
	lower := strings.ToLower(arg)
	if strings.HasPrefix(lower, "rcinv") || strings.HasPrefix(lower, "rcdev") {
		return true
	}
	scheme, _, found := strings.Cut(lower, "://")
	if !found {
		return false
	}
	u, err := url.Parse(arg)
	if err != nil || u.User != nil || u.RawQuery != "" {
		return true
	}
	if scheme == "http" || scheme == "https" {
		return strings.Trim(u.Path, "/") != ""
	}
	for _, s := range secretSchemes {
		if scheme == s {
			return true
		}
	}
	return false
}
