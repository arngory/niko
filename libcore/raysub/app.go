package raysub

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"libcore/rayclient"
	"libcore/raynames"

	"github.com/sagernet/sing-box/protocol/knock"
)

// app-update-v1 (raycontrol docs/spec/app-update-v1.md): the app's releases a node holds, their files at
// /app/v1/<app>/<tag>/<name> on the subscription port, behind the same TLS, SPA v2 and RC1 as /sub/v1. Nothing that
// comes from there is trusted: the app checks the release's signature and each file's hash.

var (
	appTag  = regexp.MustCompile(`^v[0-9A-Za-z][0-9A-Za-z.+-]{0,63}$`)
	appName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

	// ErrAppNotHeld: the node does not hold this file (its mirror off or not filled yet, the release gone, or the
	// device unknown to it: 404, as /sub/v1's).
	ErrAppNotHeld = errors.New("raycontrol app mirror: the node does not hold this file")
	// ErrAppTooLarge: more came than such a file holds (the node is trusted for nothing): what came is dropped
	ErrAppTooLarge = errors.New("raycontrol app mirror: the file is larger than a release's file can be")

	errAppRange = errors.New("raycontrol app mirror: the part kept is not of this file")
)

const (
	// a transfer goes on while it moves (a DNS tunnel's few KB/s) and ends when nothing comes for this long
	appIdle = 2 * time.Minute
	// 429: the device's one download at a time, or the node's sixteen; waited for, three tries in all
	appTries   = 3
	appMaxWait = 60 * time.Second
)

type appBusyError time.Duration

func (e appBusyError) Error() string { return "HTTP 429" }

// AppFile writes the file name of the app's release tag, as the node of r holds it, to out. With etag (the file's
// sha256 in quotes, from the release's signed SHA256SUMS) and a part of the file in out already, it asks for the rest
// only (Range, If-Range: a node that holds another file sends it whole, and out starts over). The knock and the
// request go as Fetch's: UDP, then the TCP carriers; a transfer that breaks goes on from what it has with the next.
func AppFile(ctx context.Context, r Request, app, tag, name, out, etag string) error {
	if app != "niko" || !appTag.MatchString(tag) || !appName.MatchString(name) || strings.Trim(name, ".") == "" {
		return fmt.Errorf("raycontrol app mirror: not a file of a release: %q %q %q", app, tag, name)
	}
	path := "/app/v1/" + app + "/" + tag + "/" + name
	_, err := r.fetchFile(ctx, &nodeFile{path: path, out: out, etag: etag, max: appMaxSize(path), idle: appIdle,
		what: "raycontrol app mirror", notHeld: ErrAppNotHeld, tooLarge: ErrAppTooLarge})
	return err
}

// nodeFile is one file of the node's subscription port and how it is taken: what AppFile and RulesFile share.
type nodeFile struct {
	// the file's path at the node, and the node's side as the errors name it
	path, what string
	// the file written, and the ETag the caller knows the file by ("": none). With an ETag and a part of the file
	// written already, the rest only is asked for
	out, etag string
	// the file written, open, in place of out's name (RulesFile: a file it made itself, never one a name leads to)
	file *os.File
	// the most the file may hold: a node is trusted for nothing
	max int64
	// a transfer goes on while it moves and ends when nothing comes for this long
	idle time.Duration
	// the node's 404, and more than max
	notHeld, tooLarge error
	// exact (RulesFile): the answer is held to the letter, and one that is not a node's is the error refused: no
	// encoding but identity, a length over max turned down before the body, a 206 of the ETag asked and of the whole
	// rest and no more, the part dropped for the whole once in all; and an error of the file written ends the
	// transfer. AppFile's is as it was before the two shared this
	exact   bool
	refused error
	// the part kept was dropped for the whole once already
	restarted bool
}

// size is how much of the file is written.
func (t *nodeFile) size() int64 {
	if t.file != nil {
		info, err := t.file.Stat()
		if err != nil {
			return 0
		}
		return info.Size()
	}
	return fileSize(t.out)
}

