// Package strictjson reads the JSON of the signed files of Niko's lists (niko-routes' manifests and entries,
// niko-resolvers' manifests and resolvers.json) under the rules every reader of them applies, "so that two readers
// never take different values from the same signed bytes" (niko-routes FORMAT.md §4, "What a reader must refuse";
// niko-resolvers RELEASES.md §2.2). encoding/json cannot be held to them: it takes "EPOCH" for "epoch" and the last
// of two "version" keys, reads a lone surrogate as U+FFFD, and its tokens do not say how a number or a key was
// written. So the files have a parser of their own, which follows niko-routes' internal/strictjson rule for rule
// (the builder's and the node's reader), and encoding/json is used for none of them.
//
// "The whole file is refused on
//
//   - invalid UTF-8; a byte-order mark; any byte after the top-level value (a final newline included);
//   - a duplicate key in any object;
//   - a key, after unescaping, not matching [a-z][a-z0-9_]*;
//   - a number not matching 0|[1-9][0-9]* (no sign, fraction or exponent), or above 2^53;
//   - a \u escape that is a lone surrogate; nesting deeper than 32 arrays and objects;
//   - anything that is not JSON (RFC 8259). JSON's whitespace between tokens and before the value is taken."
//
// Canonical form (FORMAT.md §3: the order of keys, no white space, sorted arrays) is not checked: "Readers never
// re-serialise to check anything: signatures and hashes are over the bytes as fetched."
//
// The package is shared by libcore/nikorules and libcore/nikoresolvers: it holds the grammar of the bytes and the
// typed reading of an object's keys (Object); what the keys mean is each reader's.
package strictjson

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"
)

// ErrMalformed is every refusal of this package: bytes that are not what the grammar above allows, or a key that is
// not of the type the reader asks for. A reader wraps it in an error of its own and tests with errors.Is.
var ErrMalformed = errors.New("strictjson: malformed")

// Malformed is an error that is ErrMalformed, with the reason in words.
func Malformed(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrMalformed, fmt.Sprintf(format, args...))
}

// MaxNumber is the largest integer of the signed files: 2^53 (FORMAT.md §4, "version: integer, 1 … 2^53").
const MaxNumber uint64 = 1 << 53

// MaxDepth is how many arrays and objects may stand one inside another. The files of FORMAT.md nest four deep at
// most (a record's android[].cert_sha256[]); the rest is room for keys to come.
const MaxDepth = 32

var byteOrderMark = []byte{0xEF, 0xBB, 0xBF}

// Parser reads one JSON value from raw; at is the next byte.
type Parser struct {
	raw []byte
	at  int
}

func (p *Parser) fail(format string, args ...any) error {
	return Malformed("JSON, byte %d: %s", p.at, fmt.Sprintf(format, args...))
}

// NewParser stands before the value of raw: the bytes are UTF-8, with no byte order mark, and the white space before
// the value is passed.
func NewParser(raw []byte) (*Parser, error) {
	if !utf8.Valid(raw) {
		return nil, Malformed("JSON: not UTF-8")
	}
	if bytes.HasPrefix(raw, byteOrderMark) {
		return nil, Malformed("JSON: a byte order mark")
	}
	p := &Parser{raw: raw}
	p.space()
	return p, nil
}

// Parse is the value that fills raw exactly: map[string]any, []any, string, uint64 (every number is a plain
// integer of at most 2^53, never read through a float), bool or nil.
func Parse(raw []byte) (any, error) {
	p, err := NewParser(raw)
	if err != nil {
		return nil, err
	}
	value, err := p.Value()
	if err != nil {
		return nil, err
	}
	return value, p.End()
}

// End holds the value to have been the file's last byte: "any byte after the top-level value (a final newline
// included)" refuses the file.
func (p *Parser) End() error {
	if p.at != len(p.raw) {
		return p.fail("%d bytes after the value", len(p.raw)-p.at)
	}
	return nil
}

// space passes JSON's white space.
func (p *Parser) space() {
	for p.at < len(p.raw) {
		switch p.raw[p.at] {
		case ' ', '\t', '\n', '\r':
			p.at++
		default:
			return
		}
	}
}

// peek is the next byte; 0 at the end, which no value and no punctuation starts with.
func (p *Parser) peek() byte {
	if p.at < len(p.raw) {
		return p.raw[p.at]
	}
	return 0
}

// Value reads the value at the next byte, at the top level.
func (p *Parser) Value() (any, error) {
	return p.value(0)
}

// value reads the value at the next byte; depth is how many arrays and objects it stands in.
func (p *Parser) value(depth int) (any, error) {
	switch c := p.peek(); {
	case c == '{':
		return p.object(depth)
	case c == '[':
		out := []any{}
		err := p.list(depth, func(value any) error {
			out = append(out, value)
			return nil
		})
		if err != nil {
			return nil, err
		}
		return out, nil
	case c == '"':
		return p.text()
	case c >= '0' && c <= '9':
		return p.number()
	case c == 't':
		return true, p.word("true")
	case c == 'f':
		return false, p.word("false")
	case c == 'n':
		return nil, p.word("null")
	case c == '-':
		return nil, p.fail("a number with a sign; numbers are 0|[1-9][0-9]*")
	case p.at >= len(p.raw):
		return nil, p.fail("the file ends where a value is due")
	default:
		return nil, p.fail("%q where a value is due", c)
	}
}

func (p *Parser) word(word string) error {
	if !bytes.HasPrefix(p.raw[p.at:], []byte(word)) {
		return p.fail("not %s", word)
	}
	p.at += len(word)
	return nil
}

