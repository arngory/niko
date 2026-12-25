package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode"
	"unicode/utf16"

	"libcore/nikopb"

	"github.com/sagernet/sing-box/daemon"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

// maxInput is the most an import reads from a file or stdin: under the 4 MiB of a gRPC message the daemon takes.
const maxInput = 4<<20 - 64<<10

// import: what the input is (Recognize), then its import (Import), its steps to stderr as the daemon says them.
func (a *app) importCommand(flags *endpointFlags, args []string) error {
	set := flag.NewFlagSet("import", flag.ContinueOnError)
	group := set.Int64("group", 0, "")
	pinFile := set.String("pin-file", "", "")
	args, err := parse(set, flags, args)
	if err != nil {
		return err
	}
	if len(args) != 1 {
		return usageError{a.t("import takes one link, file or -", "import принимает одну ссылку, файл или -")}
	}
	input, err := a.importInput(args[0])
	if err != nil {
		return err
	}
	// a link in the command line is there for every user of this computer to read (/proc/PID/cmdline)
	if input.Text != "" && args[0] != "-" && secretLink(args[0]) {
		a.note("Warning: a link in the command line is visible to other users of this computer; give it by "+
			"nikoctl import - (stdin) or a file",
			"Внимание: ссылку в командной строке видят другие пользователи компьютера; передавайте её через "+
				"nikoctl import - (stdin) или файл")
	}
	// an invite's PIN without a terminal: a file, else the environment, never the command line
	code, err := a.pinGiven(*pinFile)
	if err != nil {
		return err
	}
	c, err := a.dial(flags)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), shortCall)
	preview, err := c.niko.Recognize(ctx, input)
	cancel()
	if err != nil {
		return a.callError(err)
	}
	switch preview.Kind {
	case nikopb.ImportPreview_PROFILES:
		a.note("Recognized profiles: %d", "Распознано профилей: %d", len(preview.Profiles))
	case nikopb.ImportPreview_SUBSCRIPTION:
		a.note("Recognized: a subscription, %s", "Распознано: подписка, %s", plain(preview.Subscription))
	case nikopb.ImportPreview_NODE:
		kind := a.t("a device package", "пакет устройства")
		if preview.Node.Invite {
			kind = a.t("an invite", "приглашение")
		}
		a.note("Recognized: raycontrol node %s, %s", "Распознано: узел raycontrol %s, %s", plain(preview.Node.Host),
			kind)
		if preview.Node.Replaces {
			a.note("The node is kept already: its device key is replaced", "Узел уже есть: ключ устройства заменится")
		}
	default:
		return a.fail("nothing to import: no share link, subscription or invite recognized",
			"импортировать нечего: не распознано ни ссылки, ни подписки, ни приглашения")
	}
	// an invite's PIN: asked of a terminal, without echo, where none was given; a wrong one asked again, as the
	// window asks
	ask := a.interactive && a.readSecret != nil && args[0] != "-"
	if code == "" && ask && preview.Kind == nikopb.ImportPreview_NODE && preview.Node.PinRequired {
		if code, err = a.askPIN(preview.Node.Host, nil); err != nil {
			return err
		}
	}
	for {
		result, err := a.importTask(c, &nikopb.ImportRequest{Input: input, GroupId: *group, Pin: code})
		if err != nil {
			return err
		}
		// asked again while the invite has tries left (-1: not known yet)
		if result.Pin != nil && ask && result.Pin.Left != 0 {
			if code, err = a.askPIN(result.Pin.Host, result.Pin); err != nil {
				return err
			}
			continue
		}
		if result.Pin != nil {
			if result.Pin.Wrong {
				return a.fail("the PIN is wrong (tries left: %d)", "PIN неверный (осталось попыток: %d)", result.Pin.Left)
			}
			return a.fail("the invite needs its PIN: run nikoctl import in a terminal, or give it by --pin-file FILE or "+
				"NIKOCTL_PIN", "приглашению нужен PIN: запустите nikoctl import в терминале или передайте его через "+
				"--pin-file ФАЙЛ или NIKOCTL_PIN")
		}
		if codes.Code(result.Code) != codes.OK {
			return a.callError(status.Error(codes.Code(result.Code), result.Error))
		}
		ids := make([]string, len(result.Ids))
		for i, id := range result.Ids {
			ids[i] = strconv.FormatInt(id, 10)
		}
		switch {
		case result.NodeId != "":
			a.say("Imported raycontrol node %s: group %d, profiles: %d",
				"Импортирован узел raycontrol %s: группа %d, профилей: %d",
				plain(result.NodeId), result.GroupId, len(result.Ids))
		case result.GroupId != 0:
			a.say("Imported the subscription: group %d, profiles: %d", "Импортирована подписка: группа %d, профилей: %d",
				result.GroupId, len(result.Ids))
		default:
			a.say("Imported profiles: %d (id %s)", "Импортировано профилей: %d (id %s)", len(result.Ids),
				strings.Join(ids, ", "))
		}
		return nil
	}
}

