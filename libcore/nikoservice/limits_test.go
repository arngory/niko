package nikoservice

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"libcore/nikopb"
	"libcore/nikostore"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
)

// taskRefused is the error a task's stream ends with before any step of it.
func taskRefused(stream grpc.ServerStreamingClient[nikopb.TaskProgress], err error) error {
	if err != nil {
		return err
	}
	_, err = stream.Recv()
	return err
}

// One import or update a user asked for at a time. A task goes on in the daemon after its stream ends, holding its
// input or a subscription's answer, so a user who opened and dropped streams had as many tasks as it liked in a daemon
// that serves every user: the second is refused (ABORTED) before anything of it is kept, while the first one runs,
// whatever became of the first one's stream. Another user's tasks are that user's own.
func TestOneTaskOfAUser(t *testing.T) {
	p := &provider{}
	web := httptest.NewServer(p)
	defer web.Close()
	hold := make(chan struct{})
	p.hold = hold
	p.answer(http.StatusOK, links("socks5://192.0.2.1:1080#one"), nil)

	root := t.TempDir()
	s := storeServer(root)
	host := &userHost{home: daemonHome(root)}
	s.users = newUsers(root, host.home, verifiedCaller(host.Caller), nil)
	// the first user owns the daemon: the provider here is on this computer
	s.daemonOwner = func() string { return "1000" }
	client := serve(t, s)
	as := func(who string) context.Context {
		return metadata.AppendToOutgoingContext(context.Background(), "test-transport-user", who)
	}
	imported := func(who, text string) error {
		stream, err := client.Import(as(who), &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: text}})
		if err != nil {
			return err
		}
		for {
			if _, err = stream.Recv(); err != nil {
				break
			}
		}
		if err.Error() == "EOF" {
			return nil
		}
		return err
	}
	asked := func() int {
		p.mu.Lock()
		defer p.mu.Unlock()
		return len(p.agents)
	}

	// a subscription's import that waits for its provider, and whose caller is gone
	ctx, cancel := context.WithCancel(as("1000"))
	if _, err := client.Import(ctx, &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: web.URL + "/sub/fake-token"}}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for asked() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the provider was never asked")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	time.Sleep(50 * time.Millisecond)

	groups := func(who string) int {
		list, err := client.ListGroups(as(who), &nikopb.Empty{})
		if err != nil {
			t.Fatal(err)
		}
		return len(list.Groups)
	}
	if n := groups("1000"); n != 2 {
		t.Fatalf("%d groups", n)
	}
	// the same user's next ones, of every kind: refused, nothing kept, the provider not asked again
	for i := 0; i < 3; i++ {
		for name, err := range map[string]error{
			"profiles":       imported("1000", socksLink),
			"a subscription": imported("1000", web.URL+"/sub/another-fake"),
		} {
			if code(err) != codes.Aborted || !strings.Contains(err.Error(), "an import runs already") {
				t.Fatalf("%s while a task runs: %v", name, err)
			}
		}
	}
	if list, err := client.ListProfiles(as("1000"), &nikopb.ListProfilesRequest{}); err != nil || len(list.Profiles) != 0 ||
		groups("1000") != 2 || asked() != 1 {
		t.Fatalf("kept of the refused tasks: %v %v, %d groups, the provider asked %d times", list, err, groups("1000"), asked())
	}
	// another user's task is its own
	if err := imported("1001", socksLink); err != nil {
		t.Fatalf("another user's import: %v", err)
	}
	// the first one ends: the next goes
	close(hold)
	deadline = time.Now().Add(10 * time.Second)
	for {
		err := imported("1000", socksLink)
		if err == nil {
			break
		}
		if code(err) != codes.Aborted || time.Now().After(deadline) {
			t.Fatalf("an import after the first task: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := taskRefused(client.Refresh(as("1000"), &nikopb.RefreshRequest{})); err != nil {
		t.Fatalf("an update after the tasks: %v", err)
	}
	if list, err := client.ListProfiles(as("1000"), &nikopb.ListProfilesRequest{}); err != nil || len(list.Profiles) != 2 {
		t.Fatalf("the profiles after all: %v %v", list, err)
	}
}

// A store has its ceilings (nikostore's MaxGroups, MaxProfiles, MaxBytes): what would grow it past one is
// RESOURCE_EXHAUSTED and says which; a subscription is not asked for when its group cannot be made. (Each way into a
// store and each ceiling: nikostore's own tests.)
func TestStoreCeilings(t *testing.T) {
	p := &provider{}
	web := httptest.NewServer(p)
	defer web.Close()
	p.answer(http.StatusOK, links("socks5://192.0.2.1:1080#one"), nil)
	s := storeServer(t.TempDir())
	s.daemonOwner = func() string { return "local" }
	client := serve(t, s)
	ctx := context.Background()
	for i := 1; i < nikostore.MaxGroups; i++ {
		if _, err := client.SaveGroup(ctx, &nikopb.Group{Name: "g"}); err != nil {
			t.Fatalf("group %d: %v", i, err)
		}
	}
	_, err := client.SaveGroup(ctx, &nikopb.Group{Name: "one more"})
	if code(err) != codes.ResourceExhausted || !strings.Contains(err.Error(), "the store is full: over 500 groups") {
		t.Fatalf("a group into a full store: %v", err)
	}
	r := runImport(t, client, web.URL+"/sub/fake-token", 0)
	if codes.Code(r.Code) != codes.ResourceExhausted || r.Error != "the store is full: over 500 groups" || r.GroupId != 0 ||
		len(p.agents) != 0 {
		t.Fatalf("a subscription with no group to make: %v, the provider asked %d times", r, len(p.agents))
	}
	// profiles still go into the groups there are, and a group's place is free after a deletion
	if r = runImport(t, client, socksLink, 0); r.Code != 0 || len(r.Ids) != 1 {
		t.Fatalf("profiles into a store full of groups: %v", r)
	}
	groups, err := client.ListGroups(ctx, &nikopb.Empty{})
	if err != nil || len(groups.Groups) != nikostore.MaxGroups {
		t.Fatalf("%v %v", len(groups.Groups), err)
	}
	if _, err = client.DeleteGroup(ctx, &nikopb.GroupId{Id: groups.Groups[len(groups.Groups)-1].Id}); err != nil {
		t.Fatal(err)
	}
	if r = runImport(t, client, web.URL+"/sub/fake-token", 0); r.Code != 0 || r.GroupId == 0 {
		t.Fatalf("a subscription after a deletion: %v", r)
	}
	// each ceiling's error is the same code
	for _, full := range []error{nikostore.ErrFull, fmt.Errorf("%w: over %d profiles", nikostore.ErrFull, nikostore.MaxProfiles)} {
		if err = storeError(full); code(err) != codes.ResourceExhausted || !strings.Contains(err.Error(), "the store is full") {
			t.Fatalf("%v: %v", full, err)
		}
	}
	// the ceilings stand far above what one import adds
	if nikostore.MaxProfiles < 2*maxImport {
		t.Fatalf("the store's ceiling is %d profiles, an import's %d", nikostore.MaxProfiles, maxImport)
	}
}

// An import and an update are slots of their own: while an update is held by its providers, the user's import goes (an
// invite is not refused for hours), and a second update, or a second import while one runs, is refused.
func TestTaskSlotsPerKind(t *testing.T) {
	p := &provider{}
	web := httptest.NewServer(p)
	defer web.Close()
	p.answer(http.StatusOK, links("socks5://192.0.2.1:1080#one"), nil)
	root := t.TempDir()
	s := storeServer(root)
	host := &userHost{home: daemonHome(root)}
	s.users = newUsers(root, host.home, verifiedCaller(host.Caller), nil)
	s.daemonOwner = func() string { return "1000" }
	client := serve(t, s)
	ctx := metadata.AppendToOutgoingContext(context.Background(), "test-transport-user", "1000")
	imported := func(text string) error {
		stream, err := client.Import(ctx, &nikopb.ImportRequest{Input: &nikopb.ImportInput{Text: text}})
		if err != nil {
			return err
		}
		for {
			if _, err = stream.Recv(); err != nil {
				break
			}
		}
		if err.Error() == "EOF" {
			return nil
		}
		return err
	}
	// a subscription to update, then its provider that holds the answer
	if err := imported(web.URL + "/sub/fake-token"); err != nil {
		t.Fatal(err)
	}
	hold := make(chan struct{})
	p.mu.Lock()
	p.hold, p.agents = hold, nil
	p.mu.Unlock()
	refreshCtx, cancel := context.WithCancel(ctx)
	if _, err := client.Refresh(refreshCtx, &nikopb.RefreshRequest{}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		p.mu.Lock()
		n := len(p.agents)
		p.mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the provider was never asked")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	// the update goes on: a second one is refused, an import is not
	if err := taskRefused(client.Refresh(ctx, &nikopb.RefreshRequest{})); code(err) != codes.Aborted ||
		!strings.Contains(err.Error(), "an update runs already") {
		t.Fatalf("a second update: %v", err)
	}
	if err := imported(socksLink); err != nil {
		t.Fatalf("an import beside the update: %v", err)
	}
	close(hold)
	deadline = time.Now().Add(10 * time.Second)
	for {
		err := taskRefused(client.Refresh(ctx, &nikopb.RefreshRequest{}))
		if err == nil || err.Error() == "EOF" {
			break
		}
		if code(err) != codes.Aborted || time.Now().After(deadline) {
			t.Fatalf("an update after the first: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
