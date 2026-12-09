package raysub

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// rules-v1 (raycontrol docs/spec/rules-v1.md §4.3): the routing lists a node mirrors, their files at /rules/v1/… on
// the subscription port, behind the same TLS, SPA v2 and RC1 as /sub/v1 and served as /app/v1's are (Range, an ETag
// that is the file's sha256 in quotes, 429 with Retry-After, the device's one download at a time). Nothing that
// comes from there is trusted: the caller checks the signatures and each file's hash. What this file adds to
// AppFile's transfer is that the node cannot hurt the client through it either.

var (
	// ErrRulesNotHeld: the node's 404. It is one answer for a file the node does not hold (for a signature's path:
	// that key did not sign), for a mirror that is off, for a node older than rules-v1 and for a device the node
	// does not know: the node tells none of them apart ("404, как у подписки"), so neither can this.
	ErrRulesNotHeld = errors.New("raycontrol rules: the node does not hold this file")
	// ErrRulesTooLarge: the node said or sent more than max bytes; what came is dropped.
	ErrRulesTooLarge = errors.New("raycontrol rules: the file is larger than it may be")
	// ErrRulesBusy: 429 at each of the tries (the device's other download, or the node's sixteen); later again.
	ErrRulesBusy = errors.New("raycontrol rules: the node is busy")
	// ErrRulesAnswer: an answer that is not one a node gives: an encoding other than identity, a 206 that is not the
	// rest asked for, the part kept turned down a second time. What came is dropped.
	ErrRulesAnswer = errors.New("raycontrol rules: not a node's answer")
)

const (
	rulesPrefix  = "/rules/v1/"
	rulesMaxPath = 256
)

// RulesFile writes the file at path of the node's /rules/v1/, as the node of r holds it, to out, and answers the Date
// of the node's answer (the zero time when it has none or one that is no date). The knock, the request, the wait at
// a 429 (the node's Retry-After, a minute at most, three tries) and the going on after a cut are AppFile's.
//
// The Date is the node's word and no more: the freshness of the lists is measured from github.com's Date alone
// (rules-v1 §7.3), never from a node's, and this one must not reach that reference.
//
// path is checked here again, whatever the caller checked: /rules/v1/ and then [A-Za-z0-9._/-], 256 bytes at most,
// no "..", no empty or one-dot segment. Nothing else of the node can be asked for through this function.
//
// out gets the file whole or stays as it was: the bytes go to a file of this function beside it, <out>.<16 hex
// digits>.part (made new with O_EXCL, 0600; reopened only as a regular file and never through a link), which is
// renamed to out when the last byte the node promised has come. out may not exist or be a regular file; a link or
// a directory there is refused before anything is asked. The directory of out is the caller's own: this function
// does not look where out leads, and one call at a time works on one out (the parts of other calls for it are
// removed). The file is not synced: the caller checks its bytes before it uses them.
//
// etag, when not empty, is the strong ETag the caller knows the file by (the node's is the file's sha256 in hex, in
// quotes: for /rules/v1/<sha256>.<ext> the path names it). Only with it a transfer that broke goes on from what
// came, in this call or the next one with the same out and etag (Range, If-Range): the part then stays beside out
// after an error of the network. Without it every try starts over and no part outlives the call. With or without
// it the bytes are not checked here.
//
// max is the most the file may hold: a Content-Length above it is refused before the body is read, and a body that
// names no length is given up at the read that passes max, with what came dropped. Encodings are not taken
// (Accept-Encoding: identity, anything else in the answer is ErrRulesAnswer), so a size is the file's bytes; the
// Content-Type is not read. Redirects are not followed. A try ends when nothing comes for two minutes; nothing
// else bounds a slow node, so ctx should carry a deadline.
//
// Errors: ErrRulesNotHeld, ErrRulesTooLarge, ErrRulesBusy, ErrRulesAnswer, ErrNoAnswer (no carrier brought the file),
// ctx's, an *fs.PathError for a file that could not be written, and the others of a raycontrol request (the pin, an
// HTTP status).
func RulesFile(ctx context.Context, r Request, path string, out string, etag string, max int64) (date time.Time, err error) {
	return r.rulesFile(ctx, path, out, etag, max, appIdle)
}

