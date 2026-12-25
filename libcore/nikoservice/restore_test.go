package nikoservice

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sagernet/sing-box/daemon"
	"github.com/sagernet/sing-box/experimental/boxdd"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/protocol/knock"
	dnsttTransport "github.com/sagernet/sing-box/transport/dnstt"
)

// restoreHost is the daemon as NikoService's New sees it before it serves: no core runs, none is started here.
type restoreHost struct {
	ctx  context.Context
	root string
}

func (h restoreHost) Context() context.Context               { return h.ctx }
func (h restoreHost) StartedService() *daemon.StartedService { return nil }
func (h restoreHost) Logger() log.ContextLogger              { return log.NewNOPFactory().Logger() }
func (h restoreHost) StartService(context.Context, string, *boxdd.SystemProxy, func() error) error {
	return nil
}
func (h restoreHost) UserDirectory(id string) string { return daemonHome(h.root)(id) }
func (h restoreHost) Private() bool                  { return false }
func (h restoreHost) Lifecycle() uint64              { return 0 }
func (h restoreHost) OnClose(func())                 {}
func (h restoreHost) Caller(ctx context.Context) (boxdd.Caller, error) {
	return developmentCaller(ctx)
}

// A daemon started again with its core running before (was_running) restores the owner's last config before any
// call of NikoService: the service, made first, has handed the core the device keys of the owner's nodes from the
// store on the disk, so the knock (spa_v2.device_key_ref) and dnsauth find them; no other user's, and none without
// an owner or without the owner's store.
func TestRestoreKeys(t *testing.T) {
	// read before the restarts change the working directory
	payload, bundle := golden(t, "payloads/every-kind/payload.json"), golden(t, "invites/rcdev1-user.txt")
	node := &fakeNode{payload: payload}
	s, client := nodeServer(t, node)
	root := s.users.root
	if r := importWith(t, client, bundle, ""); r.Code != 0 {
		t.Fatalf("the import: %v", r)
	}
	ref := "raycontrol:" + strings.Repeat("11", 16) + ":" + strings.Repeat("33", 8)

	// a daemon of its own on the same directory, as after a restart: the keys of this process gone, the store on
	// the disk; a service made by Service().New with the daemon's working directory as boxdd leaves it
	restart := func(root, owner string) error {
		t.Helper()
		knock.RetainDeviceKeys(nil)
		if _, err := knock.DeviceKey(ref); err == nil {
			t.Fatal("the key is still in the core")
		}
		if owner != "" {
			if err := os.WriteFile(filepath.Join(root, "owner.json"), []byte(owner), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		t.Chdir(root)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		if _, err := Service().New(restoreHost{ctx, root}); err != nil {
			t.Fatal(err)
		}
		// what New logged, said again
		return (&server{users: localUsers(root, nil)}).restoreKeys()
	}

	// no owner yet: nothing to restore, no key
	restart(root, "")
	if _, err := knock.DeviceKey(ref); err == nil {
		t.Fatal("a key without an owner")
	}
	// another user owns the daemon: not this store's keys
	restart(root, `{"user_id": "S-1-5-21-0-0-0-1001", "session_id": 1}`)
	if _, err := knock.DeviceKey(ref); err == nil {
		t.Fatal("a key of a user who does not own the daemon")
	}
	// the store's user owns it (development mode's "local", as the store's caller): the knock's key and dnsauth's
	restart(root, `{"user_id": "local"}`)
	if key, err := knock.DeviceKey(ref); err != nil || hex.EncodeToString(key) != strings.Repeat("44", 32) {
		t.Fatalf("the knock's key: %x %v", key, err)
	}
	if key, err := dnsttTransport.ResolveDeviceKey("", ref); err != nil || len(key) != 32 {
		t.Fatalf("dnsauth's key: %v", err)
	}
	// the restored config may be of a build before the users' key spaces (ref, of none): the keys stand under the
	// owner's space too, and those of none go with the owner's next Connect
	scoped := "raycontrol:" + spaceOf("local") + ":" + strings.Repeat("11", 16) + ":" + strings.Repeat("33", 8)
	knock.RetainDeviceKeys(nil)
	again := &server{users: localUsers(root, nil)}
	if err := again.restoreKeys(); err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{ref, scoped} {
		if _, err := knock.DeviceKey(r); err != nil {
			t.Fatalf("restored, %s: %v", r, err)
		}
	}
	again.dropRestoredRefs(again.users.opened()[0])
	if _, err := knock.DeviceKey(ref); err == nil {
		t.Fatal("the reference of no space outlived the owner's Connect")
	}
	if _, err := knock.DeviceKey(scoped); err != nil {
		t.Fatalf("the owner's own reference: %v", err)
	}

	// a node the store holds sealed by another machine or account: no key, the restore needing it fails as before,
	// and the daemon says which node waits for a new invite
	sealedNode := &fakeNode{payload: payload}
	other, otherClient := nodeServer(t, sealedNode)
	other.users.sealer = elsewhere{}
	if r := importWith(t, otherClient, bundle, ""); r.Code != 0 {
		t.Fatalf("the import: %v", r)
	}
	err := restart(other.users.root, `{"user_id": "local"}`)
	if _, keyErr := knock.DeviceKey(ref); keyErr == nil || err == nil || !strings.Contains(err.Error(), strings.Repeat("11", 16)) {
		t.Fatalf("a node sealed elsewhere: %v, the key's %v", err, keyErr)
	}
	knock.RetainDeviceKeys(nil)
}

// elsewhere seals as another machine's DPAPI would: what it sealed no sealer here opens.
type elsewhere struct{}

func (elsewhere) Name() string { return "dpapi" }
func (elsewhere) Seal(plain []byte) ([]byte, error) {
	return append([]byte("elsewhere:"), plain...), nil
}
func (elsewhere) Open(sealed []byte) ([]byte, error) { return nil, errors.New("not this machine's") }
