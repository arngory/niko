//go:build !windows

package main

import (
	"os"
	"syscall"
)

// ownDirectory: the user's own, which no other user may write to.
func ownDirectory(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid() && info.Mode().Perm()&0o022 == 0
}
