package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"libcore/nikopb"

	"github.com/sagernet/sing-box/daemon"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// defaultSocket is the daemon's socket as a service on Linux: <its working directory>/<its name>.sock (boxdd's
// listenEndpoint), /var/lib/sing-box-daemon by default, until Niko's names replace the core's (slice 14).
const defaultSocket = "/var/lib/sing-box-daemon/sing-box-daemon.sock"

// endpoint is where the daemon is: its socket, or TCP on this machine in development mode.
type endpoint struct {
	network string // unix or tcp
	address string
}

func (e endpoint) development() bool { return e.network == "tcp" }

func (e endpoint) String() string { return e.address }

// endpoint: the flags', else NIKOD_ADDRESS, else NIKOD_SOCKET, else the service's socket. A TCP address is this
// machine's alone: development mode checks no caller and carries the store's secrets in the clear.
func (a *app) endpoint(flags *endpointFlags) (endpoint, error) {
	address, socket := flags.address, flags.socket
	if address != "" && socket != "" {
		return endpoint{}, usageError{a.t("--address and --socket: one of them", "--address и --socket: что-то одно")}
	}
	if address == "" && socket == "" {
		address = a.getenv("NIKOD_ADDRESS")
		if address == "" {
			socket = a.getenv("NIKOD_SOCKET")
		}
	}
	if address != "" {
		host, port, err := net.SplitHostPort(address)
		if err == nil && port == "" {
			err = errors.New("no port")
		}
		if err != nil {
			return endpoint{}, usageError{fmt.Sprintf(a.t("the address %q is not HOST:PORT: %v",
				"адрес %q — не ХОСТ:ПОРТ: %v"), address, err)}
		}
		// localhost is 127.0.0.1 here, not a name for the resolver (hosts, else DNS) to answer
		if host == "localhost" {
			host = "127.0.0.1"
		}
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			return endpoint{}, usageError{fmt.Sprintf(a.t(
				"the address %q is not of this machine: development mode checks no caller, use 127.0.0.1",
				"адрес %q — не этой машины: режим разработки не проверяет вызывающего, используйте 127.0.0.1"),
				address)}
		}
		return endpoint{network: "tcp", address: net.JoinHostPort(host, port)}, nil
	}
	if socket == "" {
		if runtime.GOOS == "windows" {
			// the service's named pipe is the window's (slice 14); development mode is TCP
			return endpoint{}, usageError{a.t("on Windows give the daemon's address: --address 127.0.0.1:PORT",
				"на Windows укажите адрес службы: --address 127.0.0.1:ПОРТ")}
		}
		socket = defaultSocket
	}
	if abs, err := filepath.Abs(socket); err == nil {
		socket = abs
	}
	return endpoint{network: "unix", address: socket}, nil
}

// client is the daemon's API as nikoctl calls it: NikoService and the core's daemon's services, over one connection.
type client struct {
	endpoint endpoint
	conn     *grpc.ClientConn
	niko     nikopb.NikoServiceClient
	started  daemon.StartedServiceClient
	managed  daemon.ManagedServiceClient
}

func (c *client) Close() error { return c.conn.Close() }

// dial connects to the daemon. It first tries the endpoint itself, so that a daemon that does not run, or a socket
// the user may not open, is said as such and not as a failed call.
func (a *app) dial(flags *endpointFlags) (*client, error) {
	e, err := a.endpoint(flags)
	if err != nil {
		return nil, err
	}
	probe, err := net.DialTimeout(e.network, e.address, 3*time.Second)
	if err != nil {
		return nil, a.dialError(e, err)
	}
	probe.Close()
	target := e.address
	if e.network == "unix" {
		target = "unix://" + e.address
	}
	conn, err := grpc.NewClient(target, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, err
	}
	return &client{endpoint: e, conn: conn, niko: nikopb.NewNikoServiceClient(conn),
		started: daemon.NewStartedServiceClient(conn), managed: daemon.NewManagedServiceClient(conn)}, nil
}

