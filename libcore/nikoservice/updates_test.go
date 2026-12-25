package nikoservice

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"libcore/nikopb"
	"libcore/nikoupdater"

	"google.golang.org/grpc/codes"
)

// testReleases are the window's in a test: one release, or an error.
type testReleases struct {
	release  *nikoupdater.Release
	err      error
	file     []byte
	fetchErr error
	// fetching: a download has begun; hold: it ends when this is closed
	fetching chan struct{}
	hold     chan struct{}
}

func (r *testReleases) Latest(_ context.Context, kind nikoupdater.Kind, installed string) (*nikoupdater.Release, error) {
	if kind != nikoupdater.Debian || installed != "0.1.0" {
		return nil, nikoupdater.ErrVersion
	}
	return r.release, r.err
}

func (r *testReleases) Fetch(ctx context.Context, _ *nikoupdater.Release, out io.Writer, progress func(int64)) error {
	if r.fetching != nil {
		r.fetching <- struct{}{}
		select {
		case <-r.hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	for done := 0; done < len(r.file); {
		n, err := out.Write(r.file[done:min(done+1000, len(r.file))])
		if err != nil {
			return err
		}
		done += n
		progress(int64(done))
	}
	return r.fetchErr
}

func updateServer(t *testing.T, releases *testReleases) (*server, nikopb.NikoServiceClient) {
	s, _, client := connectedServer(t, t.TempDir())
	s.updateChecker = releases
	return s, client
}

// fetched reads the whole stream: the bytes and how it ended.
func fetched(client nikopb.NikoServiceClient, ctx context.Context, version string) (data []byte, told int64, err error) {
	stream, err := client.FetchUpdate(ctx, &nikopb.UpdateRequest{Kind: nikopb.UpdateRequest_DEB, Installed: "0.1.0", Version: version})
	if err != nil {
		return nil, 0, err
	}
	for {
		chunk, err := stream.Recv()
		if err == io.EOF {
			return data, told, nil
		}
		if err != nil {
			return data, told, err
		}
		if len(chunk.Data) > 0 {
			data = append(data, chunk.Data...)
		} else {
			told = chunk.Done
		}
	}
}

func parts(t *testing.T, s *server) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(s.users.root, "update-*"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func TestUpdate(t *testing.T) {
	file := bytes.Repeat([]byte("a package "), 150_000)
	releases := &testReleases{file: file}
	s, client := updateServer(t, releases)
	ctx := asUser("1000")
	request := &nikopb.UpdateRequest{Kind: nikopb.UpdateRequest_DEB, Installed: "0.1.0"}
	if found, err := client.CheckUpdate(ctx, request); err != nil || found.Version != "" {
		t.Fatal("no newer release: ", found, err)
	}
	if _, _, err := fetched(client, ctx, "0.2.0"); code(err) != codes.Aborted {
		t.Fatal("a release that is gone: ", err)
	}

	releases.release = &nikoupdater.Release{Version: "0.2.0", Notes: "notes", Page: "page", File: "niko.deb", Size: int64(len(file))}
	found, err := client.CheckUpdate(ctx, request)
	if err != nil || found.Version != "0.2.0" || found.Notes != "notes" || found.Page != "page" || found.File != "niko.deb" || found.Size != int64(len(file)) {
		t.Fatal(found, err)
	}
	if _, _, err = fetched(client, ctx, "0.1.5"); code(err) != codes.Aborted {
		t.Fatal("not the version that was agreed to: ", err)
	}
	// what a killed daemon left is written over
	if err = os.WriteFile(filepath.Join(s.users.root, "update-"+s.users.opened()[0].keySpace+".part"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, told, err := fetched(client, ctx, "0.2.0")
	if err != nil || !bytes.Equal(data, file) || told != int64(len(file)) {
		t.Fatalf("%d bytes, told of %d: %v", len(data), told, err)
	}
	if left := parts(t, s); len(left) != 0 {
		t.Fatal("left behind: ", left)
	}

	for _, test := range []struct {
		err  error
		want codes.Code
	}{
		{nikoupdater.ErrSignature, codes.DataLoss},
		{errors.New("no route"), codes.Unavailable},
		{errOthersAddress, codes.PermissionDenied},
		{errOthersCore, codes.FailedPrecondition},
		{fmt.Errorf("%w: 403", nikoupdater.ErrLimit), codes.ResourceExhausted},
		{fmt.Errorf("%w: no space", nikoupdater.ErrWrite), codes.Internal},
	} {
		// not a byte of a file that did not check
		releases.err, releases.fetchErr = nil, test.err
		if data, _, err = fetched(client, ctx, "0.2.0"); code(err) != test.want || len(data) != 0 {
			t.Fatalf("%v: %d bytes, %v", test.err, len(data), err)
		}
		releases.err = test.err
		if _, err = client.CheckUpdate(ctx, request); code(err) != test.want {
			t.Fatal(test.err, err)
		}
	}
	if _, err = client.CheckUpdate(ctx, &nikopb.UpdateRequest{Installed: "0.1.0"}); code(err) != codes.InvalidArgument {
		t.Fatal("no kind: ", err)
	}
	if _, err = client.CheckUpdate(ctx, &nikopb.UpdateRequest{Kind: nikopb.UpdateRequest_DEB, Installed: "dev"}); code(err) != codes.InvalidArgument {
		t.Fatal("no release's version: ", err)
	}
}

// One download at a time for a user, and none in another's way; a window that is gone or does not read ends its own.
func TestUpdateTurns(t *testing.T) {
	releases := &testReleases{release: &nikoupdater.Release{Version: "0.2.0", Size: 40 << 20}, file: make([]byte, 40<<20),
		fetching: make(chan struct{}, 8), hold: make(chan struct{})}
	s, client := updateServer(t, releases)
	ended := make(chan error, 2)
	first, leave := context.WithCancel(asUser("1000"))
	go func() { _, _, err := fetched(client, first, "0.2.0"); ended <- err }()
	<-releases.fetching
	if _, _, err := fetched(client, asUser("1000"), "0.2.0"); code(err) != codes.Aborted {
		t.Fatal("a second one of the same user: ", err)
	}
	other := make(chan error, 1)
	go func() { _, _, err := fetched(client, asUser("1001"), "0.2.0"); other <- err }()
	<-releases.fetching
	leave()
	if err := <-ended; code(err) != codes.Canceled {
		t.Fatal(err)
	}
	close(releases.hold)
	if err := <-other; err != nil {
		t.Fatal("another user's: ", err)
	}
	rulesBy(t, "the files are gone", func() bool { return len(parts(t, s)) == 0 })

	defer func(old time.Duration) { updateTaken = old }(updateTaken)
	updateTaken = 200 * time.Millisecond
	stream, err := client.FetchUpdate(asUser("1000"), &nikopb.UpdateRequest{Kind: nikopb.UpdateRequest_DEB, Installed: "0.1.0", Version: "0.2.0"})
	if err != nil {
		t.Fatal(err)
	}
	<-releases.fetching
	// not a chunk is read
	rulesBy(t, "the window that does not read is let go", func() bool {
		for _, u := range s.users.opened() {
			if u.updating.Load() {
				return false
			}
		}
		return len(parts(t, s)) == 0
	})
	for err == nil {
		_, err = stream.Recv()
	}
	if code(err) != codes.DeadlineExceeded {
		t.Fatal(err)
	}
}

// GitHub is asked by the caller's own core, or by none: not past another user's, whose connection it is.
func TestUpdateWay(t *testing.T) {
	s := storeServer(t.TempDir())
	owner, running := "1000", true
	s.daemonOwner = func() string { return owner }
	s.core = func() (context.Context, func()) {
		if !running {
			return nil, nil
		}
		return context.Background(), func() {}
	}
	asked := errors.New("through the core")
	dials := 0
	s.coreDial = func(context.Context, context.Context, string, string) (net.Conn, error) { dials++; return nil, asked }
	client := serve(t, s)
	request := &nikopb.UpdateRequest{Kind: nikopb.UpdateRequest_DEB, Installed: "0.1.0"}
	if _, err := client.CheckUpdate(context.Background(), request); code(err) != codes.FailedPrecondition || dials != 0 {
		t.Fatal("past another user's core: ", err, dials)
	}
	owner = "local"
	if _, err := client.CheckUpdate(context.Background(), request); code(err) != codes.Unavailable || dials != 1 {
		t.Fatal("through one's own: ", err, dials)
	}
	// the window's own question goes through the core or not at all
	request.ThroughCore, running = true, false
	if _, err := client.CheckUpdate(context.Background(), request); code(err) != codes.FailedPrecondition || dials != 1 {
		t.Fatal("asked past the core: ", err, dials)
	}
}
