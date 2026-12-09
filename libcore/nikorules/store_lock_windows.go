package nikorules

import (
	"os"
	"syscall"
	"unsafe"
)

// LockFileEx and UnlockFileEx of kernel32: the standard library's syscall has no wrapper of them, and the package
// imports nothing beyond it.
var (
	procLockFileEx   = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")
	procUnlockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("UnlockFileEx")
)

// lockfileExclusiveLock is LOCKFILE_EXCLUSIVE_LOCK; without LOCKFILE_FAIL_IMMEDIATELY the call waits for the lock.
const lockfileExclusiveLock = 0x2

// lockFile takes the exclusive lock of the first byte of f, waiting for it. The lock is the handle's: two opens of
// the lock file in one process exclude each other as two processes do ("If the locking process opens the file a
// second time, it cannot access the specified region through this second handle until it unlocks the region").
func lockFile(f *os.File) error {
	var overlapped syscall.Overlapped
	if err := procLockFileEx.Find(); err != nil {
		return err
	}
	ok, _, err := procLockFileEx.Call(f.Fd(), lockfileExclusiveLock, 0, 1, 0, uintptr(unsafe.Pointer(&overlapped)))
	if ok == 0 {
		return err
	}
	return nil
}

func unlockFile(f *os.File) error {
	var overlapped syscall.Overlapped
	if err := procUnlockFileEx.Find(); err != nil {
		return err
	}
	ok, _, err := procUnlockFileEx.Call(f.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&overlapped)))
	if ok == 0 {
		return err
	}
	return nil
}

// syncDir does nothing on Windows: a directory cannot be opened for FlushFileBuffers by os.Open, and NTFS journals
// the rename itself (MoveFileEx, which os.Rename calls with MOVEFILE_REPLACE_EXISTING).
func syncDir(string) error {
	return nil
}