// dialError says why the daemon cannot be reached.
func (a *app) dialError(e endpoint, err error) error {
	switch {
	case e.development() && refused(err):
		return a.fail("the service does not run at %s: start it in development mode (nikod run --listen %s -D DIR)",
			"служба не запущена на %s: запустите её в режиме разработки (nikod run --listen %s -D КАТАЛОГ)",
			e.address, e.address)
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOENT):
		return a.fail("the service does not run: no socket %s (%s)", "служба не запущена: нет сокета %s (%s)",
			e.address, a.startHint())
	case refused(err):
		return a.fail("the service does not run: nothing listens on its socket %s (%s)",
			"служба не запущена: её сокет %s никто не слушает (%s)", e.address, a.startHint())
	case errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM):
		// boxdd makes its working directory 0700: its socket there is root's alone; --socket puts it where a user
		// reaches it (boxdd makes the socket itself 0666)
		return a.fail("no permission to reach the service's socket %s: %v (the service's working directory is "+
			"root's alone: run it with a socket elsewhere, sudo nikod run -D /var/lib/sing-box-daemon --socket "+
			"/run/sing-box-daemon.sock, and give nikoctl --socket /run/sing-box-daemon.sock or NIKOD_SOCKET)",
			"нет прав на сокет службы %s: %v (рабочий каталог службы доступен только root: запустите её с сокетом "+
				"в другом месте, sudo nikod run -D /var/lib/sing-box-daemon --socket /run/sing-box-daemon.sock, и "+
				"укажите nikoctl --socket /run/sing-box-daemon.sock или NIKOD_SOCKET)", e.address, err)
	}
	return a.fail("the service at %s cannot be reached: %v", "служба на %s недоступна: %v", e.address, err)
}

// startHint says how the service is started on Linux, where Niko installs no unit of systemd yet (docs/roadmap.md,
// 1.69.0): as root in the service's working directory, or in development mode.
//
// boxdd makes its working directory 0700, so its socket there is root's alone: the hint puts the socket in /run,
// which boxdd's --socket allows (the socket itself it makes 0666).
func (a *app) startHint() string {
	return a.t("start it as root with a socket users reach: sudo nikod run -D /var/lib/sing-box-daemon --socket "+
		"/run/sing-box-daemon.sock, then nikoctl --socket /run/sing-box-daemon.sock (or NIKOD_SOCKET); or in "+
		"development mode, nikod run --listen 127.0.0.1:PORT -D DIR, with --address",
		"запустите её от root с сокетом, доступным пользователям: sudo nikod run -D /var/lib/sing-box-daemon "+
			"--socket /run/sing-box-daemon.sock, затем nikoctl --socket /run/sing-box-daemon.sock (или NIKOD_SOCKET); "+
			"или в режиме разработки, nikod run --listen 127.0.0.1:ПОРТ -D КАТАЛОГ, с --address")
}

// callError says what a call's failure means for the user. The store is each user's, as the daemon names its caller
// (NikoService's verifiedCaller): one it does not is refused UNAUTHENTICATED.
func (a *app) callError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return a.fail("the service did not answer in time", "служба не ответила вовремя")
	}
	s, ok := status.FromError(err)
	if !ok {
		return err
	}
	// the daemon's words may carry a provider's (a subscription's answer): as the terminal may show them
	message := plain(s.Message())
	switch s.Code() {
	case codes.Unauthenticated:
		return a.fail("the service did not verify who calls, so it has no profiles or settings for them: %s",
			"служба не проверила, кто вызывает, и профилей и настроек для него у неё нет: %s", message)
	case codes.Unimplemented:
		if message == "" {
			return a.fail("the service does not do that", "служба этого не умеет")
		}
	case codes.Unavailable:
		return a.fail("the service does not answer: %s", "служба не отвечает: %s", message)
	case codes.PermissionDenied:
		return a.fail("%s (the core is its owner's, the user who connected last)",
			"%s (ядром распоряжается его владелец — пользователь, подключившийся последним)", message)
	}
	if message == "" {
		return errors.New(s.Code().String())
	}
	return errors.New(message)
}

// storeRefused: the store refused the call for its caller, whom the daemon did not name (callError).
func storeRefused(err error) bool {
	return status.Code(err) == codes.Unauthenticated
}

// short is the time of a quick call; connect's start may download rule-sets and open a TUN, an import registers
// with a node and fetches subscriptions (the window's _long and _tasks).
const (
	shortCall   = 10 * time.Second
	connectCall = 90 * time.Second
	taskCall    = 3 * time.Minute
	// testCall: a test's own limit is the daemon's 10 minutes
	testCall = 11 * time.Minute
)
