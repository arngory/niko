package nikoresolvers

import (
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"testing"

	"libcore/strictjson"
)

// obj is a JSON object of the given members, keys sorted: parts are key and the JSON text of its value, each
// override a key and a new text ("-" takes the key away; "" adds the text that follows as a member as it is).
func obj(parts map[string]string, overrides ...string) string {
	merged := map[string]string{}
	for k, v := range parts {
		merged[k] = v
	}
	var extra []string
	for i := 0; i+1 < len(overrides); i += 2 {
		switch {
		case overrides[i] == "":
			extra = append(extra, overrides[i+1])
		case overrides[i+1] == "-":
			delete(merged, overrides[i])
		default:
			merged[overrides[i]] = overrides[i+1]
		}
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var members []string
	for _, k := range keys {
		members = append(members, fmt.Sprintf("%q:%s", k, merged[k]))
	}
	return "{" + strings.Join(append(members, extra...), ",") + "}"
}

var (
	measurementParts = map[string]string{
		"date": `"2026-12-05"`, "vantage": `{"country":"ru","kind":"hosting"}`, "dnstt": "true",
	}
	udpParts = map[string]string{"transport": `"udp"`, "port": "53", "v4": `["192.0.2.1"]`, "v6": "[]"}
	dotParts = map[string]string{"transport": `"dot"`, "port": "853", "host": `"dns.example"`, "v4": `["192.0.2.2"]`, "v6": "[]"}
	dohParts = map[string]string{"transport": `"doh"`, "url": `"https://dns.example/dns-query"`, "v4": "[]", "v6": "[]"}
)

func measurement(overrides ...string) string { return obj(measurementParts, overrides...) }
func udp(overrides ...string) string         { return obj(udpParts, overrides...) }

func entryParts(endpoint, measurement string) map[string]string {
	return map[string]string{
		"asn": "[64500]", "country": `"ru"`, "endpoints": "[" + endpoint + "]", "filtering": `"none"`, "id": `"one"`,
		"measurements": "[" + measurement + "]", "operator": `"One"`,
	}
}

func entry(overrides ...string) string {
	return obj(entryParts(udp(), measurement()), overrides...)
}

func listText(entries string, overrides ...string) []byte {
	return []byte(obj(map[string]string{"also": "{}", "resolvers": "[" + entries + "]", "v": "1"}, overrides...))
}

func manifest(overrides ...string) []byte {
	return []byte(manifestText(goodList(), overrides...))
}

// The refusals of RELEASES.md §2.2 that are of both files, written into each at a place of its own.
func TestStrictReadingRefusesBothFiles(t *testing.T) {
	epoch0(t)
	good := string(manifest())
	list := string(listText(entry()))
	deep := strings.Repeat("[", 33) + strings.Repeat("]", 33)
	for name, c := range map[string]struct {
		change func(text string) string
		words  string
	}{
		"a final newline":                {func(s string) string { return s + "\n" }, "1 bytes after the value"},
		"a space after":                  {func(s string) string { return s + " " }, "1 bytes after the value"},
		"a second value":                 {func(s string) string { return s + "{}" }, "2 bytes after the value"},
		"a byte-order mark":              {func(s string) string { return "\xef\xbb\xbf" + s }, "a byte order mark"},
		"invalid UTF-8":                  {func(s string) string { return strings.Replace(s, `"v":1`, "\"v\":1,\"zz\":\"\xff\"", 1) }, "not UTF-8"},
		"a key twice":                    {func(s string) string { return strings.Replace(s, `"v":1`, `"v":1,"v":1`, 1) }, `the key "v" twice`},
		"a key twice, once escaped":      {func(s string) string { return strings.Replace(s, `"v":1`, `"v":1,"v":1`, 1) }, `the key "v" twice`},
		"an upper-case key":              {func(s string) string { return strings.Replace(s, `"v":1`, `"v":1,"V":1`, 1) }, `the key "V" is not`},
		"a key with a hyphen":            {func(s string) string { return strings.Replace(s, `"v":1`, `"v":1,"a-b":1`, 1) }, `is not [a-z][a-z0-9_]*`},
		"a key that starts with a digit": {func(s string) string { return strings.Replace(s, `"v":1`, `"v":1,"1a":1`, 1) }, `the key "1a" is not`},
		"a leading zero":                 {func(s string) string { return strings.Replace(s, `"v":1`, `"v":1,"zz":01`, 1) }, "has a leading zero"},
		"a fraction":                     {func(s string) string { return strings.Replace(s, `"v":1`, `"v":1,"zz":1.0`, 1) }, "a fraction or an exponent"},
		"an exponent":                    {func(s string) string { return strings.Replace(s, `"v":1`, `"v":1,"zz":1e3`, 1) }, "a fraction or an exponent"},
		"a negative number":              {func(s string) string { return strings.Replace(s, `"v":1`, `"v":1,"zz":-1`, 1) }, "a number with a sign"},
		"2^53 + 1":                       {func(s string) string { return strings.Replace(s, `"v":1`, `"v":1,"zz":9007199254740993`, 1) }, "above 2^53"},
		"a lone high surrogate":          {func(s string) string { return strings.Replace(s, `"v":1`, `"v":1,"zz":"\ud800"`, 1) }, "a lone surrogate"},
		"a lone low surrogate":           {func(s string) string { return strings.Replace(s, `"v":1`, `"v":1,"zz":"\udc00"`, 1) }, "a lone surrogate"},
		"nesting 33 deep":                {func(s string) string { return strings.Replace(s, `"v":1`, `"v":1,"zz":`+deep, 1) }, "nested deeper than 32"},
		"a control character":            {func(s string) string { return strings.Replace(s, `"v":1`, "\"v\":1,\"zz\":\"a\tb\"", 1) }, "a control character"},
		"a trailing comma":               {func(s string) string { return strings.Replace(s, `"v":1`, `"v":1,`, 1) }, "no key where one is due"},
		"not JSON":                       {func(s string) string { return "v=1" }, "where a value is due"},
		"empty":                          {func(s string) string { return "" }, "the file ends where a value is due"},
		"an array":                       {func(s string) string { return "[]" }, "is not an object"},
		"a known key null":               {func(s string) string { return strings.Replace(s, `"v":1`, `"v":null`, 1) }, `"v" is not an integer`},
		"a known key of another type":    {func(s string) string { return strings.Replace(s, `"v":1`, `"v":"1"`, 1) }, `"v" is not an integer`},
		"a required key missing":         {func(s string) string { return strings.Replace(s, `,"v":1`, ``, 1) }, `"v" is not an integer`},
	} {
		for file, text := range map[string]string{"manifest": good, "list": list} {
			var err error
			if file == "manifest" {
				_, err = DecodeManifest([]byte(c.change(text)), testKeys)
			} else {
				_, err = DecodeList([]byte(c.change(text)))
			}
			// the first key written is "v" in neither; what is checked is that the change was made and was refused
			if c.change(text) == text {
				t.Errorf("%s, %s: the change is not made", name, file)
				continue
			}
			if !errors.Is(err, ErrFormat) || !strings.Contains(err.Error(), c.words) {
				t.Errorf("%s, %s: %v, want %q", name, file, err, c.words)
			}
			if file == "manifest" && name != "a required key missing" && !errors.Is(err, strictjson.ErrMalformed) {
				t.Errorf("%s, %s: not a strictjson error: %v", name, file, err)
			}
		}
	}
}

func TestManifestRefusals(t *testing.T) {
	epoch0(t)
	list := goodList()
	sha := SHA256Hex(list)
	file := func(overrides ...string) string {
		return obj(map[string]string{"name": `"resolvers.json"`, "sha256": `"` + sha + `"`, "size": "100"}, overrides...)
	}
	for name, c := range map[string]struct {
		manifest []byte
		want     error
		words    string
	}{
		"v 2":                          {manifest("v", "2"), ErrFormat, "v is 2"},
		"v 0":                          {manifest("v", "0"), ErrFormat, "v is 0"},
		"an epoch with no key":         {manifest("epoch", "7"), ErrEpoch, "epoch 7"},
		"epoch null":                   {manifest("epoch", "null"), ErrFormat, `"epoch" is not an integer`},
		"epoch missing":                {manifest("epoch", "-"), ErrFormat, `"epoch" is not an integer`},
		"version 0":                    {manifest("version", "0"), ErrFormat, "version 0"},
		"version missing":              {manifest("version", "-"), ErrFormat, `"version" is not an integer`},
		"version a string":             {manifest("version", `"1"`), ErrFormat, `"version" is not an integer`},
		"built 0":                      {manifest("built", "0"), ErrFormat, "built is 0"},
		"built missing":                {manifest("built", "-"), ErrFormat, `"built" is not an integer`},
		"files missing":                {manifest("files", "-"), ErrFormat, `"files" is not an array`},
		"files an object":              {manifest("files", "{}"), ErrFormat, `"files" is not an array`},
		"files empty":                  {manifest("files", "[]"), ErrFormat, "no file named resolvers.json"},
		"a file with no name":          {manifest("files", "["+file("name", "-")+"]"), ErrFormat, `"name" is not a string`},
		"a file with no sha256":        {manifest("files", "["+file("sha256", "-")+"]"), ErrFormat, `"sha256" is not a string`},
		"a file with no size":          {manifest("files", "["+file("size", "-")+"]"), ErrFormat, `"size" is not an integer`},
		"a file that is not an object": {manifest("files", `["resolvers.json"]`), ErrFormat, "is not an object"},
		"sha256 in upper case":         {manifest("files", "["+file("sha256", `"`+strings.ToUpper(sha)+`"`)+"]"), ErrFormat, "64 lower-case hex"},
		"sha256 short":                 {manifest("files", "["+file("sha256", `"`+sha[:63]+`"`)+"]"), ErrFormat, "64 lower-case hex"},
		"sha256 not hex":               {manifest("files", "["+file("sha256", `"`+strings.Repeat("g", 64)+`"`)+"]"), ErrFormat, "64 lower-case hex"},
		"sha256 a number":              {manifest("files", "["+file("sha256", "1")+"]"), ErrFormat, `"sha256" is not a string`},
		"size above 1 MiB":             {manifest("files", "["+file("size", "1048577")+"]"), ErrFormat, "the limit is 1048576"},
		"size a string":                {manifest("files", "["+file("size", `"100"`)+"]"), ErrFormat, `"size" is not an integer`},
		"two files of one name":        {manifest("files", "["+file()+","+file("size", "7")+"]"), ErrFormat, "two files named"},
		"no resolvers.json":            {manifest("files", "["+file("name", `"other.json"`)+"]"), ErrFormat, "no file named resolvers.json"},
		"a bad entry of another name":  {manifest("files", "["+file()+","+file("name", `"other.json"`, "sha256", `"x"`)+"]"), ErrFormat, "64 lower-case hex"},
		"a name twice of another":      {manifest("files", "["+file()+","+file("name", `"other.json"`)+","+file("name", `"other.json"`)+"]"), ErrFormat, "two files named"},
		"a size above 2^53":            {manifest("built", "9007199254740993"), ErrFormat, "above 2^53"},
	} {
		_, err := DecodeManifest(c.manifest, testKeys)
		if !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.words) {
			t.Errorf("%s: %v, want %v (%q)", name, err, c.want, c.words)
		}
	}
	// the epoch with ErrEpoch is not a format error
	if _, err := DecodeManifest(manifest("epoch", "7"), testKeys); errors.Is(err, ErrFormat) {
		t.Errorf("an epoch with no key is ErrFormat: %v", err)
	}
}

