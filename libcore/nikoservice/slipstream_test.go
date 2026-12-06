package nikoservice

import (
	"encoding/hex"
	"strings"
	"sync"
	"testing"

	"github.com/sagernet/sing-box/log"
)

// The clients' output on its way into the log (slipOutput): no value of the client's environment leaves in it,
// wherever the lines are cut and however the client's writes fall.

// outputValue is a value of the client's environment as dnsauth's key is one: 64 hex digits, no two places of it
// alike for long. Made here, not written out: the repository's check for keys takes 64 hex digits for one.
var outputValue = func() string {
	digits := make([]byte, 32)
	for i := range digits {
		digits[i] = byte(i*37 + 11)
	}
	return hex.EncodeToString(digits)
}()

// outputTo is a client's output with these values to hide, and the lines it gave to the log.
func outputTo(secrets ...string) (*slipOutput, func() []string) {
	var mu sync.Mutex
	var lines []string
	sl := &slipstream{say: func(_ log.Level, line string) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, strings.TrimPrefix(line, "[slipstream] "))
	}}
	return &slipOutput{p: &slipProc{sl: sl}, secrets: secrets}, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), lines...)
	}
}

// checkOutput: the pieces are those of want cut at slipstreamLineMax, none longer, and none holds a part of the
// value that tells (8 digits of it).
func checkOutput(t *testing.T, name string, got []string, want ...string) {
	t.Helper()
	var pieces []string
	for _, line := range want {
		for len(line) > slipstreamLineMax {
			pieces = append(pieces, line[:slipstreamLineMax])
			line = line[slipstreamLineMax:]
		}
		pieces = append(pieces, line)
	}
	if strings.Join(got, "\n") != strings.Join(pieces, "\n") {
		t.Errorf("%s: %d pieces, want %d:\n%.200q\nwant\n%.200q", name, len(got), len(pieces), got, pieces)
	}
	for _, piece := range got {
		if len(piece) > slipstreamLineMax {
			t.Errorf("%s: a piece of %d bytes", name, len(piece))
		}
		for i := 0; i+8 <= len(outputValue); i++ {
			if strings.Contains(piece, outputValue[i:i+8]) {
				t.Fatalf("%s: a part of the value in the log: %q", name, outputValue[i:i+8])
			}
		}
	}
}

// A value that lies across the place where an over-long line is cut, at every offset: whole in one write, in two
// writes parted at every place of the value, and a byte at a time.
func TestSlipstreamOutputHidesAcrossCuts(t *testing.T) {
	for offset := slipstreamLineMax - len(outputValue) - 2; offset <= slipstreamLineMax+2; offset++ {
		input := strings.Repeat("x", offset) + outputValue + strings.Repeat("y", 100) + "\n"
		want := strings.Repeat("x", offset) + "<hidden>" + strings.Repeat("y", 100)
		o, lines := outputTo(outputValue)
		o.Write([]byte(input))
		o.flush()
		checkOutput(t, "one write", lines(), want)
		for part := offset - 1; part <= offset+len(outputValue)+1; part++ {
			o, lines = outputTo(outputValue)
			o.Write([]byte(input[:part]))
			if held := len(o.raw); held >= len(outputValue) {
				t.Fatalf("%d bytes held back between writes", held)
			}
			o.Write([]byte(input[part:]))
			o.flush()
			checkOutput(t, "two writes", lines(), want)
		}
	}
	// a byte at a time, the line's end and the value's at the cut
	input := strings.Repeat("x", slipstreamLineMax-10) + outputValue + "\n" + outputValue + outputValue + "tail\n"
	o, lines := outputTo(outputValue)
	for i := range len(input) {
		o.Write([]byte{input[i]})
	}
	o.flush()
	checkOutput(t, "a byte at a time", lines(), strings.Repeat("x", slipstreamLineMax-10)+"<hidden>", "<hidden><hidden>tail")
}