// fetchFile writes the file t names, as the node of r holds it, and answers the Date of the node's answer (the zero
// time without one). The knock and the request go as Fetch's: UDP, then the TCP carriers; a transfer that breaks
// goes on from what it has with the next.
func (r Request) fetchFile(ctx context.Context, t *nodeFile) (time.Time, error) {
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	deviceKey, err := decodeDeviceKey(r.SPA.DeviceKey)
	if err != nil {
		return time.Time{}, err
	}
	// names-v1: the first of the node's addresses for one lookup of its name (a download goes on at one address)
	targets, _ := raynames.Targets(ctx, r.Lookup, r.Host, r.Addrs, knock.TakesV3(r.SPA))
	r = r.at(targets[0], true)
	// no bound for the whole: the idle bound in fileGet
	client := r.httpClient(0)
	defer client.CloseIdleConnections()
	url := "https://" + net.JoinHostPort(r.Host, strconv.Itoa(r.Port)) + t.path
	carriers := r.SPA.FetchCarriers()
	var lastErr error
	busy := 0
	for i := 0; i < len(carriers); {
		if err := r.knock(ctx, carriers[i], now()); err != nil {
			return time.Time{}, err
		}
		before := t.size()
		date, err := r.fileGet(ctx, client, url, deviceKey, now(), t)
		if err == nil {
			return date, nil
		}
		lastErr = err
		var wait appBusyError
		var status statusError
		var local *fs.PathError
		switch {
		case errors.As(err, &wait):
			busy++
			if busy >= appTries {
				return time.Time{}, fmt.Errorf("%s: %w", t.what, err)
			}
			select {
			case <-ctx.Done():
				return time.Time{}, ctx.Err()
			// the node's Retry-After plus up to half of it again: the devices it turned away come back spread (neko)
			case <-time.After(time.Duration(wait) + time.Duration(rand.Int64N(int64(wait)/2+1))):
			}
			continue
		case errors.Is(err, errAppRange) && !t.restarted:
			// out was cut to nothing: the whole, once, the same way
			t.restarted = true
			continue
		case errors.Is(err, errAppRange) && t.exact:
			return time.Time{}, fmt.Errorf("%w: the part kept is not of the node's file a second time", t.refused)
		case errors.Is(err, t.notHeld), errors.Is(err, t.tooLarge), errors.Is(err, errPin), errors.As(err, &status), ctx.Err() != nil:
			// the node answered (or the caller gave up): another knock changes nothing
			return time.Time{}, err
		case t.exact && (errors.Is(err, t.refused) || errors.As(err, &local)):
			// not an answer of a node, or the file cannot be written: another knock changes nothing either
			return time.Time{}, err
		case t.etag != "" && t.size() > before:
			// cut short after some of it came (the node ends a download at 15 min, or one that stalls a minute): the
			// rest the same way, as long as each try brings more; ctx bounds the whole
			continue
		}
		i++
	}
	return time.Time{}, fmt.Errorf("%w: %v", ErrNoAnswer, lastErr)
}

// appMaxSize is the most a release's file may hold: the signed list and its signature are small, an APK is not
// (neko: a node is trusted for nothing, and the list is read whole into memory after).
func appMaxSize(url string) int64 {
	if strings.HasSuffix(url, ".apk") {
		return 256 << 20
	}
	return 64 << 10
}

// fileSize is the size of the file at path, 0 when there is none.
func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

func decodeDeviceKey(text string) ([]byte, error) {
	key, err := hex.DecodeString(text)
	if err != nil || len(key) != 32 {
		return nil, errors.New("raycontrol subscription: bad device key")
	}
	return key, nil
}