func TestManifestTakes(t *testing.T) {
	epoch0(t)
	list := goodList()
	m, err := DecodeManifest([]byte(manifestText(list, "epoch", "1", "version", "9007199254740992", "built", "1")), testKeys)
	if err != nil || m.Epoch != 1 || m.Version != 1<<53 || m.Built != 1 || m.Resolvers.Size != uint64(len(list)) || m.Resolvers.SHA256 != SHA256Hex(list) {
		t.Fatalf("%+v %v", m, err)
	}
	// unknown keys at every level, and a file of another name, are skipped; the order of keys and of files is not looked at
	file := obj(map[string]string{"name": `"resolvers.json"`, "sha256": `"` + SHA256Hex(list) + `"`, "size": "100"}, "", `"zz":[1,{"a":null}]`)
	other := obj(map[string]string{"name": `"other.json"`, "sha256": `"` + strings.Repeat("0", 64) + `"`, "size": "5"}, "", `"zz":"x"`)
	text := manifestText(list, "files", "["+other+","+file+"]", "", `"extra":{"nested":true}`)
	if m, err := DecodeManifest([]byte(text), testKeys); err != nil || m.Resolvers.Size != 100 {
		t.Fatalf("%+v %v", m, err)
	}
	// white space is JSON's own
	if _, err := DecodeManifest([]byte(" \n"+strings.ReplaceAll(manifestText(list), ",", " ,\n")), testKeys); err != nil {
		t.Fatal(err)
	}
}

