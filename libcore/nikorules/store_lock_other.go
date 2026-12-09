//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly && !windows

package nikorules

import (
	"errors"
	"os"
)

// errNoLock: a platform with no file lock this package knows. The store is never written without the lock, so it
// does not open there.
var errNoLock = errors.New("nikorules: no file lock on this platform")

func lockFile(*os.File) error { return errNoLock }

func unlockFile(*os.File) error { return errNoLock }

func syncDir(string) error { return nil }
