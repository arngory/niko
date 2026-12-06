package main

import (
	"strings"
	"testing"
)

func TestForwardCommand(t *testing.T) {
	d := newFakeDaemon()
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	if out := c.ok("forward", "list"); out != "No forwards\n" {
		t.Fatalf("none: %q", out)
	}
	out := c.ok("forward", "add", "udp:5353=192.0.2.53:53", " TCP:2222=host.example:22 ")
	for _, want := range []string{"udp:5353=192.0.2.53:53\tlocalhost:5353 (UDP) -> 192.0.2.53:53\n",
		"TCP:2222=host.example:22\tlocalhost:2222 (TCP) -> host.example:22\n", "Applied on the next connect"} {
		if !strings.Contains(out, want) {
			t.Fatalf("add has no %q:\n%s", want, out)
		}
	}
	if d.settings.Forwards != "udp:5353=192.0.2.53:53\nTCP:2222=host.example:22" || len(d.updates) != 1 ||
		len(d.updates[0].Fields) != 1 || d.updates[0].Fields[0] != "forwards" {
		t.Fatalf("the setting: %q, %v", d.settings.Forwards, d.updates)
	}
	c.ok("forward", "add", "both:5354=[2001:db8::53]:53", "tcp:5353=192.0.2.53:53")
	if out = c.ok("forward", "list"); strings.Count(out, "\n") != 4 || strings.Contains(out, "Applied") ||
		!strings.Contains(out, "localhost:5354 (TCP and UDP) -> [2001:db8::53]:53\n") {
		t.Fatalf("list:\n%s", out)
	}
	// what the daemon refuses, in its words; nothing changed
	if stderr := c.fails(exitError, "forward", "add", "tcp:0.0.0.0:7000=192.0.2.1:7"); !strings.Contains(stderr, "127.0.0.1 and ::1 alone") {
		t.Fatalf("refused: %s", stderr)
	}
	// by the listener: that network's alone; by the port: every network's
	if out = c.ok("forward", "remove", "udp:5353"); strings.Contains(out, "udp:5353") || !strings.Contains(out, "tcp:5353=") ||
		!strings.Contains(out, "Applied on the next connect") {
		t.Fatalf("remove udp:5353:\n%s", out)
	}
	c.ok("forward", "add", "udp:5353=192.0.2.53:53")
	c.ok("forward", "remove", "5353", "tcp:2222")
	if d.settings.Forwards != "both:5354=[2001:db8::53]:53" {
		t.Fatalf("after remove: %q", d.settings.Forwards)
	}
	// none such: said, and what the same command named before it stays
	updates := len(d.updates)
	if stderr := c.fails(exitError, "forward", "remove", "5354", "udp:9"); !strings.Contains(stderr, "no forward udp:9") ||
		len(d.updates) != updates || d.settings.Forwards == "" {
		t.Fatalf("no such forward: %s, %q", stderr, d.settings.Forwards)
	}
	c.ok("forward", "remove", "both:5354=[2001:db8::53]:53")
	c.ok("forward", "add", "udp:5353=192.0.2.53:53", "tcp:2222=host.example:22")
	if out = c.ok("forward", "remove", "all"); !strings.HasPrefix(out, "No forwards\n") || d.settings.Forwards != "" {
		t.Fatalf("remove all:\n%s", out)
	}
	// all of none is no error
	c.ok("forward", "remove", "all")
	for _, args := range [][]string{{"forward"}, {"forward", "add"}, {"forward", "remove"}, {"forward", "list", "x"},
		{"forward", "set", "udp:5353=192.0.2.53:53"}, {"forward", "add", "udp:5353=192.0.2.53:53\ntcp:1=x:1"}} {
		c.fails(exitUsage, args...)
	}
	ru := newCLI(t, "NIKOD_ADDRESS", c.env["NIKOD_ADDRESS"], "LANG", "ru_RU.UTF-8")
	if out = ru.ok("forward", "add", "both:5354=192.0.2.53:53"); !strings.Contains(out, "(TCP и UDP)") ||
		!strings.Contains(out, "Применится при следующем подключении") {
		t.Fatalf("in Russian:\n%s", out)
	}
	if out = ru.ok("forward", "remove", "all"); !strings.Contains(out, "Пробросов нет") {
		t.Fatalf("in Russian:\n%s", out)
	}
}

