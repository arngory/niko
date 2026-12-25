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

// looks: when moved is called after the first piece of a change; the routes and neighbours go a moment after the link.
// The monitor tells of the first piece at once, and of those after it a second later.
var looks = []time.Duration{0, 100 * time.Millisecond, 200 * time.Millisecond, 300 * time.Millisecond, 300 * time.Millisecond}

// Watcher follows the network of the computer, with a core or without one.
type Watcher struct {
	updates tun.NetworkUpdateMonitor
	monitor tun.DefaultInterfaceMonitor

	mu     sync.Mutex
	timer  *time.Timer
	closed bool
	pieces chan struct{}
	done   chan struct{}
}

// Watch calls moved as soon as the system's routes or interfaces begin to change, to give up what holds for the network
// before alone, and changed once they have settled, each on a goroutine of its own; what they are then is Now's to say.
// The changes that leave the network the same are told too.
func Watch(moved, changed func()) (*Watcher, error) {
	w := &Watcher{pieces: make(chan struct{}, 1), done: make(chan struct{})}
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
	go w.follow(moved)
	w.monitor.RegisterCallback(func(*control.Interface, int) { go changed() })
	w.updates.RegisterCallback(func() {
		select {
		case w.pieces <- struct{}{}:
		default:
		}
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

func (w *Watcher) follow(moved func()) {
	for {
		select {
		case <-w.done:
			return
		case <-w.pieces:
		}
		for _, wait := range looks {
			select {
			case <-w.done:
				return
			case <-time.After(wait):
				moved()
			}
		}
	}
}

func (w *Watcher) Close() {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.closed = true
	close(w.done)
	if w.timer != nil {
		w.timer.Stop()
	}
	w.mu.Unlock()
	_ = w.monitor.Close()
	_ = w.updates.Close()
}

// Now is the network at this moment: the default interface as it was last settled, its router and neighbours as the system
// has them now.
func (w *Watcher) Now() Network {
	iface := w.monitor.DefaultInterface()
	if iface == nil {
		return Network{}
	}
	return networkAt(iface.Name, gatewaysOf(iface.Index), func(gateway netip.Addr) net.HardwareAddr {
		return hardwareOf(iface.Index, gateway)
	})
}
