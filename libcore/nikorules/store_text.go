package nikorules

import (
	"bytes"
	"fmt"
	"math"
	"net/netip"
	"slices"
	"strings"
)

// The text form of a set (FORMAT.md §6): what a node's own set is (the format decisions of 2026-12-05, h), and the
// form .txt of the lists. "lines suffix:<domain> and cidr:<prefix>, sorted bytewise (so cidr: lines come first), no
// repeats, UTF-8, each line ending in LF (the last too), no empty lines, no comments; an empty set is an empty file.
// Domains are lower-case ASCII, IDNs as A-labels (xn--…), at least two labels, no trailing dot, at most 253 bytes.
// Prefixes are canonical (host bits zero, netip.Prefix.Masked) … Parsing is strict: an unknown line, an empty line, a
// non-canonical name or prefix, lines out of order or repeated, no final LF — the whole file is refused."
//
// The reading is niko-routes' internal/routes ParseText at c4feec2, rule for rule, but one: an A-label is not decoded
// and encoded back (that needs golang.org/x/net/idna, and the package is a leaf). An xn-- label that is no IDN is
// then a name like any other, which matches only itself and the names under it. "Collapsed" is not required either,
// as ParseText does not: the rule-set the client builds (Core.Build) merges the prefixes.

const (
	textSuffix = "suffix:"
	textCIDR   = "cidr:"
)

// textSet is a set in the text form, read.
type textSet struct {
	Suffixes []string
	Prefixes []netip.Prefix
}

// parseText reads the text form strictly, maxLines lines at most (0: no bound). ErrFormat on anything it refuses.
func parseText(b []byte, maxLines int) (textSet, error) {
	var set textSet
	if len(b) == 0 {
		return set, nil
	}
	if b[len(b)-1] != '\n' {
		return textSet{}, malformed("the text: no LF at the end")
	}
	if lines := bytes.Count(b, []byte{'\n'}); maxLines > 0 && lines > maxLines {
		return textSet{}, malformed("the text: %d lines, at most %d", lines, maxLines)
	}
	prev := ""
	for i, line := range strings.Split(string(b[:len(b)-1]), "\n") {
		if i > 0 && line <= prev {
			return textSet{}, malformed("the text, line %d: out of order or repeated", i+1)
		}
		prev = line
		switch {
		case strings.HasPrefix(line, textSuffix):
			name := line[len(textSuffix):]
			if err := textDomain(name); err != nil {
				return textSet{}, malformed("the text, line %d: %v", i+1, err)
			}
			set.Suffixes = append(set.Suffixes, name)
		case strings.HasPrefix(line, textCIDR):
			prefix, err := textPrefix(line[len(textCIDR):])
			if err != nil {
				return textSet{}, malformed("the text, line %d: %v", i+1, err)
			}
			set.Prefixes = append(set.Prefixes, prefix)
		default:
			return textSet{}, malformed("the text, line %d: an unknown line", i+1)
		}
	}
	return set, nil
}

// textDomain: lower-case ASCII letters, digits and hyphens, labels of 1…63 bytes that neither start nor end with a
// hyphen, at least two of them, 253 bytes at most.
func textDomain(name string) error {
	if name == "" || len(name) > 253 {
		return fmt.Errorf("the name %q: empty or longer than 253 bytes", name)
	}
	labels := strings.Split(name, ".")
	if len(labels) < 2 {
		return fmt.Errorf("the name %q: one label", name)
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return fmt.Errorf("the name %q: the label %q", name, label)
		}
		for i := 0; i < len(label); i++ {
			if c := label[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return fmt.Errorf("the name %q: only a-z, 0-9 and - (lower case, IDNs as A-labels)", name)
			}
		}
	}
	return nil
}

// textPrefix: a prefix written as netip.Prefix.Masked writes it, no zone, no IPv4 in IPv6.
func textPrefix(text string) (netip.Prefix, error) {
	prefix, err := netip.ParsePrefix(text)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("the prefix %q: %w", text, err)
	}
	if prefix.Addr().Zone() != "" || prefix.Addr().Is4In6() || prefix.Masked().String() != text {
		return netip.Prefix{}, fmt.Errorf("the prefix %q is not canonical (%s)", text, prefix.Masked())
	}
	return prefix, nil
}

// cidrs is the set's prefixes as the text writes them.
func (t textSet) cidrs() []string {
	out := make([]string, 0, len(t.Prefixes))
	for _, p := range t.Prefixes {
		out = append(out, p.String())
	}
	return out
}

// coverage is how much of the address space the prefixes cover, for the screen of a node's own set (the format
// decisions of 2026-12-05, h: "The UI shows, for an own set, its number of names and how much of the address space it
// covers"): IPv4 in addresses, IPv6 in networks /64 (a longer prefix counts as the /64 it is in); a prefix inside
// another counts once, and a count over math.MaxUint64 (::/0 is 2^64 networks /64) stands at it.
func coverage(prefixes []netip.Prefix) (ipv4, ipv6 uint64) {
	var four, six []netip.Prefix
	for _, p := range prefixes {
		switch {
		case p.Addr().Is4():
			four = append(four, p.Masked())
		case p.Bits() > 64:
			six = append(six, netip.PrefixFrom(p.Addr(), 64).Masked())
		default:
			six = append(six, p.Masked())
		}
	}
	return spanned(four, 32), spanned(six, 64)
}

// spanned counts the blocks of width bits the prefixes cover. Two prefixes either nest or do not meet, so in the
// order of their addresses, shorter first, a prefix inside the last one counted adds nothing.
func spanned(prefixes []netip.Prefix, width int) uint64 {
	slices.SortFunc(prefixes, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	var total uint64
	var last netip.Prefix
	for _, p := range prefixes {
		if last.IsValid() && last.Bits() <= p.Bits() && last.Contains(p.Addr()) {
			continue
		}
		last = p
		if shift := width - p.Bits(); shift >= 64 {
			return math.MaxUint64
		} else if add := uint64(1) << shift; total > math.MaxUint64-add {
			return math.MaxUint64
		} else {
			total += add
		}
	}
	return total
}
