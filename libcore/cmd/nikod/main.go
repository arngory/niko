// Command nikod is Niko's desktop daemon: the core's daemon (the fork's experimental/boxdd) with NikoService beside
// its own services (docs/design/desktop-stage3.md). It imports libcore's subpackages only, not the root package, which is
// gomobile's.
package main

import (
	"runtime"

	"libcore/nikoredact"
	"libcore/nikoservice"

	"github.com/sagernet/sing-box/experimental/boxdd"
)

func main() {
	// the core's log and its reports without secrets (BG-10): the users' nodes and subscriptions set what else goes
	// (nikoservice/redact.go)
	boxdd.Main(boxdd.Options{Names: names(runtime.GOOS), Services: []boxdd.Service{nikoservice.Service()},
		LogFilter: nikoredact.Log})
}

// names are Niko's on the system (docs/design/desktop-stage3.md §6, «Имена»), so that Niko and sing-box for desktop
// live side by side on one machine. The window finds the daemon by them: on Windows <installation>\niko.exe starts
// <installation>\resources\daemon\niko-daemon.exe as its worker, which reaches the service's pipe; on Linux it opens
// the socket, as nikoctl does (its defaultSocket).
func names(system string) boxdd.Names {
	n := boxdd.Names{
		Service:               "niko-daemon",
		DisplayName:           "Niko",
		Description:           "Niko's service: the core, and each user's profiles and settings",
		Pipe:                  `\\.\pipe\ProtectedPrefix\Administrators\niko`,
		WorkerPipePrefix:      `\\.\pipe\niko-worker.`,
		ApplicationExecutable: "niko.exe",
		DaemonExecutable:      "niko-daemon.exe",
		PolicyKitPrefix:       "io.niko.daemon",
		UpdateProduct:         "Niko",
	}
	switch system {
	case "windows":
		n.WorkingDirectory = `C:\ProgramData\Niko`
	case "linux":
		// the working directory is root's alone (0700); the socket is outside it, in a directory every user enters
		n.WorkingDirectory = "/var/lib/niko"
		n.Socket = "/run/niko/niko.sock"
	}
	return n
}
