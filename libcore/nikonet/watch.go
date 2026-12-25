//go:build (linux && !android) || windows

package nikonet

import (
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/sagernet/sing-tun"
	"github.com/sagernet/sing/common/control"
	"github.com/sagernet/sing/common/logger"
)

// settle: the monitor reads the routes anew a second after they change, and a change comes in many pieces.
const settle = 1200 * time.Millisecond

// Watcher follows the network of the computer, with a core or without one.
type Watcher struct {
	updates tun.NetworkUpdateMonitor
	monitor tun.DefaultInterfaceMonitor

	mu     sync.Mutex
	timer  *time.Timer
	closed bool
}

// Watch calls changed, on a goroutine of its own, after the system's routes or interfaces change; what they are then is
// Now's to say. The changes that leave the network the same are told too.
func Watch(changed func()) (*Watcher, error) {
	w := &Watcher{}
	var err error
	if w.updates, err = tun.NewNetworkUpdateMonitor(logger.NOP()); err != nil {
		return nil, err
	}
	w.monitor, err = tun.NewDefaultInterfaceMonitor(w.updates, logger.NOP(), tun.DefaultInterfaceMonitorOptions{
		InterfaceFinder: control.NewDefaultInterfaceFinder()})
	if err != nil {
		return nil, err
	}
	if err = w.updates.Start(); err != nil {
		return nil, err
	}
	if err = w.monitor.Start(); err != nil {
		_ = w.updates.Close()
		return nil, err
	}
	w.monitor.RegisterCallback(func(*control.Interface, int) { go changed() })
	w.updates.RegisterCallback(func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		switch {
		case w.closed:
		case w.timer == nil:
			w.timer = time.AfterFunc(settle, changed)
		default:
			w.timer.Reset(settle)
		}
	})
	return w, nil
}

func (w *Watcher) Close() {
	w.mu.Lock()
	w.closed = true
	if w.timer != nil {
		w.timer.Stop()
	}
	w.mu.Unlock()
	_ = w.monitor.Close()
	_ = w.updates.Close()
}

// Now is the network at this moment.
func (w *Watcher) Now() Network {
	iface := w.monitor.DefaultInterface()
	if iface == nil {
		return Network{}
	}
	return networkAt(iface.Name, gatewaysOf(iface.Index), func(gateway netip.Addr) net.HardwareAddr {
		return hardwareOf(iface.Index, gateway)
	})
}
