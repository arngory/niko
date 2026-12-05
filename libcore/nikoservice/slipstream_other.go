//go:build !linux

package nikoservice

import (
	"os"
	"syscall"
)

// Where the client is not built (Windows: nikoconf refuses the row) or not kept as on Linux, the daemon's code of it
// compiles and no more: the client is a plain child, as the daemon's user, and nothing of slipstream_linux.go's is
// looked at.

const slipstreamDirectory = ""

func slipstreamIdentity(string) (int64, error) { return -1, nil }

func slipstreamProcAttr(int64) *syscall.SysProcAttr { return nil }

func slipstreamConfine() {}

func slipstreamStartHint(*syscall.SysProcAttr, error) string { return "" }

func slipstreamSeal() {}

func slipstreamLeaked(int) string { return "" }

func slipstreamListens(int, int64, int) (bool, error) { return true, nil }

func slipstreamStranger(int) error { return nil }

func slipstreamEnd(process *os.Process, _ bool) {
	_ = process.Kill()
}
