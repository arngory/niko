package nikoservice

import (
	"net"
	"regexp"
	"strings"

	"libcore/nikoconf"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The forwards' part of Connect (nikoconf's forward.go has what a forward is).

// loopback6 reports whether the computer has ::1 to listen on: a forward holds its port there too, and where IPv6 is
// off (no address family, or no address on the loopback) a listener on ::1 would fail the core's start. Asked
// before each connect that has forwards, by taking a port of ::1 for a moment; any failure is "none", and the
// forwards are on 127.0.0.1 alone until the next connect. A variable for the tests.
var loopback6 = func() bool {
	listener, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		return false
	}
	listener.Close()
	return true
}

// noLoopback6 is nikoconf's Input.NoLoopback6 for the settings: asked only where there is a forward to build.
func noLoopback6(settings nikoconf.Settings) bool {
	return strings.TrimSpace(settings.Forwards) != "" && !loopback6()
}

// forwardListener finds a forward's inbound in the core's error: forward-tcp-2222, forward-udp6-5353.
var forwardListener = regexp.MustCompile(`\bforward-(tcp|udp)(6?)-([0-9]+)\b`)

// forwardTaken makes the core's failure to start on a forward's port say so, where that is what it is: a port
// another program holds (another user's, taken while this one was not connected, as much as the user's own) fails
// the core's start whole, and the core's words for it name an inbound's tag and a system call:
//
//	start inbound/direct[forward-tcp-2222]: listen tcp 127.0.0.1:2222: bind: address already in use
//
// The connect fails as it did, and is not made without the forward: a forward the user asked for and has not would
// send what they meant for the profile to whoever holds the port, in silence. Another error is the core's own.
func forwardTaken(err error, forwards string) error {
	if err == nil {
		return nil
	}
	text := err.Error()
	// the systems' words for EADDRINUSE: Linux, macOS; Windows
	if !strings.Contains(text, "address already in use") && !strings.Contains(text, "Only one usage of each socket address") {
		return err
	}
	found := forwardListener.FindStringSubmatch(text)
	if found == nil {
		return err
	}
	list, parseErr := nikoconf.ParseForwards(forwards)
	if parseErr != nil {
		return err
	}
	address := "127.0.0.1"
	if found[2] != "" {
		address = "[::1]"
	}
	for _, f := range list {
		tag := f.Tag(found[1])
		if found[2] != "" {
			tag = f.Tag6(found[1])
		}
		if tag != found[0] || f.Network != found[1] && f.Network != nikoconf.ForwardBoth {
			continue
		}
		code := status.Code(err)
		if code == codes.OK || code == codes.Unknown {
			code = codes.FailedPrecondition
		}
		return status.Errorf(code, "port %d of the forward %s is taken by another program (%s:%d, %s): not connected; "+
			"free the port, or remove the forward (nikoctl forward remove %s:%d)", f.Listen, f, address, f.Listen,
			strings.ToUpper(found[1]), f.Network, f.Listen)
	}
	return err
}
