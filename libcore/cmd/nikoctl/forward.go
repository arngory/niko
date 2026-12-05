package main

import (
	"context"
	"flag"
	"fmt"
	"slices"
	"strings"

	"libcore/nikopb"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// forward: the local forwards, the setting forwards of the daemon (nikoconf's forward.go): a listener on
// 127.0.0.1:PORT, TCP, UDP or both, whose traffic goes to one HOST:PORT through the connected profile, for a program
// that speaks no proxy protocol and for measurements with the system's own tools.
//
//	nikoctl forward add udp:5353=1.1.1.1:53 tcp:2222=host.example:22
//	nikoctl forward list
//	nikoctl forward remove udp:5353        (or 5353: every forward of the port; or all)
//	nikoctl forward add --any-local-user udp:5355=192.0.2.1:3478
//
// A forward asks for no login and listens on 127.0.0.1 alone. A TCP forward on Linux takes the connections of the
// user who connected and no other's; on Windows any local user reaches it, and the daemon has none beside a
// password of the local proxy's, which it would be the way around. A UDP forward can be used by any program of any
// user of this computer, everywhere: nothing in a datagram tells whose it is. Beside the local proxy's password, and
// in a daemon that serves the whole computer, the daemon takes a UDP forward only with the word any-local-user after
// its line, which add --any-local-user writes.
//
// The daemon says what a forward may be (INVALID_ARGUMENT; its two refusals of a forward that is everyone's are said
// here in the run's language). The core takes the forwards when it starts: every change says that it waits for the
// next connect.
func (a *app) forwardCommand(flags *endpointFlags, args []string) error {
	set := flag.NewFlagSet("forward", flag.ContinueOnError)
	anyUser := set.Bool("any-local-user", false, "")
	args, err := parse(set, flags, args)
	if err != nil {
		return err
	}
	usage := usageError{a.t("forward takes list, add [--any-local-user] tcp|udp|both:PORT=HOST:PORT... or remove tcp|udp|both:PORT|PORT|all...",
		"forward принимает list, add [--any-local-user] tcp|udp|both:ПОРТ=ХОСТ:ПОРТ... или remove tcp|udp|both:ПОРТ|ПОРТ|all...")}
	if len(args) == 0 {
		return usage
	}
	action, specs := args[0], args[1:]
	if *anyUser && action != "add" {
		return usage
	}
	switch action {
	case "list":
		if len(specs) != 0 {
			return usage
		}
	case "add", "remove":
		if len(specs) == 0 {
			return usage
		}
		for _, spec := range specs {
			if strings.TrimSpace(spec) == "" || strings.ContainsAny(spec, "\r\n") {
				return usage
			}
		}
	default:
		return usage
	}
	c, err := a.dial(flags)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), shortCall)
	defer cancel()
	settings, err := c.niko.GetSettings(ctx, &nikopb.Empty{})
	if err != nil {
		return a.callError(err)
	}
	lines := forwardLines(settings.Forwards)
	switch action {
	case "list":
		a.sayForwards(lines)
		return nil
	case "add":
		for _, spec := range specs {
			line := strings.Join(strings.Fields(spec), " ")
			// the flag is the word after a line with UDP; a TCP forward has no such word
			if *anyUser && forwardHasUDP(line) && len(strings.Fields(line)) == 1 {
				line += " " + forwardAnyUser
			}
			lines = append(lines, line)
		}
	case "remove":
		for _, spec := range specs {
			kept := lines[:0:0]
			for _, line := range lines {
				if !forwardNamed(line, spec) {
					kept = append(kept, line)
				}
			}
			if len(kept) == len(lines) && spec != "all" {
				return a.fail("no forward %s (nikoctl forward list)", "нет проброса %s (nikoctl forward list)", plain(spec))
			}
			lines = kept
		}
	}
	settings, err = c.niko.UpdateSettings(ctx, &nikopb.SettingsUpdate{
		Settings: &nikopb.Settings{Forwards: strings.Join(lines, "\n")}, Fields: []string{"forwards"}})
	if err != nil {
		return a.forwardError(err)
	}
	a.sayForwards(forwardLines(settings.Forwards))
	if action == "add" && slices.ContainsFunc(forwardLines(settings.Forwards), forwardHasUDP) {
		a.say("A UDP forward can be used by any program of any user of this computer",
			"Пробросом UDP может пользоваться любая программа любого пользователя этого компьютера")
	}
	a.say("Applied on the next connect: a running core keeps the forwards it started with (nikoctl disconnect, nikoctl connect)",
		"Применится при следующем подключении: работающее ядро держит пробросы, с которыми запущено (nikoctl disconnect, nikoctl connect)")
	return nil
}