// importInput is what is imported: stdin's text for "-", a file's content (the daemon reads no path), else the
// argument itself, a link.
func (a *app) importInput(arg string) (*nikopb.ImportInput, error) {
	if arg == "-" {
		data, err := io.ReadAll(io.LimitReader(a.stdin, maxInput+1))
		if err != nil {
			return nil, err
		}
		if len(data) > maxInput {
			return nil, a.fail("the input is over %d bytes", "ввод больше %d байт", maxInput)
		}
		return &nikopb.ImportInput{Text: string(data)}, nil
	}
	info, err := os.Stat(arg)
	if err == nil && info.Mode().IsRegular() {
		if info.Size() > maxInput {
			return nil, a.fail("%s is over %d bytes", "%s больше %d байт", arg, maxInput)
		}
		data, err := os.ReadFile(arg)
		if err != nil {
			return nil, err
		}
		return &nikopb.ImportInput{File: data, FileName: filepath.Base(arg)}, nil
	}
	if !strings.Contains(arg, "://") && (strings.HasPrefix(arg, "/") || strings.HasPrefix(arg, "./") ||
		strings.HasPrefix(arg, "../") || strings.HasPrefix(arg, "~")) {
		return nil, a.fail("no file %s", "нет файла %s", arg)
	}
	return &nikopb.ImportInput{Text: arg}, nil
}

// importTask runs an import to its end: its steps to stderr, its result (the last, done).
func (a *app) importTask(c *client, request *nikopb.ImportRequest) (*nikopb.TaskProgress, error) {
	ctx, cancel := context.WithTimeout(context.Background(), taskCall)
	defer cancel()
	stream, err := c.niko.Import(ctx, request)
	if err != nil {
		return nil, a.callError(err)
	}
	var result *nikopb.TaskProgress
	for {
		progress, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, a.callError(err)
		}
		if progress.Done {
			result = progress
		} else if progress.Line != "" {
			fmt.Fprintln(a.stderr, plain(progress.Line))
		}
	}
	if result == nil {
		return nil, a.fail("the import ended without its result", "импорт закончился без результата")
	}
	return result, nil
}

// pinGiven is an invite's PIN given without a terminal: a file's first line (--pin-file), else NIKOCTL_PIN; "" for
// none.
func (a *app) pinGiven(file string) (string, error) {
	if file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		line, _, _ := strings.Cut(string(data), "\n")
		return strings.ReplaceAll(strings.TrimSpace(line), " ", ""), nil
	}
	return strings.ReplaceAll(strings.TrimSpace(a.getenv("NIKOCTL_PIN")), " ", ""), nil
}

// askPIN asks the terminal for an invite's PIN, without echo: 6 digits from the node's administrator.
func (a *app) askPIN(host string, asked *nikopb.PinNeeded) (string, error) {
	if asked != nil && asked.Wrong {
		a.note("The PIN is wrong (tries left: %d)", "PIN неверный (осталось попыток: %d)", asked.Left)
	}
	fmt.Fprintf(a.stderr, a.t("The invite's PIN for %s (6 digits): ", "PIN приглашения для %s (6 цифр): "), plain(host))
	line, err := a.readSecret()
	fmt.Fprintln(a.stderr)
	line = strings.TrimSpace(line)
	if err != nil || line == "" {
		return "", a.fail("no PIN given", "PIN не введён")
	}
	return strings.ReplaceAll(line, " ", ""), nil
}

// listedGroup and listedProfile are list's rows, as --json gives them.
type listedGroup struct {
	ID           int64           `json:"id"`
	Name         string          `json:"name"`
	Ungrouped    bool            `json:"ungrouped,omitempty"`
	Subscription string          `json:"subscription,omitempty"`
	NodeID       string          `json:"node_id,omitempty"`
	Profiles     []listedProfile `json:"profiles"`
}

type listedProfile struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Address  string `json:"address"`
	Selected bool   `json:"selected,omitempty"`
}

