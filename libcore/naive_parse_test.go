//go:build with_naive_outbound

package libcore

import "github.com/sagernet/sing-box/adapter/outbound"

// registerNaiveOptions: naive is built in, registered by nekoboxAndroidOutboundRegistry already
func registerNaiveOptions(*outbound.Registry) {}
