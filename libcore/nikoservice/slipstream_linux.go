package nikoservice

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// slipstreamDirectory is where a client runs: nothing of the daemon's working directory, which holds the users'
// stores, is its own.
const slipstreamDirectory = "/"

// slipstreamNobody is the id of no user and of no group: the kernel's overflow ids, which the systems name nobody
// and nogroup, and which a caller from another user namespace has here.
const slipstreamNobody = 65534

// slipstreamEuid is the daemon's user; a variable for the tests of a daemon that is root.
var slipstreamEuid = os.Geteuid

// slipstreamIdentity is who a client runs as for a user, as the daemon names its callers (the uid in decimal, of
// the socket's peer): -1 for the daemon itself, which is not root; under a daemon that is root (the system's
// service) the uid of that user, never root's. A daemon that is root has no user to run the client as for root's own
// rows, nor for a caller it names no uid of (development mode), nor for the overflow uid: the one left would be
// nobody's, which other programs of the machine run as too (and read each other's environment, the client's key in
// it). Those are refused, until the client has a user of its own.
func slipstreamIdentity(user string) (int64, error) {
	if slipstreamEuid() != 0 {
		return -1, nil
	}
	id, err := strconv.ParseUint(user, 10, 32)
	switch {
	case err != nil:
		return 0, fmt.Errorf("slipstream: the service runs as root and starts the client as the user who connects, "+
			"and it does not know who that is (%q): connect through the service's socket as an ordinary user", user)
	case id == 0:
		return 0, errors.New("slipstream: the service runs as root and starts the client as the user who connects, " +
			"never as root: connect as an ordinary user, not as root")
	case id == slipstreamNobody || id == 0xFFFFFFFF:
		return 0, fmt.Errorf("slipstream: the service runs as root and starts the client as the user who connects, "+
			"and user %d is no one's own (other programs run as it): connect as an ordinary user", id)
	}
	return int64(id), nil
}

// slipstreamProcAttr: the client leads a process group of its own, which is ended as a whole (slipstreamEnd), and
// the kernel kills it when the daemon's thread that started it ends (the daemon killed or crashed: no stop of
// ours runs then). The thread is the client's own for its whole life (slipProc.run). uid is slipstreamIdentity's:
// under a daemon that is root the client is that user's process, with the group of no one and no other groups (the
// kernel takes the capabilities with root's uid); the parent-death signal is set after the change of user, which
// would clear it.
func slipstreamProcAttr(uid int64) *syscall.SysProcAttr {
	attr := &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	if uid >= 0 {
		attr.Credential = &syscall.Credential{Uid: uint32(uid), Gid: slipstreamNobody, Groups: []uint32{}}
	}
	return attr
}

// slipstreamStartHint: what a refused start of the client means under a daemon that is root: the file is run by
// the user the client runs as, who must reach it.
func slipstreamStartHint(attr *syscall.SysProcAttr, err error) string {
	if attr == nil || attr.Credential == nil || !errors.Is(err, fs.ErrPermission) {
		return ""
	}
	return fmt.Sprintf(": the client runs as user %d, not as root, and that user must be able to run the file", attr.Credential.Uid)
}

// slipstreamConfine takes from the calling thread, for good, what a client started from it must not get, and so
// from the clients, which inherit the thread's state:
//
//   - the gain of privileges by running a program (no_new_privs: no set-user-ID program, no file capabilities): a
//     client that was taken over runs sudo or su as anyone's program does not;
//   - the ambient capabilities, which a program run by a user who is not root keeps as its own (a daemon that is
//     not root and was given capabilities, AmbientCapabilities in its unit, would hand them to the client:
//     no_new_privs does not take them);
//   - the inheritable ones, which do nothing without a file's own and are not left either.
//
// The bounding set is left: with no_new_privs nothing can be gained from it. The thread must not go back among the
// daemon's (slipProc.run ends it). A kernel without one of these: the client runs as before.
func slipstreamConfine() {
	_ = unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0)
	_ = unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0)
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if unix.Capget(&header, &data[0]) == nil && (data[0].Inheritable != 0 || data[1].Inheritable != 0) {
		data[0].Inheritable, data[1].Inheritable = 0, 0
		_ = unix.Capset(&header, &data[0])
	}
}

// slipstreamSeal marks every file the daemon has open, but its own input and output, as not passed to a program it
// runs (close-on-exec). The core runs inside the daemon and opens files that are not marked so (the TUN device:
// sing-tun's open of /dev/net/tun), and a child gets every file that is not: the client would hold the machine's
// TUN. Done before each start of a client; the files stay the daemon's own, and nothing of the daemon passes a file
// to a program by leaving it open (os/exec passes the ones it is given by itself).
func slipstreamSeal() {
	if unix.CloseRange(3, ^uint(0), unix.CLOSE_RANGE_CLOEXEC) == nil {
		return
	}
	// a kernel before 5.11: each one
	for _, fd := range slipstreamFiles() {
		if flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err == nil && flags&unix.FD_CLOEXEC == 0 {
			_, _ = unix.FcntlInt(uintptr(fd), unix.F_SETFD, flags|unix.FD_CLOEXEC)
		}
	}
}

// slipstreamFiles are the daemon's open files from the third on.
func slipstreamFiles() []int {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return nil
	}
	var files []int
	for _, entry := range entries {
		if fd, err := strconv.Atoi(entry.Name()); err == nil && fd >= 3 {
			files = append(files, fd)
		}
	}
	return files
}