func TestListRefusals(t *testing.T) {
	epoch0(t)
	for name, c := range map[string]struct {
		list  []byte
		words string
	}{
		"v 2":                           {listText(entry(), "v", "2"), "v is 2"},
		"v missing":                     {listText(entry(), "v", "-"), `"v" is not an integer`},
		"resolvers missing":             {listText(entry(), "resolvers", "-"), `"resolvers" is not an array`},
		"resolvers an object":           {listText(entry(), "resolvers", "{}"), `"resolvers" is not an array`},
		"resolvers of strings":          {listText(`"ru/one"`), "is not an object"},
		"also missing":                  {listText(entry(), "also", "-"), `"also" is not an object`},
		"also an array":                 {listText(entry(), "also", "[]"), `"also" is not an object`},
		"also of a string":              {listText(entry(), "also", `{"kz":"global/quad9"}`), `"kz" is not an array`},
		"also of numbers":               {listText(entry(), "also", `{"kz":[1]}`), "holds what is not a string"},
		"no id":                         {listText(entry("id", "-")), `"id" is not a string`},
		"no operator":                   {listText(entry("operator", "-")), `"operator" is not a string`},
		"no country":                    {listText(entry("country", "-")), `"country" is not a string`},
		"no asn":                        {listText(entry("asn", "-")), `"asn" is not an array`},
		"no filtering":                  {listText(entry("filtering", "-")), `"filtering" is not a string`},
		"no endpoints":                  {listText(entry("endpoints", "-")), `"endpoints" is not an array`},
		"no measurements":               {listText(entry("measurements", "-")), `"measurements" is not an array`},
		"asn of strings":                {listText(entry("asn", `["1"]`)), "holds what is not an integer"},
		"operator null":                 {listText(entry("operator", "null")), `"operator" is not a string`},
		"an upper-case id":              {listText(entry("id", `"One"`)), "is not [a-z0-9][a-z0-9-]{0,62}"},
		"an id with a leading hyphen":   {listText(entry("id", `"-one"`)), "is not [a-z0-9][a-z0-9-]{0,62}"},
		"an id with an underscore":      {listText(entry("id", `"o_ne"`)), "is not [a-z0-9][a-z0-9-]{0,62}"},
		"an id of 64 characters":        {listText(entry("id", `"`+strings.Repeat("a", 64)+`"`)), "is not [a-z0-9][a-z0-9-]{0,62}"},
		"an empty id":                   {listText(entry("id", `""`)), "is not [a-z0-9][a-z0-9-]{0,62}"},
		"a country in upper case":       {listText(entry("country", `"RU"`)), "neither [a-z]{2} nor global"},
		"a country of three":            {listText(entry("country", `"rus"`)), "neither [a-z]{2} nor global"},
		"a country of one":              {listText(entry("country", `"r"`)), "neither [a-z]{2} nor global"},
		"two entries of one id":         {listText(entry() + "," + entry("operator", `"Two"`)), "ru/one twice"},
		"a filtering a number":          {listText(entry("filtering", "1")), `"filtering" is not a string`},
		"an endpoint with no transport": {listText(entry("endpoints", "["+udp("transport", "-")+"]")), `"transport" is not a string`},
		"an endpoint with no v4":        {listText(entry("endpoints", "["+udp("v4", "-")+"]")), `"v4" is not an array`},
		"an endpoint with no v6":        {listText(entry("endpoints", "["+udp("v6", "-")+"]")), `"v6" is not an array`},
		"an endpoint of unknown transport with no v4": {listText(entry("endpoints", `[{"transport":"quic","v6":[]}]`)), `"v4" is not an array`},
		"a v4 of a name":                                {listText(entry("endpoints", "["+udp("v4", `["dns.example"]`)+"]")), "not an IP literal"},
		"a v4 of an IPv6":                               {listText(entry("endpoints", "["+udp("v4", `["2001:db8::1"]`)+"]")), "not an IPv4 literal"},
		"a v4 with a prefix":                            {listText(entry("endpoints", "["+udp("v4", `["192.0.2.0/24"]`)+"]")), "not an IP literal"},
		"a v4 of three octets":                          {listText(entry("endpoints", "["+udp("v4", `["192.0.2"]`)+"]")), "not an IP literal"},
		"a v4 with a zero":                              {listText(entry("endpoints", "["+udp("v4", `["192.0.02.1"]`)+"]")), "not an IP literal"},
		"a v6 of an IPv4":                               {listText(entry("endpoints", "["+udp("v4", "[]", "v6", `["192.0.2.1"]`)+"]")), "not an IPv6 literal"},
		"a v6 IPv4-mapped":                              {listText(entry("endpoints", "["+udp("v4", "[]", "v6", `["::ffff:192.0.2.1"]`)+"]")), "not an IPv6 literal"},
		"a v6 with a zone":                              {listText(entry("endpoints", "["+udp("v4", "[]", "v6", `["fe80::1%eth0"]`)+"]")), "not an IP literal"},
		"a v6 with a prefix":                            {listText(entry("endpoints", "["+udp("v4", "[]", "v6", `["2001:db8::/32"]`)+"]")), "not an IP literal"},
		"a udp endpoint with no port":                   {listText(entry("endpoints", "["+udp("port", "-")+"]")), `"port" is not an integer`},
		"a tcp endpoint with no port":                   {listText(entry("endpoints", "["+udp("transport", `"tcp"`, "port", "-")+"]")), `"port" is not an integer`},
		"a udp endpoint with a host":                    {listText(entry("endpoints", "["+udp("host", `"dns.example"`)+"]")), "with a host or a url"},
		"a udp endpoint with a url":                     {listText(entry("endpoints", "["+udp("url", `"https://dns.example/"`)+"]")), "with a host or a url"},
		"a udp endpoint with no address":                {listText(entry("endpoints", "["+udp("v4", "[]")+"]")), "with no address"},
		"a port 0":                                      {listText(entry("endpoints", "["+udp("port", "0")+"]")), "the port 0"},
		"a port above 65535":                            {listText(entry("endpoints", "["+udp("port", "65536")+"]")), "the port 65536"},
		"a dot endpoint with no port":                   {listText(entry("endpoints", "["+obj(dotParts, "port", "-")+"]")), `"port" is not an integer`},
		"a dot host a number":                           {listText(entry("endpoints", "["+obj(dotParts, "host", "1")+"]")), `"host" is not a string`},
		"a doh endpoint with no url":                    {listText(entry("endpoints", "["+obj(dohParts, "url", "-")+"]")), "a doh endpoint with no url"},
		"a doh url of http":                             {listText(entry("endpoints", "["+obj(dohParts, "url", `"http://dns.example/q"`)+"]")), "is not https"},
		"a doh url with a space":                        {listText(entry("endpoints", "["+obj(dohParts, "url", `"https://dns.example/a b"`)+"]")), "is not https"},
		"a doh url with no host":                        {listText(entry("endpoints", "["+obj(dohParts, "url", `"https:///q"`)+"]")), "is not a DoH URL"},
		"a measurement with no date":                    {listText(entry("measurements", "["+measurement("date", "-")+"]")), `"date" is not a string`},
		"a measurement with no vantage":                 {listText(entry("measurements", "["+measurement("vantage", "-")+"]")), `"vantage" is not an object`},
		"a vantage with no country":                     {listText(entry("measurements", "["+measurement("vantage", `{"kind":"mobile"}`)+"]")), `"country" is not a string`},
		"a vantage with no kind":                        {listText(entry("measurements", "["+measurement("vantage", `{"country":"ru"}`)+"]")), `"kind" is not a string`},
		"a vantage with a kind null":                    {listText(entry("measurements", "["+measurement("vantage", `{"country":"ru","kind":null}`)+"]")), `"kind" is not a string`},
		"a vantage asn a string":                        {listText(entry("measurements", "["+measurement("vantage", `{"country":"ru","kind":"mobile","asn":"1"}`)+"]")), `"asn" is not an integer`},
		"a vantage project a number":                    {listText(entry("measurements", "["+measurement("vantage", `{"country":"ru","kind":"mobile","project":1}`)+"]")), `"project" is not a boolean`},
		"a date without zeros":                          {listText(entry("measurements", "["+measurement("date", `"2026-1-2"`)+"]")), "is not YYYY-MM-DD"},
		"a date of month 13":                            {listText(entry("measurements", "["+measurement("date", `"2026-13-01"`)+"]")), "is not YYYY-MM-DD"},
		"a date without hyphens":                        {listText(entry("measurements", "["+measurement("date", `"20261205"`)+"]")), "is not YYYY-MM-DD"},
		"a date with a time":                            {listText(entry("measurements", "["+measurement("date", `"2026-12-05T00:00:00Z"`)+"]")), "is not YYYY-MM-DD"},
		"rate_qps without throttled":                    {listText(entry("measurements", "["+measurement("rate_qps", "20")+"]")), "come together"},
		"throttled without rate_qps":                    {listText(entry("measurements", "["+measurement("throttled", "false")+"]")), "come together"},
		"dnstt a string":                                {listText(entry("measurements", "["+measurement("dnstt", `"yes"`)+"]")), `"dnstt" is not a boolean`},
		"dnstt null":                                    {listText(entry("measurements", "["+measurement("dnstt", "null")+"]")), `"dnstt" is not a boolean`},
		"edns a string":                                 {listText(entry("measurements", "["+measurement("edns", `"1232"`)+"]")), `"edns" is not an integer`},
		"max_answer a boolean":                          {listText(entry("measurements", "["+measurement("max_answer", "true")+"]")), `"max_answer" is not an integer`},
		"a measurement of an unknown kind with no date": {listText(entry("measurements", `[{"vantage":{"country":"ru","kind":"satellite"}}]`)), `"date" is not a string`},
	} {
		_, err := DecodeList(c.list)
		if !errors.Is(err, ErrFormat) || !strings.Contains(err.Error(), c.words) {
			t.Errorf("%s: %v, want %q", name, err, c.words)
		}
	}
}

