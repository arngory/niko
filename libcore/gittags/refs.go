package gittags

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The caps of RELEASES.md §1.1, "the same for both" protocols.
const (
	// DefaultMaxAnswer bounds an answer: longer, or cut off before its final flush, and the check did not complete.
	DefaultMaxAnswer int64 = 64 << 20
	// DefaultMaxTags is how many canonical tags above the held version are kept, the highest first.
	DefaultMaxTags = 4096
	// DefaultMaxFalseNames is how many false names are alarm lines of their own; the rest are one line.
	DefaultMaxFalseNames = 8
	// DefaultMaxRefName is how long a ref name may be before it is cut (and is not canonical).
	DefaultMaxRefName = 256
	// MaxNumber is the largest epoch and version of a tag's name: 2^53.
	MaxNumber uint64 = 1 << 53

	// the longest pkt-line git writes or reads (LARGE_PACKET_MAX)
	maxPktLine = 65520
)

// Limits are the caps of a listing; a zero field is its Default.
type Limits struct {
	MaxAnswer     int64
	MaxTags       int
	MaxFalseNames int
	MaxRefName    int
}

func (l Limits) withDefaults() Limits {
	if l.MaxAnswer <= 0 {
		l.MaxAnswer = DefaultMaxAnswer
	}
	if l.MaxTags <= 0 {
		l.MaxTags = DefaultMaxTags
	}
	if l.MaxFalseNames <= 0 {
		l.MaxFalseNames = DefaultMaxFalseNames
	}
	if l.MaxRefName <= 0 {
		l.MaxRefName = DefaultMaxRefName
	}
	return l
}

// Version is the epoch and the number of a tag "<prefix><Epoch>.<N>"; versions order by epoch, then by N.
type Version struct {
	Epoch, N uint64
}

// Less says whether v is below w.
func (v Version) Less(w Version) bool {
	return v.Epoch < w.Epoch || v.Epoch == w.Epoch && v.N < w.N
}

// Tag is a canonical tag: its name without refs/tags/ ("r1.12"), the version the name says and the commit to read the
// release at: the peeled SHA of an annotated tag, the tag's own of a lightweight one.
type Tag struct {
	Name string
	Version
	Commit string
}

// Query says which tags to list.
type Query struct {
	// Prefix is what a tag's name starts with before the epoch: "r" for niko-resolvers, "m" for niko-routes.
	Prefix string
	// Epochs are the epochs the reader takes, each asked for by a ref-prefix; the tags of any other epoch are not
	// looked at, which is what lets a reader of v0 pass over the rest of the repository's refs.
	Epochs []uint64
	// Held is the version the reader holds; a canonical tag at or below it is not wanted and not counted.
	Held Version
	// Refs are other refs to read, by their full names ("refs/heads/timestamp-e1"): niko-routes' freshness branch, for
	// the reader of rules-v1. Each is asked for by a ref-prefix and matched exactly; Result.Refs has their commits.
	Refs []string
	// Limits are the caps; the zero value is the caps of RELEASES.md §1.1.
	Limits Limits
}

// Result is what a listing found.
type Result struct {
	// Tags are the canonical tags above Query.Held, the highest first, at most Limits.MaxTags of them.
	Tags []Tag
	// Alarms are lines for the diagnostics: false tag names (a name under a ref-prefix that is not canonical: leading
	// zeros, not a number, over 256 bytes), and the tags past the cap that were only counted. They never take
	// anything away from the list the reader holds.
	Alarms []string
	// Refs are the refs of Query.Refs that the repository has, by name, to the object each names.
	Refs map[string]string
	// Protocol is the git protocol the list came by: 2 (ls-refs) or 0 (the whole advertisement).
	Protocol int
	// Date is the Date header of the answer the list came from, the zero time when it has none or it does not read as
	// an HTTP date. Nothing in this package or in nikoresolvers uses it: it is for a reader that needs a reference
	// time (rules-v1's freshness), which the resolvers' releases have none of (RELEASES.md §3.2).
	Date time.Time
}

