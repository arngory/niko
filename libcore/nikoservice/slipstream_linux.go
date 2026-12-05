package nikoservice

import (
	"os"
	"syscall"
)

// slipstreamDirectory is where a client runs: nothing of the daemon's working directory, which holds the users'
// stores, is its own.
const slipstreamDirectory = "/"

// slipstreamProcAttr: the client leads a process group of its own, which is ended as a whole (slipstreamEnd), and
// the kernel kills it when the daemon's thread that started it ends (the daemon killed or crashed: no stop of
// ours runs then). The thread is the client's own for its whole life (slipProc.run).
func slipstreamProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}

// slipstreamEnd asks the client's process group to end (SIGTERM), or ends it (kill: SIGKILL); the client alone
// where the group does not take the signal.
func slipstreamEnd(process *os.Process, kill bool) {
	signal := syscall.SIGTERM
	if kill {
		signal = syscall.SIGKILL
	}
	if syscall.Kill(-process.Pid, signal) != nil {
		_ = process.Signal(signal)
	}
}