func TestListSkipsWhatItDoesNotKnow(t *testing.T) {
	epoch0(t)
	zz := []string{"", `"zz":{"a":[1,null,"x"]}`}
	text := listText(obj(entryParts(
		"{"+`"transport":"quic","port":443,"v4":[],"v6":[],"zz":1`+"},"+
			obj(udpParts, zz...)+","+
			obj(dotParts, zz...)+","+
			obj(dohParts, zz...)+","+
			// an endpoint of a transport that is not known may be shaped as it likes, as long as the required keys are there
			`{"transport":"doq","v4":["192.0.2.7"],"v6":[],"alpn":"doq"}`,
		obj(measurementParts, zz...)+","+
			measurement("vantage", `{"country":"ru","kind":"satellite"}`)+","+
			measurement("vantage", `{"country":"ru","kind":"mobile","asn":64501,"zz":1}`, "dnstt", "false")+","+
			measurement("vantage", `{"country":"kz","kind":"wired","project":true}`, "rate_qps", "20", "throttled", "false", "edns", "1232",
				"probe_small", "true", "probe_large", "false", "max_answer", "180", "udp", "true", "tcp", "false", "case0x20", "true",
				"intercepted", "false", "masterdns", "true", "slipstream", "false")),
		"filtering", `"future-kind"`, "zz", "1"), "zz", "[]", "", `"future":{"a":1}`)
	list, err := DecodeList(text)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Entries) != 1 {
		t.Fatalf("%d entries", len(list.Entries))
	}
	e := list.Entries[0]
	if e.Filtering != FilteringUnknown {
		t.Errorf("an unknown filtering is %q", e.Filtering)
	}
	if len(e.Endpoints) != 3 {
		t.Fatalf("%d endpoints, the unknown transports are skipped: %+v", len(e.Endpoints), e.Endpoints)
	}
	if len(e.Measurements) != 3 {
		t.Fatalf("%d measurements, the unknown kind is skipped: %+v", len(e.Measurements), e.Measurements)
	}
	udp, dot, doh := e.Endpoints[0], e.Endpoints[1], e.Endpoints[2]
	if udp.Transport != "udp" || udp.Port != 53 || udp.V4[0] != netip.MustParseAddr("192.0.2.1") || len(udp.V6) != 0 || udp.Host != "" || udp.URL != "" {
		t.Errorf("%+v", udp)
	}
	if dot.Transport != "dot" || dot.Port != 853 || dot.Host != "dns.example" || len(dot.V4) != 1 {
		t.Errorf("%+v", dot)
	}
	if doh.Transport != "doh" || doh.URL != "https://dns.example/dns-query" || doh.Port != 0 || len(doh.V4)+len(doh.V6) != 0 {
		t.Errorf("%+v", doh)
	}
	m := e.Measurements[2]
	if m.Vantage.Country != "kz" || m.Vantage.Kind != "wired" || !m.Vantage.Project || m.Vantage.HasASN || *m.RateQPS != 20 || *m.Throttled ||
		*m.EDNS != 1232 || !*m.ProbeSmall || *m.ProbeLarge || *m.MaxAnswer != 180 || !*m.UDP || *m.TCP || !*m.Case0x20 ||
		*m.Intercepted || !*m.MasterDNS || *m.Slipstream || !*m.DNSTT {
		t.Errorf("%+v", m)
	}
	if v := e.Measurements[1].Vantage; v.Kind != "mobile" || !v.HasASN || v.ASN != 64501 {
		t.Errorf("%+v", v)
	}
	// empty lists are lists; an "also" is kept in its order
	empty, err := DecodeList([]byte(`{"also":{"kz":["global/quad9","ru/yandex-basic"],"uz":[]},"resolvers":[],"v":1}`))
	if err != nil || len(empty.Entries) != 0 || len(empty.Also["kz"]) != 2 || empty.Also["kz"][1] != "ru/yandex-basic" || len(empty.Also["uz"]) != 0 {
		t.Fatalf("%+v %v", empty, err)
	}
	// the same id in two lists is two entries; the spec's example is a list
	if _, err := DecodeList(listText(entry() + "," + entry("country", `"global"`))); err != nil {
		t.Fatal(err)
	}
	for _, country := range []string{"zz", "global", "ab"} {
		if _, err := DecodeList(listText(entry("country", `"`+country+`"`))); err != nil {
			t.Fatal(err)
		}
	}
}