// List reads the tags of the query's epochs by protocol v2 and, when that fails, by v0 (the package comment). A
// failed or incomplete reading is an error and no Result: "the check did not complete".
func (s Source) List(ctx context.Context, q Query) (Result, error) {
	if err := s.validate(); err != nil {
		return Result{}, err
	}
	if q.Prefix == "" || strings.ContainsAny(q.Prefix, " \t\r\n/^~:?*[\\") {
		return Result{}, fmt.Errorf("gittags: %q is not a tag prefix", q.Prefix)
	}
	epochs := slices.Clone(q.Epochs)
	slices.Sort(epochs)
	epochs = slices.Compact(epochs)
	if len(epochs) == 0 && len(q.Refs) == 0 {
		return Result{}, nil
	}
	for _, name := range q.Refs {
		if !strings.HasPrefix(name, "refs/") || strings.ContainsAny(name, " \t\r\n") {
			return Result{}, fmt.Errorf("gittags: %q is not a ref's full name", name)
		}
	}
	q.Epochs = epochs
	q.Limits = q.Limits.withDefaults()
	result, err := s.listV2(ctx, q)
	if err == nil {
		return result, nil
	}
	// Not after GitHub's limits (a second request only spends them), not after the caller gave up, and not after an
	// answer over its cap (v0 is longer still).
	if errors.Is(err, ErrLimited) || errors.Is(err, ErrTooLarge) || ctx.Err() != nil {
		return Result{}, fmt.Errorf("protocol v2: %w", err)
	}
	result, v0err := s.listV0(ctx, q)
	if v0err != nil {
		return Result{}, fmt.Errorf("protocol v0: %w (protocol v2 had failed: %v)", v0err, err)
	}
	return result, nil
}

// listV2 is the ls-refs POST: the whole request, no GET before it.
func (s Source) listV2(ctx context.Context, q Query) (Result, error) {
	var body bytes.Buffer
	writePkt(&body, "command=ls-refs\n")
	body.WriteString("0001")
	writePkt(&body, "peel\n")
	for _, epoch := range q.Epochs {
		writePkt(&body, fmt.Sprintf("ref-prefix refs/tags/%s%d.\n", q.Prefix, epoch))
	}
	for _, name := range q.Refs {
		writePkt(&body, "ref-prefix "+name+"\n")
	}
	body.WriteString("0000")
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.gitBase()+"/"+s.Repository+".git/git-upload-pack", &body)
	if err != nil {
		return Result{}, err
	}
	request.Header.Set("Git-Protocol", "version=2")
	request.Header.Set("Content-Type", "application/x-git-upload-pack-request")
	request.Header.Set("Accept", "application/x-git-upload-pack-result")
	response, err := s.open(request, q.Limits.MaxAnswer)
	if err != nil {
		return Result{}, err
	}
	defer response.Body.Close()
	if err := mediaType(response, request, "application/x-git-upload-pack-result"); err != nil {
		return Result{}, err
	}
	pkts := newPktReader(response.Body, q.Limits.MaxAnswer)
	c := newCollector(q)
	for {
		kind, data, err := pkts.next()
		if err != nil {
			return Result{}, err
		}
		switch kind {
		case pktFlush:
			result, err := c.finish(2)
			result.Date = httpDate(response.Header)
			return result, err
		case pktData:
			if err := c.v2Line(data); err != nil {
				return Result{}, err
			}
		default:
			return Result{}, badAnswer("ls-refs: a pkt-line of kind %d before the end", kind)
		}
	}
}

// listV0 is the GET of info/refs: every ref of the repository, read as a stream.
func (s Source) listV0(ctx context.Context, q Query) (Result, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.gitBase()+"/"+s.Repository+".git/info/refs?service=git-upload-pack", nil)
	if err != nil {
		return Result{}, err
	}
	response, err := s.open(request, q.Limits.MaxAnswer)
	if err != nil {
		return Result{}, err
	}
	defer response.Body.Close()
	if err := mediaType(response, request, "application/x-git-upload-pack-advertisement"); err != nil {
		return Result{}, err
	}
	pkts := newPktReader(response.Body, q.Limits.MaxAnswer)
	// "# service=git-upload-pack", a flush (the smart-HTTP header), then the refs
	kind, data, err := pkts.next()
	if err != nil {
		return Result{}, err
	}
	if kind != pktData || strings.TrimSuffix(string(data), "\n") != "# service=git-upload-pack" {
		return Result{}, badAnswer("info/refs does not start with the service's line")
	}
	if kind, _, err = pkts.next(); err != nil {
		return Result{}, err
	} else if kind != pktFlush {
		return Result{}, badAnswer("info/refs: no flush after the service's line")
	}
	c := newCollector(q)
	for first := true; ; first = false {
		kind, data, err := pkts.next()
		if err != nil {
			return Result{}, err
		}
		switch kind {
		case pktFlush:
			result, err := c.finish(0)
			result.Date = httpDate(response.Header)
			return result, err
		case pktData:
			if first {
				if bytes.HasPrefix(data, []byte("version 2")) {
					return Result{}, badAnswer("info/refs answered in protocol v2 to a v0 request")
				}
				if bytes.HasPrefix(data, []byte("version 1")) {
					continue
				}
			}
			if err := c.v0Line(data, first); err != nil {
				return Result{}, err
			}
		default:
			return Result{}, badAnswer("info/refs: a pkt-line of kind %d before the end", kind)
		}
	}
}

