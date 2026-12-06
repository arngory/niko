package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
)

// usageError is a wrong command line: its message, then the usage, and exit code 2.
type usageError struct{ message string }

func (e usageError) Error() string { return e.message }

// endpointFlags are where the daemon is, given on the command line: before the command or among its own flags.
type endpointFlags struct {
	address string
	socket  string
}

func (f *endpointFlags) register(set *flag.FlagSet) {
	set.StringVar(&f.address, "address", f.address, "")
	set.StringVar(&f.socket, "socket", f.socket, "")
}

// commands are nikoctl's commands, in the order of its usage.
var commands = []struct {
	name string
	run  func(a *app, endpoint *endpointFlags, args []string) error
}{
	{"import", (*app).importCommand},
	{"list", (*app).listCommand},
	{"connect", (*app).connectCommand},
	{"test", (*app).testCommand},
	{"ping", (*app).pingCommand},
	{"trace", (*app).traceCommand},
	{"forward", (*app).forwardCommand},
	{"disconnect", (*app).disconnectCommand},
	{"proxy", (*app).proxyCommand},
	{"status", (*app).statusCommand},
	{"log", (*app).logCommand},
}

func (a *app) usage() string {
	return a.t(`Usage: nikoctl [--address 127.0.0.1:PORT | --socket PATH] COMMAND [ARGUMENTS]

Commands:
  import -|FILE|LINK   import share links, a subscription or a raycontrol node's invite, from stdin (-)
                       or a file: a link in the command line is visible to other users of the computer
                       (--group ID: into that group; an invite's PIN is asked without echo, or read from
                       --pin-file FILE or NIKOCTL_PIN)
  list                 the groups and their profiles, * the selected one (--json; --full-links: the
                       subscriptions' whole addresses, their tokens with them, not their hosts alone)
  connect [PROFILE]    connect with a profile by its id or name, else the selected one
                       (--mode proxy|vpn: the mode, kept in the settings as the window keeps it)
  test [PROFILE...]    ping profiles without connecting, by id or name, else all (--group GROUP: a
                       group's, by id or name; --url: a URL test through each, the service's owner's alone)
  ping HOST            ICMP echo through the connected profile, with no VPN and no privileges, where the
                       profile carries it: a naive profile of a raycontrol node with ICMP on, a WireGuard
                       profile (-c N: echoes, 4; -i S: seconds between them, 1; -s BYTES: their data, 56;
                       -W S: seconds an answer is waited for, 5; -t TTL: their hop limit, 64: the router
                       where it ends answers); fails where no reply came
  trace HOST           the routers on the way to HOST beyond the node, hop by hop, as mtr's report, through
                       the same profiles as ping: hop 0 is the node, timed through the tunnel (which has no
                       router hops), hop 1 the first router after it; for each hop who answered, the loss
                       and the times in ms (-m N: hops at most, 30, through a naive node 64 at most;
                       -c N: cycles, 10; -i S: seconds between cycles, 1; -W S: seconds an answer is waited
                       for, 5 at most; -s BYTES: the probes' data, 56; --rate N: probes a second, 10, 20 at
                       most: the node drops what is over its limits, and faster reads as loss; --json).
                       A ping running at the same time shares the node's budget. Addresses only: no names
                       are looked up, with -n or without
  forward list|add|remove
                       local forwards: add tcp|udp|both:PORT=HOST:PORT listens on localhost's PORT
                       (127.0.0.1 and ::1) and sends its connections and datagrams to HOST:PORT through
                       the connected profile (a forward to a DNS server reaches that server; HOST is
                       a server, never this computer); remove tcp|udp|both:PORT, PORT or all; a change
                       is applied on the next connect. A forward asks for no login and listens on the
                       loopback alone. TCP: on Linux only the user who connected can use it; on
                       Windows any local user can. UDP: a UDP forward can be used by any program of
                       any user of this computer. A forward any local user can use is added beside the
                       local proxy's password, or in a daemon that serves the whole computer, only
                       with add --any-local-user, which says so.
                       A TCP client that sends and closes at once (echo x >/dev/tcp/127.0.0.1/PORT,
                       nc -q0) is refused on Linux: keep the connection open until the answer
  disconnect           stop the core; the system proxy nikoctl set is put back as it was
  proxy on|off         your system proxy to the local proxy, or back as it was: the daemon's where the
                       running core has one (the setting system_proxy), else nikoctl's own (GNOME, KDE)
                       (--port PORT: another port than the settings' mixed port)
  status               connected or not, the profile, the mode, the port, the service (--json)
  log [-f]             the core's log; -f: follow it

The service: its socket %s by default; --socket PATH or NIKOD_SOCKET; --address 127.0.0.1:PORT or
NIKOD_ADDRESS for a daemon in development mode (nikod run --listen 127.0.0.1:PORT -D DIR). Development mode
checks neither side: another user of this computer may take the port first and answer as the service.
`, `Использование: nikoctl [--address 127.0.0.1:ПОРТ | --socket ПУТЬ] КОМАНДА [АРГУМЕНТЫ]

Команды:
  import -|ФАЙЛ|ССЫЛКА  импорт ссылок, подписки или приглашения узла raycontrol из stdin (-) или файла:
                        ссылку в командной строке видят другие пользователи компьютера
                        (--group ID: в эту группу; PIN приглашения спрашивается без эха или берётся
                        из --pin-file ФАЙЛ или NIKOCTL_PIN)
  list                  группы и их профили, * — выбранный (--json; --full-links: полные адреса подписок,
                        с их токенами, а не только хосты)
  connect [ПРОФИЛЬ]     подключиться через профиль по id или имени, иначе через выбранный
                        (--mode proxy|vpn: режим, сохраняется в настройках, как в окне)
  test [ПРОФИЛЬ...]    пинг профилей без подключения, по id или имени, иначе всех (--group ГРУППА:
                        профили группы по id или имени; --url: URL-тест через каждый, только у
                        владельца службы)
  ping ХОСТ             ICMP-эхо через подключённый профиль, без VPN и без прав, если профиль его несёт:
                        naive узла raycontrol с включённым ICMP, профиль WireGuard (-c N: запросов, 4;
                        -i S: секунд между ними, 1; -s БАЙТ: данных в запросе, 56; -W S: секунд ожидания
                        ответа, 5; -t TTL: предел хопов, 64: отвечает маршрутизатор, на котором он
                        кончился); ошибка, если не пришло ни одного ответа
  trace ХОСТ            маршрутизаторы на пути к ХОСТУ за узлом, хоп за хопом, как отчёт mtr, через те же
                        профили, что и ping: хоп 0 — сам узел, время через туннель (в туннеле хопов
                        маршрутизаторов нет), хоп 1 — первый маршрутизатор за узлом; по каждому хопу — кто
                        ответил, потери и времена в мс (-m N: хопов не больше, 30, через узел naive не
                        больше 64; -c N: циклов, 10; -i S: секунд между циклами, 1; -W S: секунд ожидания
                        ответа, не больше 5; -s БАЙТ: данных в пробе, 56; --rate N: проб в секунду, 10, не
                        больше 20: что сверх пределов узла, он отбрасывает, и быстрее — значит мнимые
                        потери; --json). ping, идущий одновременно, делит с ней предел узла. Только
                        адреса: имена не запрашиваются, с -n и без
  forward list|add|remove
                        локальные пробросы: add tcp|udp|both:ПОРТ=ХОСТ:ПОРТ слушает ПОРТ на localhost
                        (127.0.0.1 и ::1) и отправляет соединения и датаграммы на ХОСТ:ПОРТ через
                        подключённый профиль (проброс на DNS-сервер доходит до этого сервера; ХОСТ —
                        сервер, а не этот компьютер); remove tcp|udp|both:ПОРТ, ПОРТ или all; изменение
                        применяется при следующем подключении. Логина у проброса нет, слушает он только
                        loopback. TCP: на Linux им пользуется только тот, кто подключился; на Windows —
                        любой локальный пользователь. UDP: пробросом UDP может пользоваться любая
                        программа любого пользователя этого компьютера. Проброс, доступный любому
                        локальному пользователю, рядом с паролем локального прокси или в демоне,
                        который обслуживает весь компьютер, добавляется только через
                        add --any-local-user — это и есть согласие.
                        TCP-клиент, который отправил и сразу закрыл соединение
                        (echo x >/dev/tcp/127.0.0.1/ПОРТ, nc -q0), на Linux получает отказ: держите
                        соединение открытым до ответа
  disconnect            остановить ядро; системный прокси, если его ставил nikoctl, возвращается как был
  proxy on|off          ваш системный прокси на локальный прокси или обратно, как был: демона, если он
                        есть у работающего ядра (настройка system_proxy), иначе свой (GNOME, KDE)
                        (--port ПОРТ: другой порт вместо mixed-порта настроек)
  status                подключено ли, профиль, режим, порт, служба (--json)
  log [-f]              журнал ядра; -f: следить за ним

Служба: по умолчанию её сокет %s; --socket ПУТЬ или NIKOD_SOCKET; --address 127.0.0.1:ПОРТ или
NIKOD_ADDRESS — служба в режиме разработки (nikod run --listen 127.0.0.1:ПОРТ -D КАТАЛОГ). Режим разработки
не проверяет ни одну сторону: порт может занять другой пользователь компьютера и ответить вместо службы.
`)
}

