package nikoredact

import (
	"net/netip"
	"regexp"
	"strings"
)

var (
	// url.Error's request: the method and the quoted URL
	errorURL = regexp.MustCompile(`\b[A-Z][a-z]+ "[^"]*": `)
	// net's errors: whom a name was looked up for, and at which server; whom a dial went to
	errorLookup = regexp.MustCompile(`\blookup \S+?( on \S+?)?: `)
	errorDial   = regexp.MustCompile(`\b(dial|read|write) (tcp|udp)([46]?) (\S+?->)?\S+: `)
	// crypto/x509's: the names of the certificate and the one asked for
	errorNames = regexp.MustCompile(`(certificate is (?:valid for|not valid for any names)).*`)
	addressish = regexp.MustCompile(`\[?[0-9a-fA-F.:]*[.:][0-9a-fA-F.:]*(%\w+)?\]?(:\d+)?`)
)

// Error is the text of a network error for a report the user hands on: Log, without any address, the name a dial or a
// lookup asked for, a certificate's names and a request's URL. What went wrong stays ("connection refused").
func Error(text string) string {
	text = errorURL.ReplaceAllString(text, "")
	text = errorLookup.ReplaceAllString(text, "lookup: ")
	text = errorDial.ReplaceAllString(text, "$1 $2$3: ")
	text = errorNames.ReplaceAllString(text, "$1 …")
	text = addressish.ReplaceAllStringFunc(text, func(s string) string {
		// a colon or a full stop of the sentence may follow it
		for end := len(s); end > 0 && end >= len(s)-2; end-- {
			if isAddress(s[:end]) {
				return "<address>" + s[end:]
			}
			if !strings.ContainsRune(".:", rune(s[end-1])) {
				break
			}
		}
		return s
	})
	return Log(text)
}

func isAddress(s string) bool {
	if _, err := netip.ParseAddrPort(s); err == nil {
		return true
	}
	_, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(s, "["), "]"))
	return err == nil
}