// mediaType holds the answer's Content-Type to the one git's smart-HTTP gives: another (a page of a portal, the dumb
// protocol) is not a list of refs.
func mediaType(response *http.Response, request *http.Request, want string) error {
	got, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || got != want {
		return badAnswer("%s answered %q, not %s", request.URL.Path, response.Header.Get("Content-Type"), want)
	}
	return nil
}

// The kinds of pkt-line (git's gitprotocol-common(5), gitprotocol-v2(5)).
const (
	pktData  = iota
	pktFlush // 0000
	pktDelim // 0001
	pktEnd   // 0002, response-end
)

func writePkt(out *bytes.Buffer, text string) {
	fmt.Fprintf(out, "%04x%s", len(text)+4, text)
}

// pktReader reads pkt-lines from a body one at a time, counting its bytes against the cap.
type pktReader struct {
	r   *bufio.Reader
	buf [maxPktLine]byte
}

// capReader reads at most max bytes of r; one byte more is ErrTooLarge, so that an answer of exactly max is whole.
type capReader struct {
	r    io.Reader
	left int64
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.left < 0 {
		return 0, fmt.Errorf("%w: an answer of more than the limit", ErrTooLarge)
	}
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	if c.left < 0 {
		return n, fmt.Errorf("%w: an answer of more than the limit", ErrTooLarge)
	}
	return n, err
}

func newPktReader(body io.Reader, max int64) *pktReader {
	return &pktReader{r: bufio.NewReaderSize(&capReader{r: body, left: max}, 32<<10)}
}

// next is the next pkt-line: its kind and, for data, its payload, valid until the next call. A length that is none
// of the special packets and not 4 … 65520 is an error, and a body that ends inside a line, or before the flush
// that ends the list, is ErrIncomplete: "a list cut short is not whole".
func (p *pktReader) next() (int, []byte, error) {
	var head [4]byte
	if _, err := io.ReadFull(p.r, head[:]); err != nil {
		return 0, nil, cut(err)
	}
	length := 0
	for _, c := range head {
		var digit int
		switch {
		case c >= '0' && c <= '9':
			digit = int(c - '0')
		case c >= 'a' && c <= 'f':
			digit = int(c-'a') + 10
		case c >= 'A' && c <= 'F':
			digit = int(c-'A') + 10
		default:
			return 0, nil, badAnswer("a pkt-line's length %q", head[:])
		}
		length = length<<4 | digit
	}
	switch {
	case length == 0:
		return pktFlush, nil, nil
	case length == 1:
		return pktDelim, nil, nil
	case length == 2:
		return pktEnd, nil, nil
	case length < 4 || length > maxPktLine:
		return 0, nil, badAnswer("a pkt-line's length %q", head[:])
	}
	data := p.buf[:length-4]
	if _, err := io.ReadFull(p.r, data); err != nil {
		return 0, nil, cut(err)
	}
	return pktData, data, nil
}

// cut makes the end of a body before the list's flush ErrIncomplete; any other error is the body's own.
func cut(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%w: the answer ends before its final flush", ErrIncomplete)
	}
	if errors.Is(err, ErrTooLarge) {
		return fmt.Errorf("%w: %w", ErrIncomplete, err)
	}
	return err
}

// collector takes the refs of a listing one at a time and keeps what the caps allow: the canonical tags above the
// held version, the highest of them, and the alarms.
type collector struct {
	q      Query
	epochs map[uint64]bool
	// the tag just read, which its peeled line (v0) may still change; nil for any other ref
	cur *Tag
	// the name of the last ref read, whatever it was, and whether its peeled line came: a peeled line is of the ref
	// just before it, once
	last       []byte
	lastPeeled bool
	// the tags kept, pruned to the highest MaxTags whenever they are twice that many
	tags    []Tag
	dropped int
	// the false names
	falseNames []string
	falseCount int
	// the other refs asked for by name, and what they were found to be
	wanted map[string]bool
	refs   map[string]string
	// the all-zero object name of an empty repository's "capabilities^{}"
	zero string
}