// fileGet asks for the file once, from the end of what is written of it when its ETag is known, and writes what
// comes. It answers the Date of the node's answer, the zero time without one.
func (r *Request) fileGet(ctx context.Context, client *http.Client, url string, deviceKey []byte, now time.Time,
	t *nodeFile) (time.Time, error) {
	f := t.file
	if f == nil {
		var err error
		if f, err = os.OpenFile(t.out, os.O_RDWR|os.O_CREATE, 0o600); err != nil {
			return time.Time{}, err
		}
		defer f.Close()
	}
	have, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return time.Time{}, err
	}
	if t.etag == "" && have > 0 {
		// nothing to tell this file's part from another's: the whole
		if err = f.Truncate(0); err != nil {
			return time.Time{}, err
		}
		have = 0
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return time.Time{}, err
	}
	request.Header.Set("X-Raycontrol-Device", r.DeviceID)
	request.Header.Set("Authorization", authToken(deviceKey, now.Unix()/60))
	rayclient.Apply(request.Header)
	if have > 0 {
		request.Header.Set("Range", "bytes="+strconv.FormatInt(have, 10)+"-")
		request.Header.Set("If-Range", t.etag)
	}
	if t.exact {
		// the bytes as they are: a length is then the file's, and nothing unpacks into more than was counted
		request.Header.Set("Accept-Encoding", "identity")
	}
	// the dial, the handshake and the answer's start count as a wait without progress
	idle := time.AfterFunc(t.idle, cancel)
	defer idle.Stop()
	response, err := client.Do(request)
	if err != nil {
		return time.Time{}, err
	}
	defer response.Body.Close()
	if encoding := response.Header.Get("Content-Encoding"); t.exact && encoding != "" && !strings.EqualFold(encoding, "identity") {
		return time.Time{}, fmt.Errorf("%w: Content-Encoding %q", t.refused, encoding)
	}
	// how much is to come: -1 when the node does not say
	length := response.ContentLength
	switch response.StatusCode {
	case http.StatusOK:
		if t.exact && have > 0 {
			// the node holds another file than the part is of (or takes no Range): the whole, once in all
			if t.restarted {
				_ = f.Truncate(0)
				return time.Time{}, fmt.Errorf("%w: the whole in place of the rest a second time", t.refused)
			}
			t.restarted = true
		}
		// the whole: out starts over
		if err = f.Truncate(0); err != nil {
			return time.Time{}, err
		}
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			return time.Time{}, err
		}
		have = 0
	case http.StatusPartialContent:
		if !t.exact {
			if start, ok := rangeStart(response.Header.Get("Content-Range")); !ok || start != have {
				return time.Time{}, fmt.Errorf("%s: the rest asked from %d, %q came", t.what, have, response.Header.Get("Content-Range"))
			}
			break
		}
		// the rest that was asked for, all of it, and of the file whose part is kept
		start, end, total, ok := contentRange(response.Header.Get("Content-Range"))
		if !ok || have == 0 || start != have || end != total-1 || length >= 0 && length != total-have {
			return time.Time{}, fmt.Errorf("%w: the rest asked from %d, %q with %d bytes came", t.refused, have,
				response.Header.Get("Content-Range"), length)
		}
		if response.Header.Get("ETag") != t.etag {
			// the rest of another file: what is kept is dropped, and the whole asked for (once: fetchFile)
			if err = f.Truncate(0); err != nil {
				return time.Time{}, err
			}
			return time.Time{}, errAppRange
		}
		length = total - have
	case http.StatusRequestedRangeNotSatisfiable:
		// out holds the whole or more of another file: from the start
		if err = f.Truncate(0); err != nil {
			return time.Time{}, err
		}
		return time.Time{}, errAppRange
	case http.StatusTooManyRequests:
		return time.Time{}, appBusyError(retryAfter(response.Header.Get("Retry-After")))
	case http.StatusNotFound:
		return time.Time{}, t.notHeld
	default:
		return time.Time{}, statusError(response.StatusCode)
	}
	if t.exact && have+length > t.max {
		// said to be larger than such a file is: not a byte of it is read
		_ = f.Truncate(0)
		return time.Time{}, t.tooLarge
	}
	buffer := make([]byte, 64<<10)
	var got int64
	for {
		n, err := response.Body.Read(buffer)
		if n > 0 {
			idle.Reset(t.idle)
			if _, err := f.Write(buffer[:n]); err != nil {
				return time.Time{}, err
			}
			got += int64(n)
			if have+got > t.max {
				_ = f.Truncate(0)
				return time.Time{}, t.tooLarge
			}
			if t.exact && length >= 0 && got > length {
				// more than the rest its Content-Range named (a Content-Length the transport holds the node to)
				_ = f.Truncate(0)
				return time.Time{}, fmt.Errorf("%w: more than the %d bytes it named", t.refused, length)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return time.Time{}, err
		}
	}
	if length >= 0 && got != length {
		return time.Time{}, fmt.Errorf("%s: %d of %d bytes", t.what, got, length)
	}
	// the zero time without a Date, or with one that is no date
	date, _ := http.ParseTime(response.Header.Get("Date"))
	return date, nil
}

// rangeStart is the first byte of a Content-Range "bytes a-b/n".
func rangeStart(header string) (int64, bool) {
	spec, ok := strings.CutPrefix(header, "bytes ")
	if !ok {
		return 0, false
	}
	first, _, ok := strings.Cut(spec, "-")
	if !ok {
		return 0, false
	}
	start, err := strconv.ParseInt(first, 10, 64)
	return start, err == nil && start >= 0
}

// contentRange is a Content-Range "bytes a-b/n" whole: its first and last byte and the file's size.
func contentRange(header string) (start, end, total int64, ok bool) {
	spec, ok := strings.CutPrefix(header, "bytes ")
	if !ok {
		return 0, 0, 0, false
	}
	span, size, ok := strings.Cut(spec, "/")
	if !ok {
		return 0, 0, 0, false
	}
	first, last, ok := strings.Cut(span, "-")
	if !ok {
		return 0, 0, 0, false
	}
	var numbers [3]int64
	for i, text := range []string{first, last, size} {
		// digits only: no sign, no space, no "*" for a size the node does not know
		if text == "" || len(text) > 18 || strings.Trim(text, "0123456789") != "" {
			return 0, 0, 0, false
		}
		numbers[i], _ = strconv.ParseInt(text, 10, 64)
	}
	start, end, total = numbers[0], numbers[1], numbers[2]
	return start, end, total, start <= end && end < total
}

// retryAfter is Retry-After in seconds, 5 s without one, a minute at most.
func retryAfter(header string) time.Duration {
	wait, ok := retryAfterSeconds(header)
	if !ok {
		return 5 * time.Second
	}
	return min(wait, appMaxWait)
}

// retryAfterSeconds is a Retry-After of whole seconds, 1 and more; false without one, for its other form (an HTTP
// date) and for what does not read. /sub/v1's 429 and /app/v1's read it alike. A day at most, so that no number
// overflows a duration: not a wait anyone keeps (appMaxWait here, 15 minutes in the subscription's schedules).
func retryAfterSeconds(header string) (time.Duration, bool) {
	seconds, err := strconv.Atoi(strings.TrimSpace(header))
	if err != nil || seconds < 1 {
		return 0, false
	}
	return time.Duration(min(seconds, 24*3600)) * time.Second, true
}
