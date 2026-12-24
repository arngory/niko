package libcore

import (
	"context"
	"encoding/json"
	"errors"
	"net"

	"libcore/device"
	"libcore/probe"

	"github.com/sagernet/sing-box/boxapi"
)

// ChannelProbe measures the channel through the default outbound of i, a test instance of one profile (probe.Channel).
// options is probe.Options as JSON; the result is probe.ChannelResult as JSON.
func ChannelProbe(i *BoxInstance, options string) (result string, err error) {
	defer device.DeferPanicToError("box.ChannelProbe", func(err_ error) { err = err_ })
	if i == nil || i.Box == nil {
		return "", errors.New("no instance")
	}
	var o probe.Options
	if err = json.Unmarshal([]byte(options), &o); err != nil {
		return "", err
	}
	b, err := json.Marshal(probe.Channel(context.Background(), func(ctx context.Context, network, address string) (net.Conn, error) {
		return boxapi.DialContext(ctx, i.Box, nil, network, address)
	}, o))
	return string(b), err
}