// list: the groups in their order, each with its profiles in theirs; the selected profile marked.
func (a *app) listCommand(flags *endpointFlags, args []string) error {
	set := flag.NewFlagSet("list", flag.ContinueOnError)
	asJSON := set.Bool("json", false, "")
	fullLinks := set.Bool("full-links", false, "")
	args, err := parse(set, flags, args)
	if err != nil {
		return err
	}
	if len(args) != 0 {
		return usageError{a.t("list takes no arguments", "list не принимает аргументов")}
	}
	c, err := a.dial(flags)
	if err != nil {
		return err
	}
	defer c.Close()
	groups, selected, err := a.groups(c)
	if err != nil {
		return err
	}
	if *asJSON {
		// a subscription's address is often its token: its scheme and host alone, unless asked
		if !*fullLinks {
			for i := range groups {
				groups[i].Subscription = linkHost(groups[i].Subscription)
			}
		}
		return a.printJSON(struct {
			Selected int64         `json:"selected"`
			Groups   []listedGroup `json:"groups"`
		}{selected, groups})
	}
	w := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
	for i, g := range groups {
		if i > 0 {
			fmt.Fprintln(w)
		}
		// the header has no cells: each group's rows line up by themselves
		kind := ""
		switch {
		case g.NodeID != "":
			kind = a.t(", raycontrol node", ", узел raycontrol")
		case g.Subscription != "":
			kind = a.t(", subscription", ", подписка")
		}
		fmt.Fprintf(w, "%s [%s %d%s]\n", plain(a.groupName(g)), a.t("group", "группа"), g.ID, kind)
		if len(g.Profiles) == 0 {
			fmt.Fprintf(w, "  %s\n", a.t("(no profiles)", "(нет профилей)"))
		}
		for _, p := range g.Profiles {
			mark := " "
			if p.Selected {
				mark = "*"
			}
			fmt.Fprintf(w, "%s %d\t%s\t%s\t%s\n", mark, p.ID, plain(p.Name), plain(p.Type), plain(p.Address))
		}
	}
	return w.Flush()
}

// groupName is a group's name as the window shows it: its own profiles' group is the window's to name.
func (a *app) groupName(g listedGroup) string {
	if g.Ungrouped || g.Name == "" {
		return a.t("My profiles", "Свои профили")
	}
	return g.Name
}

// groups are the groups with their profiles, and the selected profile's id.
func (a *app) groups(c *client) ([]listedGroup, int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), shortCall)
	defer cancel()
	groupList, err := c.niko.ListGroups(ctx, &nikopb.Empty{})
	if err != nil {
		return nil, 0, a.callError(err)
	}
	profileList, err := c.niko.ListProfiles(ctx, &nikopb.ListProfilesRequest{})
	if err != nil {
		return nil, 0, a.callError(err)
	}
	selected, err := c.niko.GetSelected(ctx, &nikopb.Empty{})
	if err != nil {
		return nil, 0, a.callError(err)
	}
	var groups []listedGroup
	index := map[int64]int{}
	for _, g := range groupList.Groups {
		listed := listedGroup{ID: g.Id, Name: g.Name, Ungrouped: g.Ungrouped, NodeID: g.NodeId,
			Profiles: []listedProfile{}}
		if g.Subscription != nil {
			listed.Subscription = g.Subscription.Link
		}
		index[g.Id] = len(groups)
		groups = append(groups, listed)
	}
	for _, p := range profileList.Profiles {
		i, ok := index[p.GroupId]
		if !ok {
			continue
		}
		groups[i].Profiles = append(groups[i].Profiles, listedProfile{ID: p.Id, Name: p.Name, Type: p.Type,
			Address: p.Address, Selected: p.Id == selected.Id})
	}
	return groups, selected.Id, nil
}

// findProfile is a profile by its id, else by its name: the same name exactly, else but for case; one alone.
func (a *app) findProfile(c *client, name string) (*nikopb.Profile, error) {
	ctx, cancel := context.WithTimeout(context.Background(), shortCall)
	defer cancel()
	list, err := c.niko.ListProfiles(ctx, &nikopb.ListProfilesRequest{})
	if err != nil {
		return nil, a.callError(err)
	}
	if id, err := strconv.ParseInt(name, 10, 64); err == nil {
		for _, p := range list.Profiles {
			if p.Id == id {
				return p, nil
			}
		}
	}
	for _, same := range []func(string, string) bool{func(x, y string) bool { return x == y }, strings.EqualFold} {
		var found []*nikopb.Profile
		for _, p := range list.Profiles {
			if same(p.Name, name) {
				found = append(found, p)
			}
		}
		if len(found) == 1 {
			return found[0], nil
		}
		if len(found) > 1 {
			ids := make([]string, len(found))
			for i, p := range found {
				ids[i] = strconv.FormatInt(p.Id, 10)
			}
			return nil, a.fail("profiles named %[2]q: %[1]d; give the id (%[3]s)", "профилей с именем %[2]q: %[1]d; укажите id (%[3]s)",
				len(found), name, strings.Join(ids, ", "))
		}
	}
	return nil, a.fail("no profile %q (nikoctl list)", "нет профиля %q (nikoctl list)", name)
}