// run runs a command line: the exit code.
func (a *app) run(args []string) int {
	var endpoint endpointFlags
	global := flag.NewFlagSet("nikoctl", flag.ContinueOnError)
	global.SetOutput(io.Discard)
	endpoint.register(global)
	err := global.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintf(a.stdout, a.usage(), defaultSocket)
		return exitOK
	}
	if err != nil {
		err = usageError{err.Error()}
	}
	if err == nil && global.NArg() == 0 {
		err = usageError{a.t("no command", "нет команды")}
	}
	if err == nil {
		name := global.Arg(0)
		if name == "help" {
			fmt.Fprintf(a.stdout, a.usage(), defaultSocket)
			return exitOK
		}
		err = usageError{a.t("no command ", "нет команды ") + name}
		for _, c := range commands {
			if c.name == name {
				err = c.run(a, &endpoint, global.Args()[1:])
				break
			}
		}
	}
	if err == nil {
		return exitOK
	}
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintf(a.stdout, a.usage(), defaultSocket)
		return exitOK
	}
	fmt.Fprintln(a.stderr, "nikoctl: "+err.Error())
	var usage usageError
	if errors.As(err, &usage) {
		fmt.Fprintf(a.stderr, a.usage(), defaultSocket)
		return exitUsage
	}
	return exitError
}

// parse parses a command's flags, which may come before, between and after its arguments (the endpoint's among
// them); "--" ends them. The arguments.
func parse(set *flag.FlagSet, endpoint *endpointFlags, args []string) ([]string, error) {
	set.SetOutput(io.Discard)
	endpoint.register(set)
	var rest []string
	for i, arg := range args {
		if arg == "--" {
			rest = args[i+1:]
			args = args[:i]
			break
		}
	}
	var positional []string
	for {
		if err := set.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, usageError{err.Error()}
		}
		args = set.Args()
		if len(args) == 0 {
			break
		}
		positional = append(positional, args[0])
		args = args[1:]
	}
	return append(positional, rest...), nil
}
