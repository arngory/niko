//go:build !android

package nikonet

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A network left for another of the same addresses, before anything has settled: the first look after it does not take
// it for the one before. In a network namespace of its own, which some systems give to nobody but root.
func TestWatchMoved(t *testing.T) {
	const inside = "NIKONET_TEST_INSIDE"
	if os.Getenv(inside) == "" {
		if _, err := exec.LookPath("ip"); err != nil {
			t.Skip(err)
		}
		self := exec.Command("/proc/self/exe", "-test.run=^TestWatchMoved$", "-test.v")
		self.Env = append(os.Environ(), inside+"=1")
		self.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET,
			UidMappings: []syscall.SysProcIDMap{{HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{HostID: os.Getgid(), Size: 1}}}
		out, err := self.CombinedOutput()
		t.Logf("%s", out)
		if _, ran := err.(*exec.ExitError); err != nil && !ran {
			t.Skip("no namespace: ", err)
		} else if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(out), "--- SKIP") {
			t.Skip("not in a namespace of its own")
		}
		return
	}
	if out, err := exec.Command("ip", "link", "add", "home0", "type", "dummy").CombinedOutput(); err != nil {
		t.Skipf("no interface of its own: %s", out)
	}
	enter := func(mac string) {
		t.Helper()
		out, err := exec.Command("sh", "-e", "-c", `ip link set home0 down; ip link set home0 up
			ip addr replace 192.168.1.2/24 dev home0
			ip route replace default via 192.168.1.1
			ip neigh replace 192.168.1.1 lladdr `+mac+` dev home0 nud permanent`).CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v", out, err)
		}
	}
	enter("02:00:00:00:00:01")
	moved, changed := make(chan struct{}, 64), make(chan struct{}, 64)
	tell := func(c chan struct{}) func() {
		return func() {
			select {
			case c <- struct{}{}:
			default:
			}
		}
	}
	w, err := Watch(tell(moved), tell(changed))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	home := w.Now()
	if home.Key == "" || home.Interface != "home0" {
		t.Fatalf("%+v", home)
	}
	time.Sleep(3 * time.Second)
	for len(moved) > 0 {
		<-moved
	}
	for len(changed) > 0 {
		<-changed
	}
	enter("02:00:00:00:00:02")
	left := time.Now()
	for seen := false; !seen; {
		select {
		case <-moved:
			seen = w.Now().Key != home.Key
		case <-time.After(time.Second):
			t.Fatal("not told of a network left")
		}
	}
	if after := time.Since(left); after > 900*time.Millisecond {
		t.Errorf("told %v after", after)
	}
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Fatal("not told once it had settled")
	}
	if now := w.Now(); now.Key == "" || now.Key == home.Key || now.Gateway != home.Gateway {
		t.Fatalf("%+v", now)
	}
}