// slipstreamLeaked: a file of the daemon's that a client just started (pid) holds: one the daemon opened between
// slipstreamSeal and the start, which nothing here can order (the core opens its files when it likes). "" for none.
// Looked for after the start: a file of the daemon's that is not close-on-exec now, which the client has under the
// same number and name. A client that cannot be looked at, while the daemon has such a file, counts as holding it.
func slipstreamLeaked(pid int) string {
	for _, fd := range slipstreamFiles() {
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		if err != nil || flags&unix.FD_CLOEXEC != 0 {
			continue
		}
		mine, err := os.Readlink("/proc/self/fd/" + strconv.Itoa(fd))
		if err != nil {
			continue
		}
		theirs, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/fd/" + strconv.Itoa(fd))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || theirs == mine {
			return mine
		}
	}
	return ""
}

// slipListener is a TCP socket of this network namespace that listens.
type slipListener struct {
	address string
	uid     uint32
	inode   uint64
}

// slipstreamListeners are the sockets that take a connection to 127.0.0.1:port: those listening on that address
// and port, and on the port of every address (IPv4's, and IPv6's, which takes IPv4 unless it is told not to), from
// the kernel's tables (/proc/net/tcp, tcp6).
func slipstreamListeners(port int) ([]slipListener, error) {
	var found []slipListener
	suffix := fmt.Sprintf(":%04X", port)
	for file, addresses := range map[string][]string{
		"/proc/net/tcp":  {"0100007F", "00000000"},
		"/proc/net/tcp6": {"00000000000000000000000000000000", "0000000000000000FFFF00000100007F"},
	} {
		table, err := os.Open(file)
		if errors.Is(err, fs.ErrNotExist) && strings.HasSuffix(file, "6") {
			// no IPv6 in this kernel
			continue
		}
		if err != nil {
			return nil, err
		}
		lines := bufio.NewScanner(table)
		for lines.Scan() {
			// sl local_address rem_address st tx_queue:rx_queue tr:tm->when retrnsmt uid timeout inode ...
			fields := strings.Fields(lines.Text())
			if len(fields) < 10 || fields[3] != "0A" || !strings.HasSuffix(fields[1], suffix) {
				continue
			}
			address := strings.TrimSuffix(fields[1], suffix)
			for _, taken := range addresses {
				if strings.EqualFold(address, taken) {
					uid, _ := strconv.ParseUint(fields[7], 10, 32)
					inode, _ := strconv.ParseUint(fields[9], 10, 64)
					found = append(found, slipListener{address: fields[1], uid: uint32(uid), inode: inode})
				}
			}
		}
		err = lines.Err()
		table.Close()
		if err != nil {
			return nil, err
		}
	}
	return found, nil
}

// slipstreamListens: the client (its process pid, of user uid; -1: the daemon's) listens on 127.0.0.1:port and no
// one else does (slipstreamJudge, with the kernel's tables). false with no error: no one listens there yet.
func slipstreamListens(pid int, uid int64, port int) (bool, error) {
	listeners, err := slipstreamListeners(port)
	if err != nil {
		return false, fmt.Errorf("slipstream: who listens on the client's port %d cannot be seen: %w", port, err)
	}
	if uid < 0 {
		uid = int64(os.Geteuid())
	}
	return slipstreamJudge(listeners, port, uid, func(inode uint64) bool { return slipstreamOwnsSocket(pid, inode) })
}

// slipstreamJudge: of the sockets that take a connection to the client's port, the one there is, is the client's:
// its user's (uid), and a socket its process has open (owns). None yet: false. More than one (SO_REUSEPORT, or one
// on every address beside the client's), or one of another user or another process: an error; the core must not
// dial that port.
func slipstreamJudge(listeners []slipListener, port int, uid int64, owns func(inode uint64) bool) (bool, error) {
	switch {
	case len(listeners) == 0:
		return false, nil
	case len(listeners) > 1:
		return false, fmt.Errorf("slipstream: %d programs listen on the client's port %d", len(listeners), port)
	case int64(listeners[0].uid) != uid || !owns(listeners[0].inode):
		return false, fmt.Errorf("slipstream: another program (user %d) listens on the client's port %d", listeners[0].uid, port)
	}
	return true, nil
}

// slipstreamStranger: a program listens on the client's port while the client does not run, and it is not the
// daemon that holds the port: where the core's connections to the client go. An error too where that cannot be seen.
func slipstreamStranger(port int) error {
	listeners, err := slipstreamListeners(port)
	if err != nil {
		return fmt.Errorf("slipstream: who listens on the client's port %d cannot be seen: %w", port, err)
	}
	if len(listeners) > 0 {
		return fmt.Errorf("slipstream: another program (user %d) took the client's port %d while the client did not run",
			listeners[0].uid, port)
	}
	return nil
}

// slipstreamOwnsSocket: the process has the socket of that inode open.
func slipstreamOwnsSocket(pid int, inode uint64) bool {
	directory := "/proc/" + strconv.Itoa(pid) + "/fd"
	entries, err := os.ReadDir(directory)
	if err != nil {
		return false
	}
	want := "socket:[" + strconv.FormatUint(inode, 10) + "]"
	for _, entry := range entries {
		if link, err := os.Readlink(directory + "/" + entry.Name()); err == nil && link == want {
			return true
		}
	}
	return false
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