func newCollector(q Query) *collector {
	c := &collector{q: q, epochs: map[uint64]bool{}, wanted: map[string]bool{}, refs: map[string]string{}, zero: strings.Repeat("0", 40)}
	for _, name := range q.Refs {
		c.wanted[name] = true
	}
	for _, epoch := range q.Epochs {
		c.epochs[epoch] = true
	}
	return c
}

// v2Line is a line of ls-refs: "<oid> <name>" and the attributes after it, "peeled:<oid>" among them. Attributes
// that are not known are passed over, as the protocol lets a server add them.
func (c *collector) v2Line(line []byte) error {
	fields := bytes.Split(bytes.TrimSuffix(line, []byte("\n")), []byte(" "))
	if len(fields) < 2 {
		return badAnswer("ls-refs: the line %q", clip(line))
	}
	if err := c.ref(fields[0], fields[1]); err != nil {
		return err
	}
	for _, attribute := range fields[2:] {
		if value, ok := bytes.CutPrefix(attribute, []byte("peeled:")); ok {
			if err := c.peel(value, fields[1]); err != nil {
				return err
			}
		}
	}
	return nil
}

// v0Line is a line of the v0 advertisement: "<oid> <name>", the first with the capabilities after a NUL, and a peeled
// "<oid> <name>^{}" after an annotated tag's. An empty repository advertises "capabilities^{}" alone.
func (c *collector) v0Line(line []byte, first bool) error {
	line = bytes.TrimSuffix(line, []byte("\n"))
	if first {
		line, _, _ = bytes.Cut(line, []byte{0})
	}
	oid, name, ok := bytes.Cut(line, []byte(" "))
	if !ok {
		return badAnswer("info/refs: the line %q", clip(line))
	}
	switch {
	case first && string(name) == "capabilities^{}" && string(oid) == c.zero:
		return nil
	case bytes.HasSuffix(name, []byte("^{}")):
		return c.peel(oid, bytes.TrimSuffix(name, []byte("^{}")))
	}
	return c.ref(oid, name)
}

func clip(line []byte) []byte {
	if len(line) > 80 {
		return line[:80]
	}
	return line
}

func isOID(oid []byte) bool {
	return len(oid) == 40 && IsCommit(string(oid))
}

// ref is a ref of the list. One that is not under a ref-prefix of the query costs only its bytes.
func (c *collector) ref(oid, name []byte) error {
	c.keep(c.cur)
	c.cur = nil
	if !isOID(oid) {
		return badAnswer("the ref %q %q", clip(oid), clip(name))
	}
	c.last, c.lastPeeled = append(c.last[:0], name...), false
	tagName, ok := c.underPrefix(name)
	if !ok {
		if c.wanted[string(name)] {
			c.refs[string(name)] = string(oid)
		}
		return nil
	}
	if len(tagName) > c.q.Limits.MaxRefName {
		c.falseName(string(tagName[:c.q.Limits.MaxRefName]))
		return nil
	}
	v, ok := ParseTag(c.q.Prefix, string(tagName))
	if !ok {
		c.falseName(string(tagName))
		return nil
	}
	if !c.q.Held.Less(v) {
		return nil
	}
	c.cur = &Tag{Name: string(tagName), Version: v, Commit: string(oid)}
	return nil
}

// underPrefix is the part of name after "refs/tags/" when name is under "refs/tags/<prefix><epoch>." of an epoch the
// query takes. A epoch written with a leading zero, or too large, is another prefix than any asked for.
func (c *collector) underPrefix(name []byte) ([]byte, bool) {
	rest, ok := bytes.CutPrefix(name, []byte("refs/tags/"+c.q.Prefix))
	if !ok {
		return nil, false
	}
	digits := 0
	for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
		digits++
	}
	if digits == 0 || digits == len(rest) || rest[digits] != '.' {
		return nil, false
	}
	epoch, ok := canonicalNumber(string(rest[:digits]), true)
	if !ok || !c.epochs[epoch] {
		return nil, false
	}
	return name[len("refs/tags/"):], true
}