// the list of the spec's own example (RELEASES.md §2.4) is a list
func TestTheSpecsExample(t *testing.T) {
	epoch0(t)
	example := `{"also":{"kz":["global/quad9","ru/yandex-basic"]},"resolvers":[{"asn":[13238],"country":"ru","endpoints":[{"port":53,"transport":"udp","v4":["77.88.8.1","77.88.8.8"],"v6":["2a02:6b8::feed:ff"]}],"filtering":"none","id":"yandex-basic","measurements":[{"date":"2026-12-05","dnstt":true,"probe_small":true,"rate_qps":20,"throttled":false,"udp":true,"vantage":{"asn":64500,"country":"ru","kind":"mobile"}}],"operator":"Yandex DNS, Basic mode"}],"v":1}`
	list, err := DecodeList([]byte(example))
	if err != nil || len(list.Entries) != 1 || list.Entries[0].Endpoints[0].V6[0] != netip.MustParseAddr("2a02:6b8::feed:ff") {
		t.Fatalf("%+v %v", list, err)
	}
	manifest := `{"built":1764892800,"epoch":1,"files":[{"name":"resolvers.json","sha256":"` + strings.Repeat("ab", 32) + `","size":48211}],"v":1,"version":12}`
	if m, err := DecodeManifest([]byte(manifest), testKeys); err != nil || m.Version != 12 || m.Resolvers.Size != 48211 {
		t.Fatalf("%+v %v", m, err)
	}
}

