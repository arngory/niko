package nikoservice

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"strconv"
	"syscall"
)

// slipstreamDirectory is where a client runs: nothing of the daemon's working directory, which holds the users'
// stores, is its own.
const slipstreamDirectory = "/"

// slipstreamNobody is the id of no user and of no group: the kernel's overflow ids, which the systems name nobody
// and nogroup.
const slipstreamNobody = 65534

// slipstreamProcAttr: the client leads a process group of its own, which is ended as a whole (slipstreamEnd), and
// the kernel kills it when the daemon's thread that started it ends (the daemon killed or crashed: no stop of
// ours runs then). The thread is the client's own for its whole life (slipProc.run). Under a daemon that is root the
// client is not root (slipstreamCredential); the parent-death signal is set after the change of user, which would
// clear it.
func slipstreamProcAttr(user string) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL,
		Credential: slipstreamCredential(os.Geteuid(), user)}
}

// slipstreamCredential is who a client runs as under a daemon whose user is euid. A daemon that is root (the
// system's service) does not run the client as root: the client needs no privilege (a UDP socket outwards, a listener
// on the loopback), it reads what its server and the resolvers send, and its arguments are of a row the user wrote. It
// runs as the user it runs for (user: the uid in decimal, as the daemon names the socket's peer), whose own the row
// and the key in its environment are; for root's own rows, and where the daemon names no uid (development mode), as
// nobody. With the group of no one and no other groups either way. nil: as the daemon itself, which is not root.
func slipstreamCredential(euid int, user string) *syscall.Credential {
	if euid != 0 {
		return nil
	}
	uid := uint32(slipstreamNobody)
	if id, err := strconv.ParseUint(user, 10, 32); err == nil && id != 0 && id != math.MaxUint32 {
		uid = uint32(id)
	}
	return &syscall.Credential{Uid: uid, Gid: slipstreamNobody, Groups: []uint32{}}
}

// slipstreamStartHint: what a refused start of the client means under a daemon that is root: the file is run by
// the user the client runs as, who must reach it.
func slipstreamStartHint(attr *syscall.SysProcAttr, err error) string {
	if attr == nil || attr.Credential == nil || !errors.Is(err, fs.ErrPermission) {
		return ""
	}
	return fmt.Sprintf(": the client runs as user %d, not as root, and that user must be able to run the file", attr.Credential.Uid)
}

// slipstreamConfine takes from the calling thread, for good, the gain of privileges by running a program
// (no_new_privs: no set-user-ID program, no file capabilities), and so from the clients started from it, which
// inherit it: a client that was taken over runs sudo or su as anyone's program does not. The thread must not go back
// among the daemon's (slipProc.run ends it). A kernel without it: the client runs as before.
func slipstreamConfine() {
	const setNoNewPrivs = 38 // PR_SET_NO_NEW_PRIVS
	_, _, _ = syscall.RawSyscall6(syscall.SYS_PRCTL, setNoNewPrivs, 1, 0, 0, 0, 0)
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