// connect: the profile asked (else the selected one) connected in the mode asked (NikoService.Connect), and only
// then selected (as the window's list selects it) and the mode kept in the settings (as the window's switch keeps
// it): a connect that fails leaves the selection and the settings as they were, and says what runs now (nowLine).
func (a *app) connectCommand(flags *endpointFlags, args []string) error {
	set := flag.NewFlagSet("connect", flag.ContinueOnError)
	mode := set.String("mode", "", "")
	args, err := parse(set, flags, args)
	if err != nil {
		return err
	}
	if len(args) > 1 {
		return usageError{a.t("connect takes one profile at most", "connect принимает не больше одного профиля")}
	}
	var request nikopb.ConnectRequest
	switch *mode {
	case "":
	case "proxy":
		request.Mode = nikopb.ConnectRequest_PROXY.Enum()
	case "vpn":
		request.Mode = nikopb.ConnectRequest_VPN.Enum()
	default:
		return usageError{fmt.Sprintf(a.t("no mode %q: proxy or vpn", "нет режима %q: proxy или vpn"), *mode)}
	}
	c, err := a.dial(flags)
	if err != nil {
		return err
	}
	defer c.Close()
	var asked *nikopb.Profile
	if len(args) == 1 {
		if asked, err = a.findProfile(c, args[0]); err != nil {
			return err
		}
		request.ProfileId = asked.Id
	}
	ctx, cancel := context.WithTimeout(context.Background(), connectWhole)
	_, err = c.niko.Connect(ctx, &request)
	cancel()
	if err != nil {
		// the daemon's error ends with what runs now; said again in the run's language, from the daemon's state
		failure := a.callError(err)
		if now := a.nowLine(a.status(c), asked); now != "" {
			return fmt.Errorf("%w\n%s", failure, now)
		}
		return failure
	}
	if asked != nil {
		ctx, cancel := context.WithTimeout(context.Background(), shortCall)
		_, err = c.niko.Select(ctx, &nikopb.ProfileId{Id: asked.Id})
		cancel()
		if err != nil {
			return a.callError(err)
		}
	}
	if *mode != "" {
		ctx, cancel := context.WithTimeout(context.Background(), shortCall)
		_, err = c.niko.UpdateSettings(ctx, &nikopb.SettingsUpdate{Settings: &nikopb.Settings{ServiceMode: *mode},
			Fields: []string{"service_mode"}})
		cancel()
		if err != nil {
			return a.callError(err)
		}
	}
	s := a.status(c)
	if s.State == stateError {
		return a.fail("the core did not start: %s", "ядро не запустилось: %s", plain(s.Error))
	}
	name := ""
	if s.Connected != nil {
		// what the daemon says it runs
		name, s.Mode = s.Connected.Name, s.Connected.Mode
	} else if s.Profile != nil {
		name = s.Profile.Name
	}
	a.say("Connected: %s, %s mode", "Подключено: %s, режим %s", plain(name), plain(a.modeName(s.Mode)))
	if s.Mode == "proxy" && s.Port != 0 {
		a.say("Local proxy: %s:%d (HTTP and SOCKS5)", "Локальный прокси: %s:%d (HTTP и SOCKS5)", s.Listen, s.Port)
		if !s.SystemProxy.On {
			a.note("The system proxy is off: nikoctl proxy on", "Системный прокси выключен: nikoctl proxy on")
		}
	}
	return nil
}

// nowLine says what runs after a connect that failed, as the daemon tells it (status): through which profile, and
// that it is not the one asked for; "" where the daemon's state could not be learned.
func (a *app) nowLine(s statusReport, asked *nikopb.Profile) string {
	switch {
	case s.State == stateUnknown:
		return ""
	case s.State != stateConnected:
		return a.t("Now: not connected", "Сейчас: не подключено")
	case !s.Tells:
		return a.t("Now: connected; this service does not tell through which profile (nikod before 1.69.2)",
			"Сейчас: подключено; через какой профиль, эта служба не сообщает (nikod до 1.69.2)")
	case s.Connected == nil:
		return a.t("Now: connected, but not through a profile of yours that the service knows (a config started "+
			"without a profile, or the core is another user's)",
			"Сейчас: подключено, но не через ваш профиль, известный службе (конфигурация запущена без профиля "+
				"или ядро другого пользователя)")
	}
	line := fmt.Sprintf(a.t("Now: connected through %s (id %d), %s mode", "Сейчас: подключено через %s (id %d), режим %s"),
		plain(s.Connected.Name), s.Connected.ID, plain(a.modeName(s.Connected.Mode)))
	if asked != nil && asked.Id != s.Connected.ID {
		line += fmt.Sprintf(a.t(" — not through %s (id %d), which was asked for", " — не через %s (id %d), который запрошен"),
			plain(asked.Name), asked.Id)
	}
	return line
}

