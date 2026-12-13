//go:build !with_naive_outbound

package libcore

import (
	"context"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/outbound"
	C "github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	E "github.com/sagernet/sing/common/exceptions"
)

// registerNaiveOptions: without cronet in the build, naive's options still parse as the fork declares them (a test
// that reads a config, never starts one)
func registerNaiveOptions(registry *outbound.Registry) {
	outbound.Register[option.NaiveOutboundOptions](registry, C.TypeNaive, func(context.Context, adapter.Router, log.ContextLogger, string, option.NaiveOutboundOptions) (adapter.Outbound, error) {
		return nil, E.New("naive is not built in")
	})
}