func (r Request) rulesFile(ctx context.Context, path, out, etag string, max int64, idle time.Duration) (time.Time, error) {
	switch {
	case !rulesPath(path):
		return time.Time{}, fmt.Errorf("raycontrol rules: not a path of the node's lists: %q", path)
	case max < 1:
		return time.Time{}, fmt.Errorf("raycontrol rules: no size the file may have: %d", max)
	case etag != "" && !strongETag(etag):
		return time.Time{}, fmt.Errorf("raycontrol rules: not a strong ETag: %q", etag)
	case out == "":
		return time.Time{}, errors.New("raycontrol rules: no file to write to")
	}
	if info, err := os.Lstat(out); err == nil && !info.Mode().IsRegular() {
		return time.Time{}, fmt.Errorf("raycontrol rules: %s is not a file (%s)", out, info.Mode().Type())
	}
	part, err := rulesPart(out, etag)
	if err != nil {
		return time.Time{}, err
	}
	return r.rulesTo(ctx, &nodeFile{path: path, out: part.Name(), file: part, etag: etag, max: max, idle: idle,
		what: "raycontrol rules", notHeld: ErrRulesNotHeld, tooLarge: ErrRulesTooLarge, exact: true, refused: ErrRulesAnswer}, out)
}

// rulesTo takes the file of t into its part, and the part, whole, to out; a part that the next call cannot go on
// from is removed.
func (r Request) rulesTo(ctx context.Context, t *nodeFile, out string) (time.Time, error) {
	date, err := r.fetchFile(ctx, t)
	size := t.size()
	// closed before it is renamed or removed: Windows does neither to an open file
	if closeErr := t.file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		if err = os.Rename(t.out, out); err == nil {
			return date, nil
		}
		_ = os.Remove(t.out)
		return time.Time{}, err
	}
	var busy appBusyError
	var local *fs.PathError
	// the part stays for the next call only when that call can go on from it: a known file, some of it, and an
	// error that says nothing against what came nor against the place it is kept in
	if t.etag == "" || size == 0 || errors.Is(err, ErrRulesNotHeld) || errors.Is(err, ErrRulesTooLarge) ||
		errors.Is(err, ErrRulesAnswer) || errors.As(err, &local) {
		_ = os.Remove(t.out)
	}
	if errors.As(err, &busy) {
		err = ErrRulesBusy
	}
	return time.Time{}, err
}

// rulesPath: a path of the node's /rules/v1/ and nothing else of the node, in the letters such a path has: none of
// them can name another host, a query or a fragment, and nothing climbs out of the prefix.
func rulesPath(path string) bool {
	rest, ok := strings.CutPrefix(path, rulesPrefix)
	if !ok || len(path) > rulesMaxPath || strings.Contains(rest, "..") {
		return false
	}
	for _, segment := range strings.Split(rest, "/") {
		// "": two slashes in a row, a slash at the end, nothing after the prefix
		if segment == "" || segment == "." || strings.Trim(segment,
			"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._-") != "" {
			return false
		}
	}
	return true
}

// strongETag: an entity tag If-Range may carry (RFC 9110 §8.8.3, §13.1.5): quoted, not weak.
func strongETag(etag string) bool {
	if len(etag) < 3 || len(etag) > 130 || etag[0] != '"' || etag[len(etag)-1] != '"' {
		return false
	}
	for _, c := range []byte(etag[1 : len(etag)-1]) {
		if c < 0x21 || c > 0x7e || c == '"' {
			return false
		}
	}
	return true
}

// rulesPart opens the file a transfer to out is written to, <out>.<id>.part beside it: with an ETag the id is of the
// ETag, so the part of a call that broke is found by the next one for the same file and by no other; without one the
// id is random and the file new. The parts of out with another id are removed: one call at a time works on out.
func rulesPart(out, etag string) (*os.File, error) {
	var id [8]byte
	if etag != "" {
		sum := sha256.Sum256([]byte(etag))
		copy(id[:], sum[:])
	} else if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	name := out + "." + hex.EncodeToString(id[:]) + ".part"
	directory, base := filepath.Split(name)
	if directory == "" {
		directory = "."
	}
	if entries, err := os.ReadDir(directory); err == nil {
		for _, entry := range entries {
			other, ours := strings.CutPrefix(entry.Name(), filepath.Base(out)+".")
			other, isPart := strings.CutSuffix(other, ".part")
			if ours && isPart && entry.Name() != base && len(other) == 2*len(id) && strings.Trim(other, "0123456789abcdef") == "" {
				_ = os.Remove(filepath.Join(directory, entry.Name()))
			}
		}
	}
	if before, err := os.Lstat(name); err == nil {
		if before.Mode().IsRegular() {
			// the part of an earlier call: that very file, not one a link put in its place leads to
			part, err := os.OpenFile(name, os.O_RDWR|oNoFollow, 0)
			if err != nil {
				return nil, err
			}
			if after, err := part.Stat(); err == nil && os.SameFile(before, after) {
				return part, nil
			}
			_ = part.Close()
			return nil, &fs.PathError{Op: "open", Path: name, Err: errors.New("not the file it was")}
		}
		// a link, a directory: not a part. Removed if it can be; if not, the next line says so
		_ = os.Remove(name)
	}
	// O_EXCL: a new file, and never one that a name put there in between leads to
	return os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL|oNoFollow, 0o600)
}