// disconnect: the core stopped (ManagedService.StopService), and the system proxy nikoctl set put back as it was:
// without the core it would lead nowhere.
func (a *app) disconnectCommand(flags *endpointFlags, args []string) error {
	set := flag.NewFlagSet("disconnect", flag.ContinueOnError)
	args, err := parse(set, flags, args)
	if err != nil {
		return err
	}
	if len(args) != 0 {
		return usageError{a.t("disconnect takes no arguments", "disconnect не принимает аргументов")}
	}
	c, err := a.dial(flags)
	if err == nil {
		defer c.Close()
		ctx, cancel := context.WithTimeout(context.Background(), connectCall)
		_, err = c.managed.StopService(ctx, &emptypb.Empty{})
		cancel()
		err = a.callError(err)
	}
	if err == nil {
		a.say("Disconnected", "Отключено")
	}
	// root's state is not the user's: the proxy nikoctl set for the user is the user's to put back
	if runningAsRoot() {
		a.rootProxyNote()
		return err
	}
	if proxyErr := a.proxyOffAfterStop(); proxyErr != nil {
		return errors.Join(err, proxyErr)
	}
	return err
}

// The core's states, as status says them.
const (
	stateConnected     = "connected"
	stateDisconnected  = "disconnected"
	stateConnecting    = "connecting"
	stateDisconnecting = "disconnecting"
	stateError         = "error"
	stateUnknown       = "unknown"
)

// statusReport is what status says, as --json gives it.
type statusReport struct {
	State string `json:"state"`
	// Error: the core's words for a start that failed; the reason the state is unknown
	Error string `json:"error,omitempty"`
	// Connected: the caller's profile the core runs, as the daemon tells it (Info.connection); none where the core
	// does not run, runs a config started without a profile, or is another user's. Tells: the daemon tells it at
	// all (nikod from 1.69.2)
	Connected *connectedProfile `json:"connected,omitempty"`
	Tells     bool              `json:"tells_connected"`
	// Profile: the selected profile, which a connect without a profile takes; not the connected one
	Profile *listedProfile `json:"profile,omitempty"`
	// Mode, Port and Listen: the settings' (the mode is the one connect keeps there); none where the store is not
	// this caller's (Store says why)
	Mode        string            `json:"mode,omitempty"`
	Port        int32             `json:"port,omitempty"`
	Listen      string            `json:"listen,omitempty"`
	Store       string            `json:"store,omitempty"`
	SystemProxy systemProxyReport `json:"system_proxy"`
	Service     serviceReport     `json:"service"`
}

// connectedProfile is the profile the core runs: its name when it was connected, and the mode it was connected in.
type connectedProfile struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Mode string `json:"mode"`
	// Through: with the choice of its group's best profile, the one the core goes through now
	Through *connectedThrough `json:"through,omitempty"`
}

type connectedThrough struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// systemProxyReport is the system proxy: on, at which server, and whose: the daemon's (its platform's, for the core's
// owner: the setting system_proxy, on Windows on by default) or nikoctl's own (Linux, proxy on).
type systemProxyReport struct {
	On     bool   `json:"on"`
	Server string `json:"server,omitempty"`
	Owner  string `json:"owner,omitempty"`
}

// The system proxy's owners, as status says them.
const (
	proxyOwnerDaemon  = "daemon"
	proxyOwnerNikoctl = "nikoctl"
)

type serviceReport struct {
	Address     string `json:"address"`
	Development bool   `json:"development"`
	Niko        string `json:"niko"`
	Core        string `json:"core"`
	API         int32  `json:"api"`
	StoreSchema int32  `json:"store_schema"`
}