// forwardAnyUser is the word after a forward's line that says its UDP listener is every local user's (the daemon's
// nikoconf.Forward.AnyLocalUser).
const forwardAnyUser = "any-local-user"

// forwardHasUDP reports whether a setting's line is a forward with a UDP listener.
func forwardHasUDP(line string) bool {
	network, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(line)), ":")
	return network == "udp" || network == "both"
}

// forwardError is the daemon's refusal of the forwards, its two refusals of a forward every local user could use in
// the run's language: what to do about them is nikoctl's to say, in nikoctl's own commands.
func (a *app) forwardError(err error) error {
	message := status.Convert(err).Message()
	if status.Code(err) != codes.InvalidArgument {
		return a.callError(err)
	}
	forward, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(message, "forwards: "), "the forward "), ": ")
	switch {
	case strings.Contains(message, "a UDP forward can be used by any program of any user of this computer"):
		why := a.t("the local proxy has a password", "у локального прокси есть пароль")
		if strings.Contains(message, "this daemon serves every user") {
			why = a.t("this daemon serves every user of the computer", "этот демон обслуживает всех пользователей компьютера")
		}
		return a.fail("%s: a UDP forward can be used by any program of any user of this computer, and %s. If that is "+
			"what you want, add it with --any-local-user (nikoctl forward add --any-local-user %s); or forward TCP alone",
			"%s: пробросом UDP может пользоваться любая программа любого пользователя этого компьютера, а %s. Если "+
				"это и нужно, добавьте его с --any-local-user (nikoctl forward add --any-local-user %s); либо "+
				"пробрасывайте только TCP", plain(forward), why, plain(forward))
	case strings.Contains(message, "the local proxy has a password and a TCP forward has none"):
		return a.fail("%s: the local proxy has a password and a TCP forward has none: on this system nothing tells "+
			"the users of the computer apart, and every one of them could use the forward, around that password. "+
			"Remove the forward or the local proxy's password",
			"%s: у локального прокси есть пароль, а у проброса TCP его нет: в этой системе пользователей компьютера "+
				"различить нечем, и пробросом мог бы пользоваться любой из них, в обход пароля. Уберите проброс "+
				"или пароль локального прокси", plain(forward))
	}
	return a.callError(err)
}

// forwardLines are the setting's lines that are not empty.
func forwardLines(setting string) []string {
	var lines []string
	for _, line := range strings.Split(setting, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// forwardNamed reports whether remove's argument names the setting's line: the line itself, its listener
// (udp:5353), its port alone (5353: every network's) or all.
func forwardNamed(line, spec string) bool {
	line, spec = strings.ToLower(strings.Join(strings.Fields(line), " ")), strings.ToLower(strings.Join(strings.Fields(spec), " "))
	// the line without its any-local-user names it too
	bare, _, _ := strings.Cut(line, " ")
	listener, _, _ := strings.Cut(bare, "=")
	_, port, _ := strings.Cut(listener, ":")
	return spec == "all" || spec == line || spec == bare || spec == listener || spec == port
}

// sayForwards prints the forwards, one a line, as add takes them and with what each is.
func (a *app) sayForwards(lines []string) {
	if len(lines) == 0 {
		a.say("No forwards", "Пробросов нет")
		return
	}
	for _, line := range lines {
		bare, word, _ := strings.Cut(strings.Join(strings.Fields(line), " "), " ")
		listener, target, _ := strings.Cut(bare, "=")
		network, port, _ := strings.Cut(listener, ":")
		what := strings.ToUpper(network)
		if strings.EqualFold(network, "both") {
			what = a.t("TCP and UDP", "TCP и UDP")
		}
		if strings.EqualFold(word, forwardAnyUser) {
			what += a.t(", UDP for any local user", ", UDP для любого локального пользователя")
		}
		fmt.Fprintf(a.stdout, "%s\t127.0.0.1:%s (%s) -> %s\n", plain(line), plain(port), what, plain(target))
	}
}
