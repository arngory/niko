package libcore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"libcore/device"
	"log"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sagernet/sing-box/adapter"
	"github.com/sagernet/sing-box/adapter/certificate"
	"github.com/sagernet/sing-box/boxapi"
	"github.com/sagernet/sing-box/protocol/group"

	box "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/constant"
	"github.com/sagernet/sing-box/option"
	"github.com/sagernet/sing-box/route"
	"github.com/sagernet/sing/service"
	"github.com/sagernet/sing/service/filemanager"
	"github.com/sagernet/sing/service/pause"
)

var mainInstance *BoxInstance

func VersionBox() string {
	version := []string{
		"sing-box: " + constant.Version,
		runtime.Version() + "@" + runtime.GOOS + "/" + runtime.GOARCH,
	}

	var tags string
	debugInfo, loaded := debug.ReadBuildInfo()
	if loaded {
		for _, setting := range debugInfo.Settings {
			switch setting.Key {
			case "-tags":
				tags = setting.Value
			}
		}
	}

	if tags != "" {
		version = append(version, tags)
	}

	return strings.Join(version, "\n")
}

// ResetAllConnections closes the connections of the running core: with system, the apps' connections and the
// outbounds' and endpoints' own (a network change); without, only the apps' connections it routes, so they reconnect
// over the same outbounds.
func ResetAllConnections(system bool) {
	instance := mainInstance
	if instance == nil {
		log.Println("Reset connections skipped: no active instance")
		return
	}
	instance.access.Lock()
	defer instance.access.Unlock()
	if instance.state != 1 {
		return
	}
	if !system {
		if manager := service.FromContext[adapter.ConnectionManager](instance.ctx); manager != nil {
			manager.CloseAll()
		}
		log.Println("Reset user connections done")
		return
	}
	// closes tracked connections and notifies endpoints, unlike Router().ResetNetwork()
	instance.Network().ResetNetwork(context.Background())
	log.Println("Reset system connections done")
}

type BoxInstance struct {
	access sync.Mutex

	*box.Box
	ctx    context.Context
	cancel context.CancelFunc
	state  int

	v2api        *boxapi.SbV2rayServer
	selector     *group.Selector
	pauseManager pause.Manager

	// holders: connections being handed to the core's router (hold, ThroughCore): Close waits for them after it
	// cancels the core's context and before it closes the core, as boxdd's Instance.Hold
	holders sync.RWMutex
}

func NewSingBoxInstance(config string, localTransport LocalDNSTransport) (b *BoxInstance, err error) {
	return newSingBoxInstance(config, localTransport, false)
}

// NewSingBoxInstanceWatched is the service's running core: its connections that do not open through the node's
// outbound are counted for the watchdog (dialfail.go). A test or probe core is made with NewSingBoxInstance.
func NewSingBoxInstanceWatched(config string, localTransport LocalDNSTransport) (b *BoxInstance, err error) {
	return newSingBoxInstance(config, localTransport, true)
}

func newSingBoxInstance(config string, localTransport LocalDNSTransport, watched bool) (b *BoxInstance, err error) {
	defer device.DeferPanicToError("NewSingBoxInstance", func(err_ error) { err = err_ })

	// create box context
	ctx, cancel := context.WithCancel(context.Background())
	ctx = box.Context(ctx,
		nekoboxAndroidInboundRegistry(), nekoboxAndroidOutboundRegistry(), nekoboxAndroidEndpointRegistry(),
		nekoboxAndroidDNSTransportRegistry(localTransport), nekoboxAndroidServiceRegistry(), certificate.NewRegistry(),
	)
	ctx = service.ContextWithDefaultRegistry(ctx)
	service.MustRegister[adapter.PlatformInterface](ctx, boxPlatformInterfaceInstance)
	service.MustRegister[adapter.SecurityPolicy](ctx, boxSecurityPolicy{})
	service.MustRegister[filemanager.Manager](ctx, newBoxFileManager())
	if intfNiko != nil {
		// app-attest-v1: the naive outbounds with attest sign through the app (attest.go)
		service.MustRegister[adapter.NikoAttest](ctx, nikoAttest{niko: intfNiko, watched: watched})
	}
	if watched && intfNiko != nil {
		niko := intfNiko
		service.MustRegister[route.DialFailureObserver](ctx, newDialWatch(func(count int) { niko.ConnectionsFailing(int32(count)) }))
	}

	// parse options
	var options option.Options
	err = options.UnmarshalJSONContext(ctx, []byte(config))
	if err != nil {
		cancel()
		return nil, fmt.Errorf("decode config: %v", err)
	}
	if err = checkConfigSurface(&options); err != nil {
		cancel()
		return nil, err
	}
	// app-attest-v1 §5: a flow's set only from the rule of the set's checked apps the app's build made
	attestAppSetsOf(&options)
	// the roots its outbounds and DNS servers verify chains against: the list of the app's setting with the roots
	// imported in the app, and Go's own roots the same (certs.go). A config that names a list of its own keeps it
	applyRootStore()
	options.Certificate = rootStoreFor(options.Certificate, namesRootStore(config))
	// and what naive's Chromium takes besides Chrome's list, read when its engine is made (naive_roots.go)
	writeNaiveRoots()

	// create box
	instance, err := box.New(box.Options{
		Options:           options,
		Context:           ctx,
		PlatformLogWriter: boxPlatformLogWriter,
	})
	if err != nil {
		cancel()
		return nil, fmt.Errorf("create service: %v", err)
	}

	b = &BoxInstance{
		Box:          instance,
		ctx:          ctx,
		cancel:       cancel,
		pauseManager: service.FromContext[pause.Manager](ctx),
	}

	// selector
	if proxy, ok := b.Outbound().Outbound("proxy"); ok {
		if selector, ok := proxy.(*group.Selector); ok {
			b.selector = selector
		}
	}

	return b, nil
}