// status: the core's state (StartedService's first ServiceStatus), the profile it runs (Info.connection) and the
// selected one, which need not be the same (a connect that failed, a selection changed since), the mode and the
// local proxy from the settings, the system proxy nikoctl set, and the service (NikoService.GetInfo). Only the
// service's failure fails it; the rest says what it could not learn.
func (a *app) statusCommand(flags *endpointFlags, args []string) error {
	set := flag.NewFlagSet("status", flag.ContinueOnError)
	asJSON := set.Bool("json", false, "")
	args, err := parse(set, flags, args)
	if err != nil {
		return err
	}
	if len(args) != 0 {
		return usageError{a.t("status takes no arguments", "status не принимает аргументов")}
	}
	c, err := a.dial(flags)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), shortCall)
	info, err := c.niko.GetInfo(ctx, &nikopb.GetInfoRequest{})
	cancel()
	if err != nil {
		return a.callError(err)
	}
	s := a.status(c)
	s.Service = serviceReport{Address: c.endpoint.address, Development: c.endpoint.development(),
		Niko: info.NikoVersion, Core: info.CoreVersion, API: info.Api, StoreSchema: info.StoreSchema}
	if *asJSON {
		return a.printJSON(s)
	}
	w := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
	row := func(en, ru, value string) { fmt.Fprintf(w, "%s:\t%s\n", a.t(en, ru), value) }
	state := a.stateName(s.State)
	if s.Error != "" {
		state += " (" + plain(s.Error) + ")"
	}
	row("State", "Состояние", state)
	if s.Store != "" {
		row("Profiles", "Профили", s.Store)
	}
	if s.Connected != nil {
		row("Connected through", "Подключено через", fmt.Sprintf(a.t("%s (id %d), %s mode", "%s (id %d), режим %s"),
			plain(s.Connected.Name), s.Connected.ID, plain(a.modeName(s.Connected.Mode))))
		if t := s.Connected.Through; t != nil {
			row("Best of its group now", "Лучший в группе сейчас", fmt.Sprintf("%s (id %d)", plain(t.Name), t.ID))
		}
	} else if s.Tells && s.State == stateConnected {
		row("Connected through", "Подключено через", a.t("not a profile of yours that the service knows",
			"не ваш профиль, известный службе"))
	}
	if s.Profile != nil {
		row("Selected", "Выбран", fmt.Sprintf("%s (id %d)", plain(s.Profile.Name), s.Profile.ID))
	} else if s.Store == "" {
		row("Selected", "Выбран", a.t("no profile", "нет профиля"))
	}
	if s.Mode != "" {
		mode := plain(a.modeName(s.Mode))
		if s.Connected != nil && s.Connected.Mode != s.Mode {
			mode += a.t(" (the settings': the next connect's)", " (в настройках: для следующего подключения)")
		}
		row("Mode", "Режим", mode)
	}
	if s.Port != 0 {
		row("Local proxy", "Локальный прокси", fmt.Sprintf("%s:%d", s.Listen, s.Port))
	}
	proxy := a.t("off", "выключен")
	if s.SystemProxy.On {
		proxy = a.t("on", "включён")
		if s.SystemProxy.Server != "" {
			proxy += ", " + s.SystemProxy.Server
		}
		if s.SystemProxy.Owner == proxyOwnerDaemon {
			proxy += a.t(" (the daemon's)", " (демона)")
		} else {
			proxy += a.t(" (nikoctl's)", " (nikoctl)")
		}
	}
	row("System proxy", "Системный прокси", proxy)
	service := fmt.Sprintf("nikod %s, %s %s, API %d", plain(info.NikoVersion), a.t("core", "ядро"),
		plain(info.CoreVersion), info.Api)
	row("Service", "Служба", service)
	address := plain(s.Service.Address)
	if s.Service.Development {
		address += a.t(" (development mode)", " (режим разработки)")
	}
	row("Address", "Адрес", address)
	return w.Flush()
}

