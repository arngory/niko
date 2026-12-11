//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package nikorules

import (
	"errors"
	"os"
	"syscall"
)

// lockFile takes the exclusive lock of f, waiting for it: flock(2), which is held by the open file and not by the
// process, so two opens of the lock file in one process exclude each other as two processes do (Android's UI and
// its :bg service, a daemon and the tests' second Store).
func lockFile(f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

func unlockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}

// syncDir makes a rename in dir, or a file made there, outlive a crash of the system: fsync of the directory.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if closeErr := d.Close(); err == nil {
		err = closeErr
	}
	return err
}