// startTimeout bounds Box.Start: the first download of a remote rule-set has no timeout of its own
// and a proxy that accepts connections but never answers would keep the start hanging.
var startTimeout = 60 * time.Second

func (b *BoxInstance) Start() (err error) {
	b.access.Lock()
	defer b.access.Unlock()

	defer device.DeferPanicToError("box.Start", func(err_ error) { err = err_ })

	if b.state != 0 {
		return errors.New("already started")
	}
	b.state = 1
	var timedOut atomic.Bool
	timer := time.AfterFunc(startTimeout, func() {
		timedOut.Store(true)
		b.cancel()
	})
	err = b.Box.Start()
	timer.Stop()
	if timedOut.Load() {
		message := fmt.Sprint("start timed out after ", startTimeout, " (downloading a remote rule-set?)")
		if err != nil {
			return fmt.Errorf("%s: %w", message, err)
		}
		return errors.New(message)
	}
	return err
}

// CancelStart makes a running Start return soon; the instance must still be closed afterwards.
func (b *BoxInstance) CancelStart() {
	if b.cancel != nil {
		b.cancel()
	}
}

func (b *BoxInstance) Close() (err error) {
	// cancel before taking the lock: a Start blocked on a download holds it until its context ends
	if b.cancel != nil {
		b.cancel()
	}
	b.access.Lock()
	defer b.access.Unlock()

	defer device.DeferPanicToError("box.Close", func(err_ error) { err = err_ })

	// no double close
	if b.state == 2 {
		return nil
	}
	b.state = 2

	// clear main instance
	if mainInstance == b {
		mainInstance = nil
		goServeProtect(false)
	}

	// close box
	if b.cancel != nil {
		b.cancel()
	}
	// a connection being handed to the router (hold) has seen the cancellation and ends before the router closes
	b.holders.Lock()
	b.holders.Unlock() //nolint:staticcheck // an empty section: the wait for the holders
	if b.Box != nil {
		b.Box.Close()
	}
	// what the box held is garbage now: back to the system soon, not as the scavenger gets to it
	releaseMemorySoon()

	return nil
}

// hold takes the started core for a connection handed to its router (ThroughCore): false once it is not running, or
// is stopping. Until release, Close waits after it cancels the core's context, so the router is not closed under the
// connection (its rule-sets emptied, its outbounds closed) while it is matched and dialled; the dial sees the
// cancellation and ends. A stopping core is refused before the state is read: Close cancels first, then holds access
// while it waits for the holders.
func (b *BoxInstance) hold() (release func(), held bool) {
	if b.ctx.Err() != nil {
		return nil, false
	}
	b.access.Lock()
	started := b.state == 1 && b.Box != nil
	b.access.Unlock()
	if !started {
		return nil, false
	}
	b.holders.RLock()
	// Close cancels before it waits: a hold that got in after it sees that
	if b.ctx.Err() != nil {
		b.holders.RUnlock()
		return nil, false
	}
	var once sync.Once
	return func() { once.Do(b.holders.RUnlock) }, true
}

func (b *BoxInstance) Sleep() {
	if b.pauseManager != nil {
		b.pauseManager.DevicePause()
	}
	// _ = b.Box.Router().ResetNetwork()
}

func (b *BoxInstance) Wake() {
	if b.pauseManager != nil {
		b.pauseManager.DeviceWake()
	}
}

func (b *BoxInstance) SetAsMain() {
	mainInstance = b
	goServeProtect(true)
}

func (b *BoxInstance) SetV2rayStats(outbounds string) {
	b.access.Lock()
	defer b.access.Unlock()
	if b.v2api != nil {
		log.Println("duplicate call of SetV2rayStats")
		return
	}
	b.v2api = boxapi.NewSbV2rayServer(option.V2RayStatsServiceOptions{
		Enabled:   true,
		Outbounds: strings.Split(outbounds, "\n"),
	})
	b.Box.Router().AppendTracker(b.v2api.StatsService())
}

func (b *BoxInstance) QueryStats(tag, direct string) int64 {
	if b.v2api == nil {
		return 0
	}
	return b.v2api.QueryStats(fmt.Sprintf("outbound>>>%s>>>traffic>>>%s", tag, direct))
}

func (b *BoxInstance) SelectOutbound(tag string) bool {
	if b.selector != nil {
		return b.selector.SelectOutbound(tag)
	}
	return false
}

func UrlTest(i *BoxInstance, link string, timeout int32) (latency int32, err error) {
	defer device.DeferPanicToError("box.UrlTest", func(err_ error) { err = err_ })
	var connectionTracker adapter.ConnectionTracker
	// test i
	if i != nil {
		if i.v2api != nil {
			connectionTracker = i.v2api.StatsService()
		}
		return urlTest(boxapi.CreateProxyHttpClient(i.Box, connectionTracker), link, timeout)
	}
	// test direct
	if mainInstance == nil {
		return urlTest(boxapi.CreateProxyHttpClient(nil, nil), link, timeout)
	}
	// test mainInstance
	if mainInstance.v2api != nil {
		connectionTracker = mainInstance.v2api.StatsService()
	}
	return urlTest(boxapi.CreateProxyHttpClient(mainInstance.Box, connectionTracker), link, timeout)
}

var protectCloser io.Closer

func goServeProtect(start bool) {
	if protectCloser != nil {
		protectCloser.Close()
		protectCloser = nil
	}
	if start {
		protectCloser = serveProtect("protect_path", func(fd int) error {
			return intfBox.AutoDetectInterfaceControl(int32(fd))
		})
	}
}
