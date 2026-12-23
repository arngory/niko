package resolverlists

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"libcore/nikoresolvers"
	"libcore/nikosig"
)

// The files of a store's directory.
const (
	// currentFile is the held release: one file, so that its parts are replaced together, by one rename.
	currentFile = "current.json"
	// checkedFile is when the last check ran and how it ended, so that "at most once a day" holds across restarts.
	checkedFile = "checked.json"
)

// maxStoredSize is how much of currentFile is read: the caps of a release's files (nikoresolvers) as base64, and slack.
const maxStoredSize = (nikoresolvers.MaxManifestSize+nikoresolvers.MaxSignatureSize+nikosig.MaxFileSize+nikoresolvers.MaxResolversSize)*4/3 + 64<<10

// stored is currentFile's content: the release's files, as fetched, and its tag. Nothing in it is trusted on
// the way back: it is verified as a release again.
type stored struct {
	Tag       string `json:"tag"`
	Manifest  []byte `json:"manifest"`
	Signature []byte `json:"signature"`
	// MLDSA is the ML-DSA-65 signature file; not there when the release had none, or was stored before 1.71.0
	MLDSA     []byte `json:"mldsa,omitempty"`
	Resolvers []byte `json:"resolvers"`
}

// checked is checkedFile's content.
type checked struct {
	// At is the end of the last check, unix seconds; OK says it completed (it may have found nothing).
	At int64 `json:"at"`
	OK bool  `json:"ok"`
}

// load reads the held release of dir and verifies it against keys: nil and no error when there is none.
func load(dir string, keys nikoresolvers.Keys) (*nikoresolvers.Release, error) {
	f, err := os.Open(filepath.Join(dir, currentFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// the files in base64 inside JSON, and some slack: a file longer than that is not one this wrote
	raw, err := io.ReadAll(io.LimitReader(f, maxStoredSize+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxStoredSize {
		return nil, fmt.Errorf("resolverlists: %s is over %d bytes", currentFile, maxStoredSize)
	}
	var s stored
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("resolverlists: %s: %w", currentFile, err)
	}
	// made with a key this build no longer pins (another took its place within the epoch): of no signer the build knows,
	// as such a file beside the release on GitHub would not be asked for; the release is not lost with it
	if id, err := nikosig.FileKeyID(s.MLDSA); err == nil && !keys.PinsMLDSA(id) {
		s.MLDSA = nil
	}
	release, err := nikoresolvers.Verify(keys, s.Tag, s.Manifest, s.Signature, s.MLDSA, s.Resolvers)
	if err != nil {
		return nil, fmt.Errorf("resolverlists: %s: %w", currentFile, err)
	}
	return release, nil
}

// save puts the release in dir as the held one: written to a file of its own, synced, and renamed over the old one, so
// a reader (or a crash) sees the old release or the new, never a part of either.
func save(dir string, r *nikoresolvers.Release) error {
	raw, err := json.Marshal(stored{Tag: r.Tag, Manifest: r.ManifestJSON, Signature: r.Signature, MLDSA: r.MLDSA, Resolvers: r.ResolversJSON})
	if err != nil {
		return err
	}
	return writeAtomic(dir, currentFile, raw)
}

func writeAtomic(dir, name string, data []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, name+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	// the rename itself on the disk (where the platform has the call): a crash after it does not lose the file
	return syncDir(dir)
}

func readChecked(dir string) checked {
	var c checked
	if raw, err := os.ReadFile(filepath.Join(dir, checkedFile)); err == nil {
		_ = json.Unmarshal(raw, &c)
	}
	return c
}

func writeChecked(dir string, at time.Time, ok bool) error {
	raw, _ := json.Marshal(checked{At: at.Unix(), OK: ok})
	return writeAtomic(dir, checkedFile, raw)
}

// age is how long a release has been out as a person reads it: its manifest's build time against now.
func age(built uint64, now time.Time) string {
	if built == 0 {
		return "unknown"
	}
	d := now.Sub(time.Unix(int64(built), 0))
	if d < 0 {
		d = 0
	}
	return strconv.Itoa(int(d.Hours()/24)) + " days"
}