// One write larger than the longest line: pieces of that length, nothing dropped between them, values hidden in each;
// and lines of ordinary length among them as they are.
func TestSlipstreamOutputLargeWrite(t *testing.T) {
	long := strings.Repeat("ghijklmnop", 3*slipstreamLineMax/10) + "!"
	o, lines := outputTo(outputValue)
	o.Write([]byte("first\n" + long + outputValue + long + "\nlast\r\n"))
	if len(o.clean) != 0 || len(o.raw) != 0 {
		t.Errorf("%d and %d bytes kept after whole lines", len(o.raw), len(o.clean))
	}
	o.flush()
	checkOutput(t, "a large write", lines(), "first", long+"<hidden>"+long, "last")
	// no newline at all, far past the limit: given out as it comes, not kept
	o, lines = outputTo(outputValue)
	o.Write([]byte(strings.Repeat("z", 5*slipstreamLineMax+7)))
	if len(o.clean) > slipstreamLineMax || len(lines()) != 5 {
		t.Errorf("%d bytes kept, %d pieces given", len(o.clean), len(lines()))
	}
	o.flush()
	checkOutput(t, "no newline", lines(), strings.Repeat("z", 5*slipstreamLineMax+7))
}

// The client's end: a last line without its newline is given, its values hidden; the start of a value the client
// never finished is hidden as a value is, not given as far as it came.
func TestSlipstreamOutputAtTheEnd(t *testing.T) {
	o, lines := outputTo(outputValue)
	o.Write([]byte("the key is " + outputValue + ", no newline"))
	if len(lines()) != 0 {
		t.Errorf("a line before its end: %q", lines())
	}
	o.flush()
	checkOutput(t, "no newline at the end", lines(), "the key is <hidden>, no newline")
	for cut := 1; cut < len(outputValue); cut++ {
		o, lines = outputTo(outputValue)
		o.Write([]byte("died at " + outputValue[:cut]))
		o.flush()
		checkOutput(t, "an unfinished value", lines(), "died at <hidden>")
	}
	// the same start followed by something else is no value: it stays
	o, lines = outputTo(outputValue)
	o.Write([]byte(outputValue[:4] + " is no key\n"))
	o.flush()
	checkOutput(t, "the start of the value alone", lines(), outputValue[:4]+" is no key")
	// two values, one the start of the other: the longer where it is whole, and a start that a newline ends is no
	// value; no values: the text as it is; control characters are no part of a line
	o, lines = outputTo("abcdef", "abc")
	o.Write([]byte("abcdef abc abcd ab\n"))
	o.flush()
	if got := lines(); len(got) != 1 || got[0] != "<hidden> <hidden> <hidden>d ab" {
		t.Errorf("two values: %q", got)
	}
	o, lines = outputTo()
	o.Write([]byte("plain \x1b[31mred\x07\ttab\n\n  \n"))
	o.flush()
	if got := lines(); len(got) != 1 || got[0] != "plain ?[31mred? tab" {
		t.Errorf("no values: %q", got)
	}
}

// What a client prints is shown as text: no control character of any kind reaches the journal (C0, DEL, and C1,
// where U+009B is a terminal's CSI as ESC [ is), no character that reorders or hides what is shown (the
// bidirectional overrides and isolates, the zero-width ones, the BOM), no separator that is a line's end to some
// readers, no byte that is no UTF-8. A question mark each; a tab is a space.
func TestSlipstreamOutputIsText(t *testing.T) {
	for input, want := range map[string]string{
		"csi \u009b31m and \u0085 nel \u0080\u009f":      "csi ?31m and ? nel ??",
		"esc \x1b]0;title\x07 del \x7f nul \x00":         "esc ?]0;title? del ? nul ?",
		"rlo \u202egnp.exe lri \u2066x\u2069":            "rlo ?gnp.exe lri ?x?",
		"zero\u200bwidth \u200d joiner \ufeffbom \u00ad": "zero?width ? joiner ?bom ?",
		"line\u2028sep para\u2029sep":                    "line?sep para?sep",
		"bytes \xff\xfe and half \xe2\x82 a rune":        "bytes ? and half ? a rune",
		"tab\there, кириллица, 日本語, é and ☂ stay":        "tab here, кириллица, 日本語, é and ☂ stay",
	} {
		o, lines := outputTo()
		o.Write([]byte(input + "\r\n"))
		o.flush()
		if got := lines(); len(got) != 1 || got[0] != want {
			t.Errorf("%q: %q, want %q", input, got, want)
		}
	}
}