// status is what a status says but the service's own: each part as far as it could be learned.
func (a *app) status(c *client) statusReport {
	s := statusReport{State: stateUnknown}
	ctx, cancel := context.WithTimeout(context.Background(), shortCall)
	defer cancel()
	if stream, err := c.started.SubscribeServiceStatus(ctx, &emptypb.Empty{}); err != nil {
		s.Error = a.callError(err).Error()
	} else if current, err := stream.Recv(); err != nil {
		s.Error = a.callError(err).Error()
	} else {
		switch current.Status {
		case daemon.ServiceStatus_IDLE:
			s.State = stateDisconnected
		case daemon.ServiceStatus_STARTING:
			s.State = stateConnecting
		case daemon.ServiceStatus_STARTED:
			s.State = stateConnected
		case daemon.ServiceStatus_STOPPING:
			s.State = stateDisconnecting
		case daemon.ServiceStatus_FATAL:
			s.State, s.Error = stateError, current.ErrorMessage
		}
	}
	// the system proxy: the daemon's where the running core has it on, else nikoctl's own where it set one
	if current, err := c.managed.GetSystemProxyStatus(ctx, &emptypb.Empty{}); err == nil && current.Available &&
		current.Enabled {
		s.SystemProxy = systemProxyReport{On: true, Owner: proxyOwnerDaemon}
	} else if saved, err := a.savedProxy(); err == nil && saved != nil {
		s.SystemProxy = systemProxyReport{On: true, Server: saved.Server, Owner: proxyOwnerNikoctl}
	}
	// the profile the core runs, where the daemon tells it
	if info, err := c.niko.GetInfo(ctx, &nikopb.GetInfoRequest{}); err == nil && info.Connection != nil {
		s.Tells = true
		if now := info.Connection; now.Running && now.ProfileId != 0 {
			s.Connected = &connectedProfile{ID: now.ProfileId, Name: now.Name, Mode: now.Mode}
			if now.AutoSelect && now.ThroughId != 0 {
				s.Connected.Through = &connectedThrough{ID: now.ThroughId}
				if p, err := c.niko.GetProfile(ctx, &nikopb.ProfileId{Id: now.ThroughId}); err == nil {
					s.Connected.Through.Name = p.Name
				}
			}
		}
	}
	selected, err := c.niko.GetSelected(ctx, &nikopb.Empty{})
	if storeRefused(err) {
		s.Store = a.t("none for this caller (the service did not verify who calls)",
			"нет для этого вызывающего (служба не проверила, кто вызывает)")
		return s
	}
	if err == nil && selected.Id != 0 {
		if p, err := c.niko.GetProfile(ctx, &nikopb.ProfileId{Id: selected.Id}); err == nil {
			s.Profile = &listedProfile{ID: p.Id, Name: p.Name, Type: p.Type, Address: p.Address, Selected: true}
		}
	}
	if settings, err := c.niko.GetSettings(ctx, &nikopb.Empty{}); err == nil {
		s.Mode, s.Port, s.Listen = settings.ServiceMode, settings.MixedPort, "127.0.0.1"
		if settings.AllowAccess {
			s.Listen = "0.0.0.0"
		}
		// the daemon's system proxy is the local proxy on this machine (nikoconf's SystemProxy); with access from the
		// LAN and no password it is a port of its own, which the settings do not say
		if s.SystemProxy.Owner == proxyOwnerDaemon && s.Port != 0 &&
			!(settings.AllowAccess && settings.MixedPassword == "" && settings.ServiceMode == "proxy") {
			s.SystemProxy.Server = net.JoinHostPort("127.0.0.1", strconv.Itoa(int(s.Port)))
		}
	}
	return s
}

func (a *app) stateName(state string) string {
	switch state {
	case stateConnected:
		return a.t("connected", "подключено")
	case stateDisconnected:
		return a.t("disconnected", "отключено")
	case stateConnecting:
		return a.t("connecting", "подключение")
	case stateDisconnecting:
		return a.t("disconnecting", "отключение")
	case stateError:
		return a.t("error", "ошибка")
	}
	return a.t("unknown", "неизвестно")
}

func (a *app) modeName(mode string) string {
	switch mode {
	case "proxy":
		return a.t("proxy", "прокси")
	case "vpn":
		return "VPN"
	}
	return mode
}

// log: the lines the daemon keeps of the core's log (StartedService.SubscribeLog's first batch); with -f the new
// ones as they come, until interrupted.
func (a *app) logCommand(flags *endpointFlags, args []string) error {
	set := flag.NewFlagSet("log", flag.ContinueOnError)
	follow := set.Bool("f", false, "")
	args, err := parse(set, flags, args)
	if err != nil {
		return err
	}
	if len(args) != 0 {
		return usageError{a.t("log takes no arguments", "log не принимает аргументов")}
	}
	c, err := a.dial(flags)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	stream, err := c.started.SubscribeLog(ctx, &emptypb.Empty{})
	if err != nil {
		return a.callError(err)
	}
	for first := true; ; first = false {
		batch, err := stream.Recv()
		if err != nil {
			// interrupted, or the daemon ended the stream (it stops)
			if ctx.Err() != nil || errors.Is(err, io.EOF) {
				return nil
			}
			return a.callError(err)
		}
		if batch.Reset_ && !first {
			a.note("--- the log was cleared ---", "--- журнал очищен ---")
		}
		for _, line := range batch.Messages {
			// the terminal's colours the core writes and every other sequence and control character (text.go)
			fmt.Fprintln(a.stdout, plain(line.Message))
		}
		if !*follow {
			return nil
		}
	}
}

// printJSON writes JSON whose bytes a terminal may show: encoding/json escapes C0 and the line separators but leaves
// C1 (U+0080–U+009F, among them CSI and OSC alone), DEL and the format characters (the bidirectional overrides and
// isolates, zero-width ones, the BOM) as they are, which a name of a provider's could carry to the terminal. They are
// written as \uXXXX (surrogate pairs past U+FFFF), which is the same string to whatever parses the JSON.
func (a *app) printJSON(value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(a.stdout, "%s\n", terminalSafeJSON(data))
	return err
}

