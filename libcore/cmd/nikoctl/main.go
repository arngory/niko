// Command nikoctl is Niko's command line to its desktop daemon nikod, for a Linux computer without the window
// (docs/roadmap.md, 1.69.0; docs/decisions.md, 2026-11-30): import, list, connect and disconnect, the system proxy of
// the user who runs it, the status and the core's log. It is a client of the daemon's API as the window
// (arngory/niko-desktop) is: NikoService (libcore/nikopb) and the core's daemon's StartedService and ManagedService,
// through the daemon's socket, or TCP on 127.0.0.1 in development mode (nikod run --listen).
//
// The store is each user's: the daemon names its caller to NikoService as its socket's credentials verified it (the
// uid, SO_PEERCRED), so nikoctl of each user sees that user's profiles and settings; development mode's caller is the
// user "local", whoever reaches the address.
package main

import (
	"io"
	"os"

	"golang.org/x/term"
)

func main() {
	os.Exit(newApp(os.Stdin, os.Stdout, os.Stderr, os.Getenv).run(os.Args[1:]))
}

// app is one run of nikoctl: its streams, its environment and what it changes on this computer for its user (the
// system proxy, platformProxy; a test's own).
type app struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	getenv         func(string) string
	// ru: the messages in Russian, as the window's are for a Russian locale; English otherwise
	ru bool
	// interactive: stdin is a terminal, which may be asked for an invite's PIN; readSecret reads it there without
	// echo (a test's own)
	interactive bool
	readSecret  func() (string, error)
	// systemProxy is this platform's system proxy of the user (proxy_linux.go, proxy_other.go); a test's own
	systemProxy func(*app) (systemProxy, error)
}

func newApp(stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) *app {
	a := &app{stdin: stdin, stdout: stdout, stderr: stderr, getenv: getenv, systemProxy: platformProxy}
	a.ru = russian(getenv)
	if f, ok := stdin.(*os.File); ok {
		if term.IsTerminal(int(f.Fd())) {
			a.interactive = true
			a.readSecret = func() (string, error) {
				secret, err := term.ReadPassword(int(f.Fd()))
				return string(secret), err
			}
		}
	}
	return a
}

// Exit codes: done, failed, the command line is wrong.
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)