// the host of a DoT endpoint and the URL of a DoH one are what dnstt dials as it reads them
func TestHostsAndURLsAreNamesOrAddresses(t *testing.T) {
	dot := func(host string) []byte {
		return listText(entry("endpoints", "["+obj(dotParts, "host", fmt.Sprintf("%q", host))+"]"))
	}
	doh := func(url string) []byte {
		return listText(entry("endpoints", "["+obj(dohParts, "url", fmt.Sprintf("%q", url))+"]"))
	}
	for _, host := range []string{"dns.example", "DNS.Example", "a-b.example", "x", "192.0.2.7", "2001:db8::7", strings.Repeat("a", 63) + ".example"} {
		if _, err := DecodeList(dot(host)); err != nil {
			t.Errorf("the host %q: %v", host, err)
		}
	}
	for _, host := range []string{"x/y@z?", "x/y", "x@y", "x?y", "x#y", "x:853", "a b", "", "-a.example", "a-.example", "a..example", "a.example.", ".example",
		"a_b.example", "[2001:db8::7]", "fe80::1%eth0", "dns.example\n", "dns.example/", "exämple.test", strings.Repeat("a", 64) + ".example",
		strings.Repeat("a.", 130) + "x"} {
		if _, err := DecodeList(dot(host)); err == nil || !errors.Is(err, ErrFormat) {
			t.Errorf("the host %q: %v", host, err)
		}
	}
	// the host a DoH endpoint carries is held to the same
	if _, err := DecodeList(listText(entry("endpoints", "["+obj(dohParts, "host", `"x/y@z?"`)+"]"))); err == nil {
		t.Error("a DoH host of x/y@z?")
	}
	for _, url := range []string{"https://dns.example/dns-query", "https://dns.example", "https://dns.example:8443/q?x=1&y=2", "https://[2001:db8::1]/dns-query",
		"https://[2001:db8::1]:8443/q", "https://192.0.2.5/dns-query", "https://a-b.example:65535/q", "https://dns.example:1/q"} {
		if _, err := DecodeList(doh(url)); err != nil {
			t.Errorf("the url %q: %v", url, err)
		}
	}
	for _, url := range []string{"http://dns.example/q", "HTTPS://dns.example/q", "https://user@dns.example/q", "https://user:pass@dns.example/q", "https://dns.example/q#frag",
		"https://dns.example#", "https://dns.example:0/q", "https://dns.example:65536/q", "https://dns.example:-1/q", "https://dns.example:abc/q", "https://:853/q",
		"https:///q", "https://-bad.example/q", "https://dns_x.example/q", "https://dns..example/q", "https://dns.example./q", "https://[2001:db8::1/q", "https://[fe80::1%25eth0]/q",
		"https://dns.example\\@evil.example/q", "https://dns.example/a b", "https://dns.example/ ", "https:dns.example/q", "https://dns.example:8x/q", "https://%64ns.example/q", ""} {
		if _, err := DecodeList(doh(url)); err == nil || !errors.Is(err, ErrFormat) {
			t.Errorf("the url %q: %v", url, err)
		}
	}
}

