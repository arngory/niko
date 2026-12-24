package nikoservice

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"libcore/nikopb"
	"libcore/nikosub"
	"libcore/nikoupdater"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The window's updates (nikoupdater): found, downloaded and checked here, where the keys are and the running core is the
// way to GitHub; handed to the window as bytes, whole and checked. The daemon installs nothing by these calls: on Windows
// the window gives the installer to DesktopService.InstallUpdate, which checks by itself who signed it and that it is
// newer; a Debian package and the portable archive are the user's to install.

// updateFile is where a file is kept while it is checked, in the daemon's own directory: one at a time, over what a
// daemon that was killed left.
const updateFile = "update.part"

const updateChunk = 512 << 10

// updateSource asks GitHub for u: through u's running core, else, with none running, by the system's own route, a
// socket of another user's than the owner to an address out there alone (others.go).
func (s *server) updateSource(u *user) (*nikoupdater.Checker, func(), error) {
	if s.updateChecker != nil {
		return s.updateChecker, func() {}, nil
	}
	_, release, err := s.ruleSetCore(u)
	var transport *http.Transport
	switch {
	case err == nil:
		release()
		transport = s.coreTransport(u)
	case errors.Is(err, errRuleSetsNoCore) && !(s.coreRuns() && !s.owns(u)):
		dialer := &net.Dialer{Timeout: 20 * time.Second, Control: s.subscriptionControl(u)}
		transport = &http.Transport{Proxy: nil, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 20 * time.Second,
			DialContext: dialer.DialContext}
	default:
		return nil, nil, status.Error(codes.FailedPrecondition, errOthersCore.Error())
	}
	return &nikoupdater.Checker{Client: &http.Client{Transport: transport}, UserAgent: nikosub.UserAgent(Version)},
		transport.CloseIdleConnections, nil
}

func (s *server) latestUpdate(ctx context.Context, checker *nikoupdater.Checker, request *nikopb.UpdateRequest) (*nikoupdater.Release, error) {
	kind, ok := map[nikopb.UpdateRequest_Kind]nikoupdater.Kind{
		nikopb.UpdateRequest_WINDOWS_SETUP:    nikoupdater.WindowsSetup,
		nikopb.UpdateRequest_WINDOWS_PORTABLE: nikoupdater.WindowsPortable,
		nikopb.UpdateRequest_DEB:              nikoupdater.Debian,
	}[request.Kind]
	if !ok {
		return nil, status.Error(codes.InvalidArgument, "no such kind of installation")
	}
	found, err := checker.Latest(ctx, kind, request.Installed)
	if err != nil {
		return nil, updateError(ctx, err)
	}
	return found, nil
}

func updateError(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return status.FromContextError(ctx.Err()).Err()
	case errors.Is(err, nikoupdater.ErrVersion):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, nikoupdater.ErrSignature):
		return status.Error(codes.DataLoss, err.Error())
	case errors.Is(err, errOthersAddress), errors.Is(err, errOthersCore):
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return status.Error(codes.Unavailable, err.Error())
}

func (s *server) CheckUpdate(ctx context.Context, request *nikopb.UpdateRequest) (*nikopb.Update, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	checker, done, err := s.updateSource(u)
	if err != nil {
		return nil, err
	}
	defer done()
	found, err := s.latestUpdate(ctx, checker, request)
	if err != nil || found == nil {
		return &nikopb.Update{}, err
	}
	return &nikopb.Update{Version: found.Version, Notes: found.Notes, Page: found.Page, File: found.File, Size: found.Size}, nil
}

func (s *server) FetchUpdate(request *nikopb.UpdateRequest, stream grpc.ServerStreamingServer[nikopb.UpdateChunk]) error {
	u, err := s.users.user(stream.Context())
	if err != nil {
		return err
	}
	if !s.updating.CompareAndSwap(false, true) {
		return status.Error(codes.Aborted, "an update is being downloaded already")
	}
	defer s.updating.Store(false)
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	defer context.AfterFunc(s.users.context(), cancel)()
	checker, done, err := s.updateSource(u)
	if err != nil {
		return err
	}
	defer done()
	found, err := s.latestUpdate(ctx, checker, request)
	if err != nil {
		return err
	}
	if found == nil || found.Version != request.Version {
		return status.Error(codes.Aborted, "the newest release is another one now: check again")
	}
	path := filepath.Join(s.users.root, updateFile)
	// not over what is there: made anew, the daemon's alone
	_ = os.Remove(path)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return status.Error(codes.Internal, "the download has no place: "+err.Error())
	}
	defer os.Remove(path)
	defer file.Close()

	told := int64(0)
	err = checker.Fetch(ctx, found, file, func(done int64) {
		if step := max(found.Size/100, 1); done-told >= step {
			told = done
			// a window that is gone cancels ctx, which ends the download
			_ = stream.Send(&nikopb.UpdateChunk{Done: done, Size: found.Size})
		}
	})
	if err != nil {
		return updateError(ctx, err)
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return status.Error(codes.Internal, err.Error())
	}
	reader := bufio.NewReaderSize(file, updateChunk)
	for {
		data := make([]byte, updateChunk)
		n, err := io.ReadFull(reader, data)
		if n > 0 {
			if err := stream.Send(&nikopb.UpdateChunk{Done: found.Size, Size: found.Size, Data: data[:n]}); err != nil {
				return err
			}
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil
		}
		if err != nil {
			return status.Error(codes.Internal, err.Error())
		}
	}
}
