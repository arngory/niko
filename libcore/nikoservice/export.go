package nikoservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"libcore/nikoconf"
	"libcore/nikopb"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ExportConfig is the app's «Экспорт конфига» (ProxyEntity.exportConfig): the same build, forExport.
func (s *server) ExportConfig(ctx context.Context, request *nikopb.ProfileId) (*nikopb.ExportedConfig, error) {
	u, err := s.users.user(ctx)
	if err != nil {
		return nil, err
	}
	if request.Id == 0 {
		// connectInput's 0 is the selected profile; here one is always named
		return nil, status.Error(codes.NotFound, "no such profile")
	}
	settings, err := u.store.Settings()
	if err != nil {
		return nil, storeError(err)
	}
	in, err := connectInput(u.store, request.Id, connectSettings(settings), true)
	if err != nil {
		return nil, err
	}
	// a node's profile, asked for or named by a rule, carries this device's credentials (ProfileToShare)
	for _, p := range in.Profiles {
		if _, err = u.store.ProfileToShare(p.ID); err != nil {
			return nil, storeError(err)
		}
	}
	in.Nodes = nil
	in.ForExport = true
	s.inputResolvers(&in)
	built, err := nikoconf.Build(in)
	if errors.Is(err, nikoconf.ErrNeedsPlugin) {
		return nil, status.Error(codes.Unimplemented, err.Error())
	}
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "the profile's config: "+err.Error())
	}
	var out bytes.Buffer
	if json.Indent(&out, built.Config, "", "  ") != nil {
		// a whole config of the user's own: the core reads comments and trailing commas, which JSON has not
		return &nikopb.ExportedConfig{Config: string(built.Config)}, nil
	}
	return &nikopb.ExportedConfig{Config: out.String()}, nil
}