// peel is the peeled line of the ref just read, once. One of a ref that is not the one before it, or a second one, is
// an answer git does not give; one of a ref not under a ref-prefix is passed over, as that ref was.
func (c *collector) peel(oid, name []byte) error {
	if !isOID(oid) {
		return badAnswer("the peeled ref %q %q", clip(oid), clip(name))
	}
	if len(c.last) == 0 || !bytes.Equal(name, c.last) || c.lastPeeled {
		return badAnswer("the peeled ref %q does not follow its ref", clip(name))
	}
	c.lastPeeled = true
	if c.cur != nil {
		c.cur.Commit = string(oid)
	}
	return nil
}

// ParseTag reads a canonical tag name "<prefix><epoch>.<n>" ("r1.12"): decimal numbers with no leading zeros, each at
// most 2^53, the version at least 1. Anything else (r1.08, r1.0, r01.5, r1.5-rc) is not canonical: a false name.
func ParseTag(prefix, name string) (Version, bool) {
	rest, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return Version{}, false
	}
	e, v, ok := strings.Cut(rest, ".")
	if !ok {
		return Version{}, false
	}
	epoch, ok := canonicalNumber(e, true)
	if !ok {
		return Version{}, false
	}
	n, ok := canonicalNumber(v, false)
	if !ok || n < 1 {
		return Version{}, false
	}
	return Version{epoch, n}, true
}

// canonicalNumber is text when it is "0|[1-9][0-9]*" and at most 2^53. zero says whether "0" is one.
func canonicalNumber(text string, zero bool) (uint64, bool) {
	if text == "" || len(text) > 16 || text[0] == '0' && (len(text) > 1 || !zero) {
		return 0, false
	}
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(text, 10, 64)
	return n, err == nil && n <= MaxNumber
}

func (c *collector) falseName(name string) {
	c.falseCount++
	if len(c.falseNames) < c.q.Limits.MaxFalseNames {
		c.falseNames = append(c.falseNames, name)
	}
}

// keep adds a canonical tag to the ones kept, and prunes them when there are twice the cap.
func (c *collector) keep(tag *Tag) {
	if tag == nil {
		return
	}
	c.tags = append(c.tags, *tag)
	if len(c.tags) >= 2*c.q.Limits.MaxTags {
		c.prune()
	}
}

// prune sorts the kept tags, the highest first, and counts and drops the ones past the cap.
func (c *collector) prune() {
	sort.SliceStable(c.tags, func(i, j int) bool { return c.tags[j].Less(c.tags[i].Version) })
	if len(c.tags) > c.q.Limits.MaxTags {
		c.dropped += len(c.tags) - c.q.Limits.MaxTags
		c.tags = c.tags[:c.q.Limits.MaxTags]
	}
}

// finish is the listing's result once its final flush was read.
func (c *collector) finish(protocol int) (Result, error) {
	c.keep(c.cur)
	c.cur = nil
	c.prune()
	// the same tag twice: the same commit is one tag, two commits are an answer no git server gives
	out := c.tags[:0:0]
	for _, tag := range c.tags {
		if n := len(out); n > 0 && out[n-1].Version == tag.Version {
			if out[n-1].Commit != tag.Commit {
				return Result{}, badAnswer("the tag %s twice, at two commits", tag.Name)
			}
			continue
		}
		out = append(out, tag)
	}
	result := Result{Tags: out, Refs: c.refs, Protocol: protocol}
	if c.dropped > 0 {
		result.Alarms = append(result.Alarms,
			fmt.Sprintf("%d version tags below the %d highest not looked at", c.dropped, c.q.Limits.MaxTags))
	}
	for _, name := range c.falseNames {
		result.Alarms = append(result.Alarms, fmt.Sprintf("a false tag name: %q", name))
	}
	if rest := c.falseCount - len(c.falseNames); rest > 0 {
		result.Alarms = append(result.Alarms, fmt.Sprintf("%d more false tag names", rest))
	}
	return result, nil
}

// httpDate is the answer's Date when there is one and it reads as an HTTP date (RFC 9110 §5.6.7); the zero time
// otherwise.
func httpDate(header http.Header) time.Time {
	values := header.Values("Date")
	if len(values) != 1 {
		return time.Time{}
	}
	date, err := time.Parse(http.TimeFormat, values[0])
	if err != nil || date.Unix() < 1 {
		return time.Time{}
	}
	return date
}