// A UDP forward is every local user's, and nikoctl says so when one is added. Where the daemon takes a forward that
// is every local user's only with its any-local-user (beside the local proxy's password, in a daemon that serves the
// whole computer), the refusal is said in the run's language with the command that adds it, and add
// --any-local-user writes the word after the lines. A TCP forward is such a one where the daemon cannot keep it to
// its user (Windows); where it can, the daemon refuses the word on it, and nikoctl says that too.
func TestForwardAnyLocalUser(t *testing.T) {
	d := newFakeDaemon()
	c := newCLI(t, "NIKOD_ADDRESS", d.serveTCP(t))
	ru := newCLI(t, "NIKOD_ADDRESS", c.env["NIKOD_ADDRESS"], "LANG", "ru_RU.UTF-8")
	out := c.ok("forward", "add", "udp:5353=192.0.2.53:53")
	if !strings.Contains(out, "A UDP forward can be used by any program of any user of this computer\n") {
		t.Fatalf("a UDP forward added:\n%s", out)
	}
	if out = c.ok("forward", "add", "tcp:2222=host.example:22"); !strings.Contains(out, "A UDP forward can be used") {
		t.Fatalf("a TCP forward added beside a UDP one:\n%s", out)
	}
	c.ok("forward", "remove", "all")
	if out = c.ok("forward", "add", "tcp:2222=host.example:22"); strings.Contains(out, "A UDP forward") {
		t.Fatalf("a TCP forward added:\n%s", out)
	}
	c.ok("forward", "remove", "all")

	for guard, why := range map[string][2]string{
		"the local proxy has a password":                {"and the local proxy has a password.", "а у локального прокси есть пароль."},
		"this daemon serves every user of the computer": {"and this daemon serves every user of the computer.", "а этот демон обслуживает всех пользователей компьютера."},
	} {
		d.forwardGuard = guard
		stderr := c.fails(exitError, "forward", "add", "both:5354=192.0.2.53:53")
		for _, want := range []string{"both:5354=192.0.2.53:53: a UDP forward can be used by any program of any user of this computer, " + why[0],
			"nikoctl forward add --any-local-user both:5354=192.0.2.53:53", "or forward TCP alone"} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("%s: no %q in\n%s", guard, want, stderr)
			}
		}
		stderr = ru.fails(exitError, "forward", "add", "udp:5353=192.0.2.53:53")
		for _, want := range []string{"udp:5353=192.0.2.53:53: пробросом UDP может пользоваться любая программа любого пользователя этого компьютера, " + why[1],
			"nikoctl forward add --any-local-user udp:5353=192.0.2.53:53", "либо пробрасывайте только TCP"} {
			if !strings.Contains(stderr, want) {
				t.Fatalf("%s, in Russian: no %q in\n%s", guard, want, stderr)
			}
		}
		if d.settings.Forwards != "" {
			t.Fatalf("%s: set all the same: %q", guard, d.settings.Forwards)
		}
	}
	// the flag: the word after each line that has none; this daemon keeps a TCP forward to its user and refuses the
	// word on one, and nothing is set
	stderr := c.fails(exitError, "forward", "add", "--any-local-user", "udp:5353=192.0.2.53:53", "tcp:2222=host.example:22")
	for _, want := range []string{"tcp:2222=host.example:22: --any-local-user is not for a TCP forward here: only the user who connected can use it",
		"Add it without (nikoctl forward add tcp:2222=host.example:22)"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("the flag on a TCP forward that is its user's: no %q in\n%s", want, stderr)
		}
	}
	if stderr = ru.fails(exitError, "forward", "add", "tcp:2222=host.example:22 any-local-user"); !strings.Contains(stderr,
		"tcp:2222=host.example:22: --any-local-user не для проброса TCP здесь") || d.settings.Forwards != "" {
		t.Fatalf("in Russian: %q\n%s", d.settings.Forwards, stderr)
	}
	c.ok("forward", "add", "tcp:2222=host.example:22")
	out = c.ok("forward", "add", "--any-local-user", "udp:5353=192.0.2.53:53", "both:5354=192.0.2.53:53")
	if d.settings.Forwards != "tcp:2222=host.example:22\nudp:5353=192.0.2.53:53 any-local-user\nboth:5354=192.0.2.53:53 any-local-user" {
		t.Fatalf("the setting: %q", d.settings.Forwards)
	}
	for _, want := range []string{"udp:5353=192.0.2.53:53 any-local-user\tlocalhost:5353 (UDP, for any local user) -> 192.0.2.53:53\n",
		"tcp:2222=host.example:22\tlocalhost:2222 (TCP) -> host.example:22\n",
		"localhost:5354 (TCP and UDP, UDP for any local user) -> 192.0.2.53:53\n"} {
		if !strings.Contains(out, want) {
			t.Fatalf("add --any-local-user has no %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "A TCP forward with any-local-user") {
		t.Fatalf("no TCP forward has the word:\n%s", out)
	}
	if out = ru.ok("forward", "list"); !strings.Contains(out, "(UDP, для любого локального пользователя)") {
		t.Fatalf("in Russian:\n%s", out)
	}
	// the word written by hand is the same, and a line is named with it or without
	c.ok("forward", "add", "udp:5355=192.0.2.1:3478  any-local-user")
	c.ok("forward", "remove", "udp:5355=192.0.2.1:3478", "udp:5353=192.0.2.53:53 any-local-user", "5354")
	if d.settings.Forwards != "tcp:2222=host.example:22" {
		t.Fatalf("after remove: %q", d.settings.Forwards)
	}
	// the flag is add's alone
	c.fails(exitUsage, "forward", "list", "--any-local-user")
	c.fails(exitUsage, "forward", "remove", "--any-local-user", "all")

	// a daemon that cannot keep a TCP forward to its user (the system service of Windows): a TCP forward is every
	// local user's there, refused without the word as a UDP one is, with no "forward TCP alone" for a way out, and
	// taken with it
	c.ok("forward", "remove", "all")
	d.forwardOpen, d.forwardGuard = true, "this daemon serves every user of the computer"
	for spec, what := range map[string][2]string{
		"tcp:2222=host.example:22": {"a TCP forward on this system can be used by any program of any user of this computer, and this daemon serves every user of the computer.",
			"пробросом TCP в этой системе может пользоваться любая программа любого пользователя этого компьютера, а этот демон обслуживает всех пользователей компьютера."},
		"both:5354=192.0.2.53:53": {"a forward, TCP as UDP on this system, can be used by any program", "пробросом, и TCP, и UDP, в этой системе может пользоваться любая программа"},
		"udp:5353=192.0.2.53:53":  {"a UDP forward can be used by any program", "пробросом UDP может пользоваться любая программа"},
	} {
		stderr = c.fails(exitError, "forward", "add", spec)
		if !strings.Contains(stderr, spec+": "+what[0]) || !strings.Contains(stderr, "nikoctl forward add --any-local-user "+spec+")") ||
			strings.Contains(stderr, "forward TCP alone") {
			t.Fatalf("%s where TCP is every user's:\n%s", spec, stderr)
		}
		if stderr = ru.fails(exitError, "forward", "add", spec); !strings.Contains(stderr, spec+": "+what[1]) ||
			strings.Contains(stderr, "только TCP") {
			t.Fatalf("%s, in Russian:\n%s", spec, stderr)
		}
	}
	if d.settings.Forwards != "" {
		t.Fatalf("set all the same: %q", d.settings.Forwards)
	}
	out = c.ok("forward", "add", "--any-local-user", "tcp:2222=host.example:22")
	if d.settings.Forwards != "tcp:2222=host.example:22 any-local-user" ||
		!strings.Contains(out, "tcp:2222=host.example:22 any-local-user\tlocalhost:2222 (TCP, for any local user) -> host.example:22\n") ||
		!strings.Contains(out, "A TCP forward with any-local-user can be used by any program of any user of this computer\n") ||
		strings.Contains(out, "A UDP forward") {
		t.Fatalf("a TCP forward with the word: %q\n%s", d.settings.Forwards, out)
	}
	if out = ru.ok("forward", "add", "tcp:2223=host.example:22 any-local-user"); !strings.Contains(out,
		"Пробросом TCP с any-local-user может пользоваться любая программа любого пользователя этого компьютера") {
		t.Fatalf("in Russian:\n%s", out)
	}
}