// isKey says whether key is [a-z][a-z0-9_]*.
func isKey(key string) bool {
	if key == "" || key[0] < 'a' || key[0] > 'z' {
		return false
	}
	for i := 1; i < len(key); i++ {
		if c := key[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// object reads an object. A key is held to its grammar "after unescaping": "epoch" is epoch, and beside an
// "epoch" it is that key twice.
func (p *Parser) object(depth int) (map[string]any, error) {
	if depth >= MaxDepth {
		return nil, p.fail("nested deeper than %d", MaxDepth)
	}
	p.at++ // {
	out := map[string]any{}
	p.space()
	if p.peek() == '}' {
		p.at++
		return out, nil
	}
	for {
		p.space()
		if p.peek() != '"' {
			return nil, p.fail("no key where one is due")
		}
		key, err := p.text()
		if err != nil {
			return nil, err
		}
		if !isKey(key) {
			return nil, p.fail("the key %q is not [a-z][a-z0-9_]*", key)
		}
		if _, twice := out[key]; twice {
			return nil, p.fail("the key %q twice in one object", key)
		}
		p.space()
		if p.peek() != ':' {
			return nil, p.fail("no colon after the key %q", key)
		}
		p.at++
		p.space()
		if out[key], err = p.value(depth + 1); err != nil {
			return nil, err
		}
		p.space()
		switch p.peek() {
		case ',':
			p.at++
		case '}':
			p.at++
			return out, nil
		default:
			return nil, p.fail("neither a comma nor the object's end")
		}
	}
}

// List reads an array at the top level and hands each of its values to take as it is read, so that a long array (the records of a
// set) is never held whole as a tree.
func (p *Parser) List(take func(any) error) error {
	return p.list(0, take)
}

func (p *Parser) list(depth int, take func(any) error) error {
	if p.peek() != '[' {
		return p.fail("not an array")
	}
	if depth >= MaxDepth {
		return p.fail("nested deeper than %d", MaxDepth)
	}
	p.at++ // [
	p.space()
	if p.peek() == ']' {
		p.at++
		return nil
	}
	for {
		p.space()
		value, err := p.value(depth + 1)
		if err != nil {
			return err
		}
		if err := take(value); err != nil {
			return err
		}
		p.space()
		switch p.peek() {
		case ',':
			p.at++
		case ']':
			p.at++
			return nil
		default:
			return p.fail("neither a comma nor the array's end")
		}
	}
}

// number reads a number: "0|[1-9][0-9]* (no sign, fraction or exponent)", at most 2^53.
func (p *Parser) number() (uint64, error) {
	start := p.at
	for c := p.peek(); c >= '0' && c <= '9'; c = p.peek() {
		p.at++
	}
	digits := string(p.raw[start:p.at])
	if len(digits) > 1 && digits[0] == '0' {
		return 0, p.fail("the number %s has a leading zero", digits)
	}
	switch p.peek() {
	case '.', 'e', 'E', '+', '-':
		return 0, p.fail("a number with a fraction or an exponent; numbers are 0|[1-9][0-9]*")
	}
	value, err := strconv.ParseUint(digits, 10, 64)
	if err != nil || value > MaxNumber {
		return 0, p.fail("the number %s is above 2^53", digits)
	}
	return value, nil
}

// hex4 is the value of the four hex digits at the next byte.
func (p *Parser) hex4() (rune, bool) {
	if len(p.raw)-p.at < 4 {
		return 0, false
	}
	var value rune
	for _, c := range p.raw[p.at : p.at+4] {
		switch {
		case c >= '0' && c <= '9':
			value = value<<4 | rune(c-'0')
		case c >= 'a' && c <= 'f':
			value = value<<4 | rune(c-'a'+10)
		case c >= 'A' && c <= 'F':
			value = value<<4 | rune(c-'A'+10)
		default:
			return 0, false
		}
	}
	p.at += 4
	return value, true
}

// text reads a string, its escapes resolved. A \u escape of half a surrogate pair with no other half after it is
// refused: one reader would read U+FFFD there, another the half itself, a third nothing.
func (p *Parser) text() (string, error) {
	p.at++ // "
	var out []byte
	for {
		if p.at >= len(p.raw) {
			return "", p.fail("the file ends inside a string")
		}
		c := p.raw[p.at]
		switch {
		case c == '"':
			p.at++
			return string(out), nil
		case c < 0x20:
			return "", p.fail("a control character inside a string")
		case c != '\\':
			out = append(out, c)
			p.at++
			continue
		}
		p.at++ // the backslash
		if p.at >= len(p.raw) {
			return "", p.fail("the file ends inside an escape")
		}
		escape := p.raw[p.at]
		p.at++
		switch escape {
		case '"', '\\', '/':
			out = append(out, escape)
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'u':
			r, ok := p.hex4()
			if !ok {
				return "", p.fail("a \\u escape without four hex digits")
			}
			if utf16.IsSurrogate(r) {
				// the high half, then at once the low half in an escape of its own
				low, paired := rune(0), false
				if bytes.HasPrefix(p.raw[p.at:], []byte(`\u`)) {
					p.at += 2
					low, paired = p.hex4()
				}
				if r = utf16.DecodeRune(r, low); !paired || r == utf8.RuneError {
					return "", p.fail("a \\u escape that is a lone surrogate")
				}
			}
			out = utf8.AppendRune(out, r)
		default:
			return "", p.fail("the escape \\%c", escape)
		}
	}
}