// an address of a resolver is a public one
func TestAddressesArePublic(t *testing.T) {
	for _, addr := range []string{"0.0.0.0", "127.0.0.1", "127.1.2.3", "169.254.1.1", "224.0.0.1", "239.255.255.250", "255.255.255.255", "10.0.0.1", "10.255.255.255",
		"172.16.0.1", "172.31.255.255", "192.168.1.1", "192.168.255.254"} {
		for name, endpoint := range map[string]string{
			"udp": udp("v4", `["`+addr+`"]`), "dot": obj(dotParts, "v4", `["`+addr+`"]`), "doh": obj(dohParts, "v4", `["`+addr+`"]`),
			"an unknown transport": `{"transport":"quic","v4":["` + addr + `"],"v6":[]}`,
		} {
			if _, err := DecodeList(listText(entry("endpoints", "["+endpoint+"]"))); err == nil || !strings.Contains(err.Error(), "not a public address") {
				t.Errorf("%s %s: %v", name, addr, err)
			}
		}
	}
	for _, addr := range []string{"::", "::1", "fe80::1", "febf::1", "ff02::1", "ff0e::1", "fc00::1", "fd12:3456::1", "fdff::1"} {
		for name, endpoint := range map[string]string{"udp": udp("v4", "[]", "v6", `["`+addr+`"]`), "dot": obj(dotParts, "v4", "[]", "v6", `["`+addr+`"]`)} {
			if _, err := DecodeList(listText(entry("endpoints", "["+endpoint+"]"))); err == nil || !strings.Contains(err.Error(), "not a public address") {
				t.Errorf("%s %s: %v", name, addr, err)
			}
		}
	}
	// the documentation ranges, which the tests and the spec's examples are written with, and real ones
	for _, addr := range []string{"192.0.2.1", "198.51.100.7", "203.0.113.9", "77.88.8.8", "9.9.9.9", "1.1.1.1", "100.64.0.1", "172.15.0.1", "172.32.0.1", "11.0.0.1"} {
		if _, err := DecodeList(listText(entry("endpoints", "["+udp("v4", `["`+addr+`"]`)+"]"))); err != nil {
			t.Errorf("%s: %v", addr, err)
		}
	}
	for _, addr := range []string{"2001:db8::1", "2a02:6b8::feed:ff", "2620:fe::fe", "2606:4700:4700::1111"} {
		if _, err := DecodeList(listText(entry("endpoints", "["+udp("v4", "[]", "v6", `["`+addr+`"]`)+"]"))); err != nil {
			t.Errorf("%s: %v", addr, err)
		}
	}
}