// terminalSafeJSON escapes the runes plain() takes out in JSON's own way. Inside strings encoding/json has escaped C0
// already; outside them JSON is ASCII, the indentation's line ends its only control characters, which stay.
func terminalSafeJSON(data []byte) []byte {
	var out bytes.Buffer
	for _, r := range string(data) {
		if r == '\n' || !unicode.IsControl(r) && !unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			out.WriteRune(r)
			continue
		}
		if r > 0xffff {
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(&out, "\\u%04x\\u%04x", high, low)
		} else {
			fmt.Fprintf(&out, "\\u%04x", r)
		}
	}
	return out.Bytes()
}

// test: profiles tested without a connection (NikoService.TestProfiles, the window's «Проверить все»): a group's, the
// profiles named, or all; each result on its line as it comes, the daemon's words as the terminal may show them.
func (a *app) testCommand(flags *endpointFlags, args []string) error {
	set := flag.NewFlagSet("test", flag.ContinueOnError)
	urlTest := set.Bool("url", false, "")
	group := set.String("group", "", "")
	args, err := parse(set, flags, args)
	if err != nil {
		return err
	}
	if *group != "" && len(args) > 0 {
		return usageError{a.t("test takes a group or profiles, not both", "test принимает группу или профили, не то и другое")}
	}
	c, err := a.dial(flags)
	if err != nil {
		return err
	}
	defer c.Close()
	request := &nikopb.TestRequest{}
	if *urlTest {
		request.Mode = nikopb.TestRequest_URL_TEST
	}
	groups, _, err := a.groups(c)
	if err != nil {
		return err
	}
	names := map[int64]string{}
	for _, g := range groups {
		for _, p := range g.Profiles {
			names[p.ID] = p.Name
		}
	}
	if *group != "" {
		if request.GroupId, err = a.findGroup(groups, *group); err != nil {
			return err
		}
	}
	for _, arg := range args {
		p, err := a.findProfile(c, arg)
		if err != nil {
			return err
		}
		request.Ids = append(request.Ids, p.Id)
	}
	ctx, cancel := context.WithTimeout(context.Background(), testCall)
	defer cancel()
	stream, err := c.niko.TestProfiles(ctx, request)
	if err != nil {
		return a.callError(err)
	}
	var result *nikopb.TaskProgress
	for {
		progress, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return a.callError(err)
		}
		if progress.Done {
			result = progress
		} else if t := progress.Test; t != nil {
			fmt.Fprintf(a.stdout, "%d\t%s\t%s\n", t.Id, plain(names[t.Id]), a.testText(t))
		}
	}
	if result == nil {
		return a.fail("the test ended without its result", "проверка закончилась без результата")
	}
	if result.Code != 0 {
		return a.callError(status.Error(codes.Code(result.Code), result.Error))
	}
	a.note("Tested: %d", "Проверено: %d", len(result.Ids))
	return nil
}

// testText is a profile's test as a list shows it: the time, or why it did not answer.
func (a *app) testText(t *nikopb.ProfileTest) string {
	switch t.Status {
	case nikopb.ProfileTest_AVAILABLE:
		return fmt.Sprintf(a.t("%d ms", "%d мс"), t.PingMs)
	case nikopb.ProfileTest_UNREACHABLE:
		return a.t("unreachable", "не отвечает") + ": " + plain(t.Error)
	case nikopb.ProfileTest_UNTESTED:
		return a.t("not tested", "не проверен") + ": " + plain(t.Error)
	}
	return a.t("error", "ошибка") + ": " + plain(t.Error)
}

// findGroup is a group by its id, else by its name as list shows it: the same name exactly, else but for case; one
// alone.
func (a *app) findGroup(groups []listedGroup, name string) (int64, error) {
	if id, err := strconv.ParseInt(name, 10, 64); err == nil {
		for _, g := range groups {
			if g.ID == id {
				return id, nil
			}
		}
	}
	for _, same := range []func(string, string) bool{func(x, y string) bool { return x == y }, strings.EqualFold} {
		var found []int64
		for _, g := range groups {
			if same(a.groupName(g), name) {
				found = append(found, g.ID)
			}
		}
		if len(found) == 1 {
			return found[0], nil
		}
		if len(found) > 1 {
			return 0, a.fail("groups named %q: %d; give the id", "групп с именем %q: %d; укажите id", name, len(found))
		}
	}
	return 0, a.fail("no group %q (nikoctl list)", "нет группы %q (nikoctl list)", name)
}
