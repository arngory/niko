package nikorules

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestStrictJSONTakes(t *testing.T) {
	value, err := parseJSON([]byte(`{"a":[1,0,9007199254740992,"xé😀\n",true,false,null],"b_2":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"a":   []any{uint64(1), uint64(0), uint64(1) << 53, "xé😀\n", true, false, nil},
		"b_2": map[string]any{},
	}
	if !reflect.DeepEqual(value, want) {
		t.Fatalf("%#v", value)
	}
	for name, c := range map[string]struct {
		raw  string
		want any
	}{
		"white space before and between": {"\n { \"a\" : 1 }", map[string]any{"a": uint64(1)}},
		"white space in an empty object": {"{ \t\r\n}", map[string]any{}},
		"white space in an empty array":  {"[ ]", []any{}},
		"a number alone":                 {"0", uint64(0)},
		"a string alone":                 {`"x"`, "x"},
		"null alone":                     {"null", nil},
		"every escape":                   {`"\"\\\/\b\f\n\r\tAé€"`, "\"\\/\b\f\n\r\tAé€"},
		"a surrogate pair":               {`"😀"`, "😀"},
		"a surrogate pair, upper case":   {`"😀"`, "😀"},
		"the last code point":            {`"􏿿"`, "\U0010FFFF"},
		"U+FFFD written as an escape":    {`"�"`, "�"},
		"U+FFFD written out":             {"\"�\"", "�"},
		"NUL as an escape":               {`"\u0000"`, "\x00"},
		"DEL written out":                {"\"\x7f\"", "\x7f"},
		"an escaped key":                 {`{"a":1}`, map[string]any{"a": uint64(1)}},
		"a key of every class":           {`{"a_0z":1}`, map[string]any{"a_0z": uint64(1)}},
		"nested 32 deep":                 {strings.Repeat("[", 32) + strings.Repeat("]", 32), nil},
		"objects nested 32 deep":         {strings.Repeat(`{"a":`, 32) + "1" + strings.Repeat("}", 32), nil},
	} {
		got, err := parseJSON([]byte(c.raw))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if c.want != nil && !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %#v, want %#v", name, got, c.want)
		}
	}
}

// refusedJSON is what the parser refuses, each case under the words of its rule. The first of them encoding/json
// takes, or reads another way: they are why the files have a parser of their own. (The cases of niko-routes'
// internal/strictjson are all here.)
var refusedJSON = map[string]struct{ raw, words string }{
	"an upper-case key":                {`{"epoch":0,"EPOCH":2}`, `the key "EPOCH" is not`},
	"a key twice":                      {`{"version":1,"version":2}`, `the key "version" twice`},
	"a key twice, once escaped":        {`{"version":1,"version":2}`, `the key "version" twice`},
	"an exponent":                      {`{"version":1e3}`, "a fraction or an exponent"},
	"an upper-case exponent":           {`{"version":1E3}`, "a fraction or an exponent"},
	"a fraction":                       {`{"version":1.0}`, "a fraction or an exponent"},
	"a negative number":                {`{"version":-1}`, "a number with a sign"},
	"minus zero":                       {`[-0]`, "a number with a sign"},
	"a plus sign":                      {`[+1]`, "where a value is due"},
	"a leading zero":                   {`{"version":01}`, "has a leading zero"},
	"zero twice":                       {`00`, "has a leading zero"},
	"2^53+1":                           {`{"version":9007199254740993}`, "is above 2^53"},
	"2^64":                             {`18446744073709551616`, "is above 2^53"},
	"a huge number":                    {`{"version":99999999999999999999999}`, "is above 2^53"},
	"a line feed after":                {"{\"v\":1}\n", "1 bytes after the value"},
	"a space after":                    {`{"v":1} `, "1 bytes after the value"},
	"a value after":                    {`{"v":1}{}`, "2 bytes after the value"},
	"a byte order mark":                {"\xef\xbb\xbf{\"v\":1}", "a byte order mark"},
	"a byte order mark after":          {"{\"v\":1}\xef\xbb\xbf", "3 bytes after the value"},
	"not UTF-8":                        {"{\"v\":\"\xff\"}", "not UTF-8"},
	"UTF-8 of a surrogate":             {"\"\xed\xa0\x80\"", "not UTF-8"},
	"a lone high surrogate":            {`{"v":"\ud800"}`, "a lone surrogate"},
	"a lone low surrogate":             {`{"v":"\udc00"}`, "a lone surrogate"},
	"a high surrogate and a letter":    {`"\ud800x"`, "a lone surrogate"},
	"a high surrogate and an escape":   {`"\ud800\n"`, "a lone surrogate"},
	"a high surrogate and a code":      {`"\ud800A"`, "a lone surrogate"},
	"two high surrogates":              {`"\ud800\ud800"`, "a lone surrogate"},
	"the halves the wrong way round":   {`"\udc00\ud800"`, "a lone surrogate"},
	"half a low surrogate's escape":    {`"\ud800\udc0"`, "a lone surrogate"},
	"a lone surrogate in a key":        {`{"a\ud800":1}`, "a lone surrogate"},
	"a key with a hyphen":              {`{"x-y":1}`, `the key "x-y" is not`},
	"a key that starts with a digit":   {`{"1a":1}`, `the key "1a" is not`},
	"an empty key":                     {`{"":1}`, `the key "" is not`},
	"an escaped upper-case key":        {`{"EPOCH":1}`, `the key "EPOCH" is not`},
	"a key outside ASCII":              {`{"é":1}`, `is not [a-z][a-z0-9_]*`},
	"a key deep inside":                {`[[{"a":{"B":1}}]]`, `the key "B" is not`},
	"a control character in a string":  {"{\"v\":\"a\tb\"}", "a control character"},
	"a line feed in a string":          {"\"a\nb\"", "a control character"},
	"an escape JSON has not":           {`{"v":"\x"}`, `the escape \x`},
	"an upper-case \\U":                {`"\U0041"`, `the escape \U`},
	"a \\u escape cut":                 {`"\u00"`, "without four hex digits"},
	"a \\u escape that is not hex":     {`"\u00g0"`, "without four hex digits"},
	"a \\u escape with a sign":         {`"\u+041"`, "without four hex digits"},
	"nested 33 deep":                   {strings.Repeat("[", 33) + strings.Repeat("]", 33), "nested deeper than 32"},
	"objects nested 33 deep":           {strings.Repeat(`{"a":`, 33) + "1" + strings.Repeat("}", 33), "nested deeper than 32"},
	"arrays and objects 33 deep":       {strings.Repeat(`[{"a":`, 16) + "[]" + strings.Repeat("}]", 16), "nested deeper than 32"},
	"empty":                            {``, "the file ends where a value is due"},
	"white space alone":                {" \n", "the file ends where a value is due"},
	"a trailing comma":                 {`{"v":1,}`, "no key where one is due"},
	"a trailing comma in an array":     {`[1,]`, "where a value is due"},
	"a comma first":                    {`[,1]`, "where a value is due"},
	"no comma":                         {`[1 2]`, "neither a comma nor the array's end"},
	"no colon":                         {`{"a" 1}`, "no colon after the key"},
	"a key that is not a string":       {`{1:1}`, "no key where one is due"},
	"an object cut":                    {`{"a":1`, "neither a comma nor the object's end"},
	"an array cut":                     {`[1`, "neither a comma nor the array's end"},
	"a string cut":                     {`"abc`, "the file ends inside a string"},
	"an escape cut":                    {`"abc\`, "the file ends inside an escape"},
	"true cut":                         {`tru`, "not true"},
	"True":                             {`True`, "where a value is due"},
	"nul":                              {`[nul]`, "not null"},
	"NaN":                              {`NaN`, "where a value is due"},
	"Infinity":                         {`[Infinity]`, "where a value is due"},
	"a hexadecimal number":             {`[0x10]`, "neither a comma nor the array's end"},
	"a number and a letter":            {`[1a]`, "neither a comma nor the array's end"},
	"single quotes":                    {`{'a':1}`, "no key where one is due"},
	"a comment":                        {"[1] // one", "after the value"},
	"a comment before":                 {"/* */ [1]", "where a value is due"},
	"a vertical tab for white space":   {"\v[1]", "where a value is due"},
	"a no-break space for white space": {" [1]", "where a value is due"},
	"a NUL":                            {"\x00", "where a value is due"},
}

func TestStrictJSONRefuses(t *testing.T) {
	for name, c := range refusedJSON {
		value, err := parseJSON([]byte(c.raw))
		if !errors.Is(err, ErrFormat) || !strings.Contains(err.Error(), c.words) {
			t.Errorf("%s: %v (%#v), want one of %q", name, err, value, c.words)
		}
	}
	// what encoding/json makes of the first of them: the reason for the parser
	var m struct{ Epoch, Version uint64 }
	if err := json.Unmarshal([]byte(`{"epoch":0,"EPOCH":2}`), &m); err != nil || m.Epoch != 2 {
		t.Errorf("encoding/json and EPOCH: %v %d", err, m.Epoch)
	}
	if err := json.Unmarshal([]byte(`{"version":1,"version":2}`), &m); err != nil || m.Version != 2 {
		t.Errorf("encoding/json and a key twice: %v %d", err, m.Version)
	}
	var text string
	if err := json.Unmarshal([]byte(`"\ud800"`), &text); err != nil || text != "�" {
		t.Errorf("encoding/json and a lone surrogate: %v %q", err, text)
	}
	var float float64
	if err := json.Unmarshal([]byte(`9007199254740993`), &float); err != nil || uint64(float) != 1<<53 {
		t.Errorf("encoding/json and 2^53+1 through a float: %v %v", err, float)
	}
}

// reasonToRefuse is a second reading of what FORMAT.md §4 refuses of "any JSON file of a version", made of
// encoding/json's tokens, to hold the parser against: the reason it finds in raw, or "". The tokens do not show a
// lone surrogate (they have U+FFFD in its place): that one is looked for in the bytes.
func reasonToRefuse(raw []byte) string {
	switch {
	case !utf8.Valid(raw):
		return "not UTF-8"
	case bytes.HasPrefix(raw, byteOrderMark):
		return "a byte order mark"
	case !json.Valid(raw):
		return "not JSON"
	case bytes.ContainsRune([]byte(" \t\r\n"), rune(raw[len(raw)-1])):
		return "a byte after the value"
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	// for each array and object open: the keys seen in it (nil for an array) and whether a key is due next
	type level struct {
		keys map[string]bool
		key  bool
	}
	var open []level
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "not JSON: " + err.Error()
		}
		top := len(open) - 1
		if top >= 0 && open[top].keys != nil && open[top].key {
			if key, isKey := tok.(string); isKey {
				if !isKeyByTheGrammar(key) {
					return "a key outside the grammar"
				}
				if open[top].keys[key] {
					return "a key twice"
				}
				open[top].keys[key] = true
				open[top].key = false
				continue
			}
		}
		switch v := tok.(type) {
		case json.Number:
			text := string(v)
			if strings.Trim(text, "0123456789") != "" || len(text) > 1 && text[0] == '0' {
				return "a number outside the grammar"
			}
			if n, err := strconv.ParseUint(text, 10, 64); err != nil || n > 1<<53 {
				return "a number above 2^53"
			}
		case json.Delim:
			switch v {
			case '{':
				open = append(open, level{keys: map[string]bool{}, key: true})
			case '[':
				open = append(open, level{})
			default:
				open = open[:len(open)-1]
				top = len(open) - 1
			}
			if len(open) > 32 {
				return "nested too deep"
			}
			if v == '{' || v == '[' {
				continue
			}
		}
		// a value is read: in an object, a key is due next
		if top = len(open) - 1; top >= 0 && open[top].keys != nil {
			open[top].key = true
		}
	}
	if loneSurrogate(raw) {
		return "a lone surrogate"
	}
	return ""
}

var escape = regexp.MustCompile(`\\(?:u([0-9a-fA-F]{4})|.)`)

// loneSurrogate says whether an escape of raw, which is JSON, is half a surrogate pair without the other half right
// after it. A backslash of JSON stands in a string and starts an escape, so the escapes are found one after another
// with no eye to the strings.
func loneSurrogate(raw []byte) bool {
	high, highEnd := false, 0
	for _, at := range escape.FindAllSubmatchIndex(raw, -1) {
		code := uint64(0)
		if at[2] >= 0 {
			code, _ = strconv.ParseUint(string(raw[at[2]:at[3]]), 16, 32)
		}
		low := code >= 0xDC00 && code <= 0xDFFF
		if high && !(low && at[0] == highEnd) || !high && low {
			return true
		}
		high, highEnd = code >= 0xD800 && code <= 0xDBFF, at[1]
	}
	return high
}

// isKeyByTheGrammar is [a-z][a-z0-9_]*, written another way than the parser's.
func isKeyByTheGrammar(key string) bool {
	rest := strings.TrimLeft(key, "abcdefghijklmnopqrstuvwxyz")
	return rest != key && strings.Trim(key, "abcdefghijklmnopqrstuvwxyz0123456789_") == ""
}

// sameAsEncodingJSON says whether the parser's value is what encoding/json reads from the same bytes.
func sameAsEncodingJSON(mine, theirs any) bool {
	switch theirs := theirs.(type) {
	case json.Number:
		number, ok := mine.(uint64)
		return ok && strconv.FormatUint(number, 10) == string(theirs)
	case map[string]any:
		object, ok := mine.(map[string]any)
		if !ok || len(object) != len(theirs) {
			return false
		}
		for key, value := range theirs {
			if got, has := object[key]; !has || !sameAsEncodingJSON(got, value) {
				return false
			}
		}
		return true
	case []any:
		list, ok := mine.([]any)
		if !ok || len(list) != len(theirs) {
			return false
		}
		for i := range theirs {
			if !sameAsEncodingJSON(list[i], theirs[i]) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(mine, theirs)
	}
}

// checkAgainstEncodingJSON holds the parser's answer on raw against the second reading: what it takes is JSON that
// the second reading finds no fault in and that encoding/json reads to the same value; what it refuses, the second
// reading has a reason to refuse.
func checkAgainstEncodingJSON(t *testing.T, raw []byte) {
	t.Helper()
	value, err := parseJSON(raw)
	reason := reasonToRefuse(raw)
	if err != nil {
		if !errors.Is(err, ErrFormat) {
			t.Fatalf("%q: an error of another kind: %v", raw, err)
		}
		if reason == "" {
			t.Fatalf("%q: refused (%v), and nothing in FORMAT.md §4 refuses it", raw, err)
		}
		return
	}
	if reason != "" {
		t.Fatalf("%q: TAKEN, and FORMAT.md §4 refuses it: %s", raw, reason)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var theirs any
	if err := dec.Decode(&theirs); err != nil {
		t.Fatalf("%q: taken, and encoding/json says %v", raw, err)
	}
	if !sameAsEncodingJSON(value, theirs) {
		t.Fatalf("%q: read as %#v, encoding/json reads %#v", raw, value, theirs)
	}
	// and the records' reader, which walks the same bytes an array's value at a time, answers as the parser does
	if _, isList := value.([]any); isList {
		if _, err := ParseEntries(raw); err != nil && !strings.Contains(err.Error(), "record ") {
			t.Fatalf("%q: an array the parser takes, and the records' reader says %v", raw, err)
		}
	}
}

// jsonSeeds is the files of the server's vectors and the cases of the tests above.
func jsonSeeds(t testing.TB) [][]byte {
	var seeds [][]byte
	for _, pattern := range []string{"testdata/vectors/basic/expected/*.json", "testdata/vectors/refuse/*.json"} {
		paths, err := filepath.Glob(pattern)
		if err != nil || len(paths) == 0 {
			t.Fatalf("%s: %v, %d files", pattern, err, len(paths))
		}
		for _, path := range paths {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			seeds = append(seeds, raw)
		}
	}
	for _, c := range refusedJSON {
		seeds = append(seeds, []byte(c.raw))
	}
	for _, raw := range []string{
		`{"a":[1,0,9007199254740992,"xé😀\n",true,false,null],"b_2":{}}`, "\n { \"a\" : 1 }", `"😀"`, `"�"`,
		`{"a":1}`, `[{"a":{"b":[[]]}}]`, manifestJSON(nil), timestampJSON(nil), "[" + entryJSON(nil) + "]",
	} {
		seeds = append(seeds, []byte(raw))
	}
	return seeds
}

func TestStrictJSONAgainstEncodingJSON(t *testing.T) {
	seeds := jsonSeeds(t)
	for _, raw := range seeds {
		checkAgainstEncodingJSON(t, raw)
		// and with every byte of it changed a little, cut there, and doubled there
		if len(raw) > 600 {
			continue
		}
		for i := range raw {
			for _, change := range []byte{1, 0x20, 0x80} {
				changed := bytes.Clone(raw)
				changed[i] ^= change
				checkAgainstEncodingJSON(t, changed)
			}
			checkAgainstEncodingJSON(t, raw[:i])
			checkAgainstEncodingJSON(t, append(bytes.Clone(raw[:i+1]), raw[i:]...))
		}
	}
}

// go test -fuzz FuzzStrictJSON ./nikorules
func FuzzStrictJSON(f *testing.F) {
	for _, raw := range jsonSeeds(f) {
		f.Add(raw)
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		checkAgainstEncodingJSON(t, raw)
	})
}
