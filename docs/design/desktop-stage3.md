# Этап 3 десктопа: `nikod` и `NikoService` (план, решения владельца от 2026-11-17)

Черновик для владельца, 2026-11-17. Ничего из этого ещё не сделано. Проверено по коду: этот репозиторий на `905b14c`,
форк ядра на `489ccbd` (тот, что закреплён в `buildScript/lib/core/get_source_env.sh`), raycontrol на `4e772ac`.
Ссылки `файл:строка` — на эти коммиты. Пути форка даны от его корня; пути Kotlin без префикса (`fmt/…`,
`raycontrol/…`, `database/…`) — от `app/src/main/java/io/niko/`, как в [desktop-requirements.md](../spec/desktop-requirements.md).

Этап 3 по [desktop.md](desktop.md): «`nikod` + `NikoService`: хранилище профилей, импорт ссылок и подписок, сборка
конфига в Go», готово, когда «golden-тесты Go = Kotlin». Ниже: что есть на самом деле, что переносить, набросок API,
хранилище, golden-тесты, сборка `nikod`, порядок работ и что решить владельцу.

## 1. Что есть на самом деле

### Окно

- Flutter, около 4000 строк Dart в `desktop/lib`. Умеет то, что описано в
  [README окна](https://github.com/arngory/niko-desktop/blob/main/README.ru.md): главная с готовым JSON, журнал, отчёты, проверка NAT, соединения. Все вызовы — к трём службам форка:
  `DesktopService`, `StartedService`, `ManagedService` (`desktop/lib/daemon/daemon.dart`).
- **Релизная сборка окна с демоном не связана вовсе.** Связь есть только по TCP и только в сборке с `NIKO_DEV`
  (`desktop/lib/main.dart:14`, `:24`); без флага демона у окна нет. Транспорт для релиза (named pipe через worker или
  AF_UNIX) не сделан, выбор отложен на этап 3 (`docs/design/desktop.md:187`). Значит, всё, что даст этап 3, до этого
  выбора проверяется только в режиме разработки.
- Профилей, ссылок и подписок окно не знает. Конфиг — файл, который передаёт `tool/dev.dart`.

### Демон

- `boxdd` — команда апстрима sing-box, не наша: `experimental/boxdd` есть в sing-box v1.14.x и v1.15.0-alpha
  ([pkg.go.dev](https://pkg.go.dev/github.com/sagernet/sing-box@v1.15.0-alpha.13)). Своя правка форка, судя по
  истории и пометкам `niko:`, одна: `53abe2a` (`--listen` на Windows). Апстрим писал демон под своё окно «sing-box
  for desktop» на Electron (см. комментарии про libuv и Node в `experimental/boxdd/server_windows.go:12-24`). Там
  профили живут в окне, а демону приходит готовый конфиг. У нас профили и фоновая работа должны жить в службе —
  отсюда правки форка в разделе 6.
- 48 файлов, около 7300 строк Go без сгенерированных. Службы gRPC: `DesktopService` и `ApplicationService`
  (`experimental/boxdd/desktop_service.proto`), `StartedService` и `ManagedService` (`daemon/*.proto`).
  `ApplicationService` обслуживает не демон, а worker (`experimental/boxdd/cmd_worker.go:69`).
- Данные демона разложены по пользователям: `<рабочий каталог>/users/<sha256(SID или uid)>/`
  (`experimental/boxdd/snapshot.go:34`), там `config.json` и `start_options.json`; владелец службы — в `owner.json`.
  Рабочий каталог Windows — `C:\ProgramData\sing-box-daemon` с защищённым DACL: SYSTEM, администраторы, SID службы
  (`cmd_service_windows.go:23`, `security_windows.go:101`). Linux — `/var/lib/sing-box-daemon`.
- Файлы вне каталога пользователя ядро без «небезопасного режима» не читает (`insecure_mode_supported.go`,
  `restrictedFileManager`). Наборы правил и прочие файлы `NikoService` должен класть туда же.
- При старте службы демон сам поднимает последнее ядро, если оно работало: из сохранённого `config.json`, без новой
  сборки (`experimental/boxdd/server.go:126-181`).

### Что в документах устарело или неверно

1. `docs/design/desktop.md:64-74` — схема «окно → named pipe → worker → демон с `NikoService`» описывает цель, а
   не то, что есть. Сейчас окно ходит в демон только по TCP в режиме разработки, worker'а окно не запускает, а
   называется окно `niko_desktop.exe` (`desktop/windows/CMakeLists.txt:7`), не `sing-box.exe`. Нужна пометка
   «цель».
2. Объёмы. `docs/design/desktop.md:91-92`: «около 6000 строк в `io.niko.raycontrol`», «около 7000 строк в
   `io.niko.fmt`» (как парсеры ссылок); `docs/ui/platforms.md:25-27`: 6300, 4800 и 2000. На `905b14c`:
   - `raycontrol` — 6524 строки, 25 файлов;
   - `fmt` — 4850 Kotlin и 2239 Java, всего 7089, но из них 1759 — сам `ConfigBuilder.kt`; парсеры и бины — около
     5300;
   - вне `fmt`: обычные подписки `group/` — 1296 (`RawUpdater.kt` — 921), модель конфига `SingBoxOptions.java` —
     5632, хранилище `database/` — 2212.
3. `docs/design/desktop.md:94-96` и `:109` — «один набор входов прогоняется через Kotlin и через Go». Для парсеров
   ссылок это реально: такие тесты уже идут в JVM (`app/src/test/java/io/niko/fmt/LinkParsersTest.kt`). Для сборки
   конфига — нет:
   - `buildConfig` (`fmt/ConfigBuilder.kt:164`) читает `DataStore` (Room, 46 настроек), DAO Room, около 35 функций
     синглтонов raycontrol (`RayNodes`, `RayChannel`, `RayBrutal`, `RayLanNet`, `RayDnsResolvers`), файлы наборов
     правил, `SagerNet.application`, показывает `Toast` и пишет побочные заметки (`notes`);
   - unit-тесты приложения — чистый JUnit без Robolectric (`app/build.gradle.kts:44-46`); ни один не вызывает
     `buildConfig`;
   - даже сборщики исходящих читают `DataStore.globalAllowInsecure` (`fmt/hysteria/HysteriaFmt.kt:330`,
     `fmt/v2ray/V2RayFmt.kt:690`, `fmt/tuic/TuicFmt.kt:95`), а `applyNikoParams` — резолверы по умолчанию
     (`fmt/NikoParams.kt:31-53`).

   Чтобы Kotlin вообще прогнал входы golden-тестов, нужен шов в Kotlin (раздел 5). В плане этой работы нет.
4. `docs/design/desktop.md:97-99` — «свой proto рядом с `boxdd`» расходится с `docs/ui/platforms.md:61`: там
   `NikoService` в proto — часть общего слоя, из которого генерируются Kotlin и Dart. Предложение: proto в
   `shared/proto`, не в форке (раздел 3).
5. `docs/design/desktop.md:30-31`: «Так видно, что нарисовано, что сделано и чего нет». Для этого в матрице колонки
   «Android» и «Окно». Пример: D-MAIN-06 включает задержку (`URLTest`), окно её не показывает: в «Окне» — «частично».
6. Каждый ID компьютера из описи функций (`docs/ui/functions.md`) — строка матрицы, в том числе 38 ID из решения 12.
   Для этапа 3 из них важны D-ADD-09…11 (импорт из файла, проверка импорта, обработчик ссылок), D-PROFILE-03…08
   (тонкая настройка, цепочка, список, проверка группы, «поделиться», перенос), D-SUB-05…09, D-GROUP-01, D-SET-20…32,
   D-STATE-RELOAD. NAT — одна функция под двумя ID: D-LOG-03 в матрице и D-TOOLS-01 в описи; в матрице есть оба. В
   описи под D-LOG-03 — выгрузка отладочных сведений (`raycontrol/RayDiagnostics.kt`), строки для неё в матрице нет.
7. `desktop-requirements.md:48`, `:59`, `:106-108`, `:187` — «Go: `libcore/exitaddress.go`», «`routetest.go`», то есть
   «нужна обёртка». Обёрткой не обойтись: эти функции берут `*libcore.BoxInstance` (`libcore/exitaddress.go:92`,
   `libcore/routetest.go:77`) и достают роутер из контекста ядра. В `boxdd` ядро живёт в `daemon.Instance`, его
   контекст — неэкспортируемое поле (`daemon/instance.go:26-40`), наружу есть только `Box()`, а у `box.Box` контекста
   нет. Нужны правка форка (`Instance.Context()`) и вынос тел функций из корневого пакета `libcore` (он для
   gomobile) в подпакеты.
8. `desktop-requirements.md:128` — D-STATE-SVC «установить или режим «Прокси»», логика «есть». Режима без службы в `boxdd`
   нет. Демон слушает только `\\.\pipe\ProtectedPrefix\Administrators\sing-box`
   (`experimental/boxdd/server_windows.go:26`), а канал под этим префиксом создают только администраторы и SYSTEM.
   Ядро в worker'е без прав не запускается: у `ApplicationService` такого вызова нет. «Прокси без службы» — новая
   работа. Владелец решил вариант оставить (решение 9, срез 16).
9. `desktop-requirements.md:219` — BG-01 «Kotlin: `fmt/ConfigBuilder.kt`». Источник шире: решения raycontrol (п. 3),
   `RuleSetFiles.kt`, `RoutePresets.kt`, `database/ProfileManager.kt`, `bg/proto/TestInstance.kt` (сборка для
   проверки профиля). Без этих входов конфиг узла не собрать.
10. `desktop-requirements.md:228` — BG-10 «в `boxdd` пока не подключено». Верно, и подключать надо в форке: журнал ядра
    попадает в кольцо `StartedService` (`daemon/started_service.go:67`) мимо `libcore/redact.go`.
11. `docs/design/desktop.md:86-89` (имена) верно, но неполно. На апстрим завязаны ещё: имя службы и отображаемое
    имя «sing-box Service» (`cmd_service_windows.go:21`), канал `…\Administrators\sing-box`, каталог
    `C:\ProgramData\sing-box-daemon`, действия polkit `io.nekohasekai.sfl.*` (`authorize_linux.go:24-25`). Если на
    машине стоят и «sing-box for desktop», и Niko, службы, каналы и каталоги совпадут.
12. Задача этапа «импорт подписок» пересекается с этапом 4 («raycontrol в Go: подписка узла»,
    `docs/design/desktop.md:110`). Без узлов raycontrol компьютер умеет только чужие ссылки, а главный сценарий
    Niko — узел по приглашению. Граница — решение 1: узел по приглашению входит в этап 3.

Проверено и верно: сборка `boxdd.exe`, `sing-box.exe`, `libcronet.dll` и тесты Go-пакетов под Windows (`desktop.yml`);
проверки клиента в `boxdd` (`docs/design/desktop.md:76-85`); `--listen` в режиме службы запрещён
(`experimental/boxdd/cmd_run_windows.go:58`).

### Вызовы `boxdd`: что брать готовым и чего нет

**Окно зовёт сам, как сейчас:**

| Что | Вызов |
|---|---|
| Статус, журнал, трафик, соединения, время в сети | `StartedService`: `SubscribeServiceStatus`, `SubscribeLog`, `SubscribeStatus`, `SubscribeConnections`, `GetStartedAt` |
| Смена способа без перезапуска (D-MAIN-11, D-WHY-05) | `SubscribeGroups`, `SelectOutbound`, `URLTest` (группа в работающем ядре) |
| Отключить, системный прокси (D-MAIN-04, D-NAV-02) | `ManagedService.StopService`, `SetSystemProxyEnabled` |
| STUN, качество сети | `StartSTUNTest`, `StartNetworkQualityTest` |
| Отчёты, язык, обновление | `DesktopService` |
| Проверка и формат JSON (D-PROFILE-02) | `ApplicationService.CheckConfig`, `FormatConfig` — у worker'а |

**`NikoService` берёт изнутри процесса (Go, не gRPC):**

- запуск ядра: `Daemon.startServiceLocked` (`experimental/boxdd/server.go:211`) — неэкспортирован; логика
  владельца — в `desktopService.StartService` (`desktop_service.go:55`). Нужен экспорт «запустить конфиг от имени
  вызвавшего»;
- работающее ядро: `StartedService.Instance().Box()` — есть; контекст ядра — нет (см. выше);
- проверка конфига: `StartedService.CheckConfig` — есть;
- ключи устройств для стука: `knock.SetDeviceKey` (`protocol/knock/spa2.go:160`) — есть; в одном процессе с ядром
  ключ, как на Android, в конфиг не попадает.

**Нет:**

- регистрации чужой службы: авторизатор отказывает во всём, кроме трёх служб: «the service is not available»
  (`experimental/boxdd/server.go:372`). `NikoService`, зарегистрированный рядом, вне режима разработки получит
  `PermissionDenied`;
- места в восстановлении: при старте службы и в `ReloadService` берётся сохранённый `config.json`
  (`server.go:171`, `managed.go:39`). `NikoService` должен успеть положить ключи стука, а лучше — пересобрать конфиг;
- проверки профиля без работающего ядра (D-MAIN-08): `URLTest` проверяет группу запущенного ядра, а на Android это
  отдельный экземпляр ядра на каждую проверку (`bg/proto/TestInstance.kt`);
- скрытия секретов в журнале (BG-10);
- обхода туннеля для запросов самой службы. На Android `raysub` и `rayapi` получают `Control`, который защищает
  сокет от VPN (`libcore/raysub.go:120`). В `nikod` при включённом TUN подписки, регистрация и стук пойдут в
  туннель. Нужен `Control`, привязывающий сокет к физическому интерфейсу (по монитору интерфейсов ядра).

## 2. Опись

Пути Kotlin — от `app/src/main/java/io/niko/`. Новые пакеты Go — в модуле `libcore`; имена — предложение.

| Область | Kotlin сейчас | Go сейчас | Написать |
|---|---|---|---|
| Хранилище профилей (BG-02) | `database/`, 2212 строк: `ProxyEntity.kt` 562, `ProxyGroup.kt` 155, `SubscriptionBean.java` 153, `RuleEntity.kt` 109, `ProfileManager.kt` 266, `GroupManager.kt` 115, `DataStore.kt` 391, `preference/*` | нет; `boxdd` хранит только `config.json`, `start_options.json`, `owner.json`, `settings.json` (через `atomicfile`) | `libcore/nikostore`: группы, профили, правила, настройки, схема и переходы, события изменений |
| Ссылки (D-ADD-03, D-PROFILE-07) | `ktx/Formats.kt` (`parseProxies`, 106), `fmt/UniversalFmt.kt` 42, `KryoConverters.java` 190, `BoundedKryoInput.java` 46, `AbstractBean.java` 275, бины Java (2239 вместе с ними); парсеры: `v2ray/V2RayFmt.kt` 783 (vmess, vless, trojan), `v2ray/XHTTP.kt` 112, `hysteria/HysteriaFmt.kt` 390, `naive/NaiveFmt.kt` 136, `shadowsocks/` 126, `socks/` 75, `http/` 45, `tuic/` 99, `trojan_go/` 200, `mieru/` 109, `wireguard/` 159, `trojan/` 18, `proxy/anytls`, `proxy/shadowtls`; параметры Niko: `NikoParams.kt` 185, `DnsTunnel.kt` 268, `PortKnocking.kt` 70, `CertificatePinning.kt` 21, `UdpCarriage.kt` 79 | разбора ссылок нет нигде (ни в `libcore`, ни в форке); есть целевые типы — пакет `option` ядра | `libcore/nikofmt`: бины как структуры Go (имена JSON = имена полей Kotlin), разбор и запись ссылок, чтение `sn://` (Kryo) |
| Обычные подписки (D-SUB, BG-03) | `group/RawUpdater.kt` 921 (base64, Clash YAML, SIP008, `outbounds` sing-box, WireGuard), `group/GroupUpdater.kt` 172, `group/SubscriptionHeaders.kt` 54, `group/SubscriptionLinks.kt` 48, `bg/SubscriptionUpdater.kt` 96 | нет; YAML есть в зависимостях форка (`go.yaml.in/yaml/v3`) | `libcore/nikosub`: загрузка, форматы, `subscription-userinfo`, расписание в службе |
| Подписка узла и приглашения (D-ADD-06, D-NODE, D-MAIN-13) | `raycontrol/Rcdev1.kt` 426 (RCINV1, RCINV2, rcdev1), `RayImport.kt` 111, `RayApi.kt` 255, `RayNodes.kt` 734, `RaySubscription.kt` 753, `RayRows.kt` 130, `RayNodeCard.kt` 102, `RayRelays.kt` 135, `DeviceKeyVault.kt` 52, `DnsAuthKey.kt` 30 | `libcore/rayapi` (543 строки без тестов: регистрация, PIN, вызовы API, личность), `libcore/raysub` (639: загрузка, подписи ed25519 и ML-DSA-65, SPA, файлы приложения), `knock` в форке; RCINV2 читает пока только тест (`libcore/rayapi/interop_test.go`) | `libcore/nikoray`: разбор приглашений, узлы (тот же JSON, что `RayNode.toJson`), payload → профили, обёртка ключей (DPAPI) |
| Сборка конфига (BG-01) | `fmt/ConfigBuilder.kt` 1759, `buildSingBoxOutbound*Bean` в `fmt/*`, `SingBoxOptions.java` 5632, `SingBoxOptionsUtil.kt` 231, `bg/proto/TestInstance.kt` 75 | типы и проверка конфига — пакет `option` ядра; `libcore/options_drift_test.go` сверяет `SingBoxOptions.java` с ядром; `libcore/testdata/config_1_14.json` | `libcore/nikoconf`: `Build(Input) (Result, error)` на типах `option` |
| Наборы правил, пресеты (D-RULES-01, -03, -05, D-SET-08, BG-09) | `RuleSetFiles.kt` 248, `RoutePresets.kt` 66 (только «Россия»), `RuleEntity.kt`, `ProfileManager.kt` (правило рекламы при первом запуске), `ui/AssetsActivity.kt` 387 | `libcore/ruleset_check.go` 84 (`CheckRuleSet`), чтение `.srs` в ядре | в `nikoconf`: элементы `PREFIX+URL`, файл `.kinds`, пресеты; в `nikostore`: загрузка и обновление наборов |
| Настройки (D-SET) | `DataStore.kt` (162 свойства), `Constants.kt` (`Key`, 190 констант); сборка читает 46 из них | `boxdd`: `settings.json` (небезопасный режим, язык), `start_options.json` | подмножество настроек компьютера, типизированное |
| Готовый Go за ядром (D-MAIN-03, D-CHECK, D-NODE-09) | — | `exitaddress.go` 160, `routetest.go` 435, `dohcheck.go` 57, `naive_datagram.go` 134, `redact.go` 108 — все в корневом пакете, на `*BoxInstance` | вынести тела в подпакеты, принимающие `context.Context` ядра; корень оставляет тонкие обёртки для gomobile |

**Соответствие Kotlin → Go:**

- `parseProxies` (`ktx/Formats.kt:106`) → `nikofmt.ParseText`: профили и найденные ссылки подписок;
- `parseV2Ray`, `parseV2RayN`, `parseDuckSoft`, `parseHysteria1/2`, `parseNaive`, `parseShadowsocks`, `parseSOCKS`,
  `parseHttp`, `parseTuic`, `parseTrojanGo`, `parseMieru`, `parseTrojan` → `nikofmt.Parse*`; функции `toUri` →
  `nikofmt.Link`;
- `applyNikoParams` (`fmt/NikoParams.kt:23`) → `nikofmt`, но значения по умолчанию — параметром, а не из
  `DataStore`;
- `parseUniversal`, `toUniversalLink`, `KryoConverters.deserialize` и `deserialize` каждого бина → `nikofmt/kryo`:
  формат Kryo `ByteBufferOutput` (целые big-endian, varint, строки Kryo), версия бина первым `int`;
- `RawUpdater.parseRaw`, `parseJSON`, `parseWireGuard`, `loadClashYaml` → `nikosub.Parse`;
  `SubscriptionHeaders` → `nikosub.ParseUserInfo`, `MoveOf` и др.; загрузка → `nikosub.Client.Fetch`; `doUpdate` →
  `nikosub.Run` (`Prepare`, `Merge`, `ApplyAnswer`);
- `buildSingBoxOutbound*Bean` → `nikoconf.outbound(bean) option.Outbound`; `buildConfig` → `nikoconf.Build`;
- `RuleSetFiles.itemsOf`, `url`, `format`, `file`, `available`, `withoutMissing`, `kinds`, `usableInDns` →
  `nikoconf` (решения) и `nikostore` (файлы); `RoutePresets` → `nikoconf.Presets`;
- `ProxyEntity`, `ProxyGroup`, `SubscriptionBean`, `RuleEntity`, `ProfileManager`, `GroupManager` → типы и методы
  `nikostore`, каждый с событием изменения;
- `Rcinv1.parse`, `Rcinv2.parse`, `Rcdev1.parse` → `nikoray.ParseInvite`, `ParseDevice`; `RayApi.register` →
  `rayapi.Register` (есть) + запись узла; `RayNodes.import`, `update`, `remove`, `forHost`, `ownerOf`, `names`,
  `prepareKnock`, `prepareDeviceKey`, `retainCoreKeys` → `nikoray.Nodes`; `RaySubscription.parse`, `store`, `linksOf`,
  `nextRefresh` → `nikoray.ApplyPayload`; `DeviceKeyVault` → `nikoray/vault`;
- `ExitAddress`, `RouteTest`, `DohCheck`, `NaiveDatagramState` → подпакеты `libcore/exitaddr`, `libcore/routetest` и
  т. д.;
- адаптивная часть raycontrol (`RayChannel`, `RayBrutal`, `RayWatchdog`, `RayDnsResolvers`, `RayLan*`, `RayReport`,
  `RayDatagrams`, `RayYggPeers`) — этап 4. В этапе 3 её решения — входы сборщика со значениями «нет данных».

**Протоколы.** Все исходящие — встроенные в ядро, внешних программ на компьютере нет, кроме slipstream: его клиент —
отдельный процесс, который под Linux запускает сам `nikod` (с 1.69.3, ниже «Slipstream»), а под Windows он не
собирается. Порядок: что раздают узлы raycontrol (naive, Hysteria2, VLESS REALITY и XHTTP, DNS-туннели), потом
trojan, ss, socks, http, tuic, WireGuard и AmneziaWG, anytls, shadowtls, цепочка; mieru, trojan-go, ssh, Hysteria1 —
по запросу. ~~Плагины — те, что ядро не заменило (профили-плагины NekoBox `TYPE_NEKO`, Hysteria1 там, где ядро его не
берёт), — переносятся вместе с API плагинов, запускаются от имени пользователя (решение 10, срез 17).~~ (заменено
2026-11-30: пользовательские дополнения, срез 17, 1.73)

**Slipstream (1.69.3, Linux).** Цепочка та же, что в приложении (`ConfigBuilder.kt`, ветка slipstream):
`nikoconf` на каждый резолвер добавляет в конфиг `direct`-вход на `127.0.0.1` (UDP, свободный порт) с правилом
«этот вход → direct» выше перехвата DNS, а звену профиля ставит `server=127.0.0.1` и порт клиента; вместе с конфигом
сборка отдаёт запуски клиента (`Result.Slipstream`: аргументы, значения узла для окружения (`Env`), порт и чей ключ dnsauth нужен — без самого ключа).
Процессы ведёт `nikod` (`libcore/nikoservice/slipstream.go`):

- клиент — файл `slipstream-client` рядом с `nikod`; другой путь задаёт только переменная окружения самого демона
  `NIKO_SLIPSTREAM_CLIENT` (абсолютный путь; для разработки и пакетов), не вызывающий и не настройка в хранилище;
- запуск без оболочки, аргументы вектором; окружение своё и минимальное: `SLIPSTREAM_DOMAIN`, `SLIPSTREAM_PIN`, `SLIPSTREAM_ALPN`,
  `SLIPSTREAM_SNI` (зона узла, закрепление его ключа, ALPN и имя сервера) и `SLIPSTREAM_DNSAUTH_KEY` (ключ выводится
  из ключа устройства узла при запуске), ничего из окружения демона. С 1.69.4 этих четырёх значений нет и в
  аргументах клиента: аргументы любой пользователь читает в `/proc/<pid>/cmdline` (`ps`), а окружение процесса —
  только его владелец и root (матрица сервера 2026-12-05). В аргументах остались порт, резолверы (порты ядра на
  `127.0.0.1`), `--dnsauth` и `--clock-offset`. Из файла `slipstream.json` демон берёт в окружение только эти четыре
  имени, любое другое — отказ (файл не должен давать клиенту `LD_PRELOAD`). **Нужен клиент не раньше коммита
  arngory/slipstream `4907355d` (ветка `niko`, ранее `client/env-node`: читает четыре переменные; аргумент главнее переменной)**; он же несёт линию закрепления 3e210fdb (`client/pin-alpn-sni`: picoquic 3ef4bd7, только X25519, потерянные Initial повторяются):
  более старый клиент отказывает «Missing required --domain» (код 1). Закрепление клиента (`COMMIT_SLIPSTREAM`)
  меняет отдельный PR после слияния ветки в форке. Ключа нет ни в аргументах, ни в конфиге, ни на диске, ни в журнале:
  журнал называет переменные без значений, а значение вычищается и из собственного вывода клиента. Приложение под
  Android делает так же (`DnsTunnel.slipstreamEnv`, `SlipstreamLaunch.env`): запуск один и тот же, золотые файлы
  общие;
- процесс клиента демон запускает только тому, кого он принимает владельцем ядра: `Connect` проверяет это до первого
  запуска, включая пробный (у демона нет владельца или вызывающий и есть владелец — как в `startServiceFor` у boxdd;
  `owner.json` не читается — отказ), URL-тест доступен только владельцу. Чужой `Connect` профиля со slipstream не
  запускает ничего и получает «the service is owned by another user»;
- `Connect` сначала пробует клиентов (запуск на 0,3 с и остановка): нет файла, не программа, клиент отверг аргументы или
  ключ, не занял свой порт — это ошибка `Connect` с его же словами, ядро не трогается. Потом ядро, и только после него
  клиенты — их первые пакеты должны застать открытыми порты ядра (как на телефоне: после `box.start()`). Проба не шлёт
  ничего никому, кроме самого демона: клиент сразу начинает рукопожатие QUIC в DNS-запросах под зоной, а его резолверы —
  порты ядра, которое ещё не запущено; кто слушал бы такой порт в этот момент (любая программа машины; работающее ядро,
  которое передало бы их узлу), получал бы при каждом подключении брошенное через 0,3 с рукопожатие с именем зоны.
  Поэтому каждый `--resolver` пробы (в любой форме, что читает клиент) заменён UDP-сокетом самого демона на `127.0.0.1`,
  который никто не читает и не отвечает и который закрывается после пробы; адреса резолверов (их делает сборка:
  `127.0.0.1` и порт) проверяет уже рабочий запуск. Вывод пробы попадает в журнал, только если клиент завершился сам
  (это и есть отказ, его строки нужны); у пробы, которую остановил демон, он — ответ на остановку («Handshake failed:
  local error 0xc», по строке на каждое подключение в матрице 1.69.3) и отбрасывается;
- клиент — в своей группе процессов с `PR_SET_PDEATHSIG` (SIGKILL): он не переживает ни остановку ядра (SIGTERM
  группе, через 2 с SIGKILL), ни гибель демона;
- привилегий клиент не требует и не получает. Если `nikod` не root, клиент работает от его пользователя. Если
  `nikod` — root (системная служба), клиент root не бывает: демон запускает его с uid того пользователя, для кого
  он работает (uid вызывающего из `SO_PEERCRED`; при восстановлении — владельца), с gid 65534 и без дополнительных
  групп (`SysProcAttr.Credential`). Под root-демоном клиент не запускается вовсе для строк самого root (uid 0),
  для вызывающего без числового uid (режим разработки) и для uid 65534 (в нём же приходит вызывающий из чужого
  user namespace): единственный оставшийся uid — nobody — общий с другими программами машины (openvpn, dnsmasq, NFS),
  а процессы одного uid читают окружение друг друга, то есть ключ. `Connect` там отвечает `FailedPrecondition` со
  словами, что делать: подключиться обычным пользователем. Так будет, пока у клиента нет своего системного
  пользователя (это пакетирование, позже). Всегда стоит `no_new_privs` (set-user-ID и file capabilities ничего не
  дают), очищены ambient- и inheritable-наборы capabilities нити, с которой клиент запускается: демон не-root с
  `AmbientCapabilities` в юните иначе передал бы их клиенту (`no_new_privs` их не снимает); bounding-набор без
  способа получить привилегии значения не имеет. Файл клиента должен быть доступен этому пользователю на запуск —
  иначе ошибка `Connect` это и говорит;
- клиенту не достаётся ни один открытый файл демона. Ядро работает внутри `nikod` и открывает файлы без
  `O_CLOEXEC` (sing-tun: `/dev/net/tun`), а дочерний процесс наследует всё, что не помечено: клиент держал бы TUN
  всей машины. Перед каждым запуском клиента (пробным, рабочим, повторным, при восстановлении) демон помечает все
  свои дескрипторы от 3 как close-on-exec (`close_range(3, ~0, CLOSE_RANGE_CLOEXEC)`; на ядрах до 5.11 — обход
  `/proc/self/fd`). Запуски клиента и старт ядра через `Connect` идут под одним замком, так что ядро не открывает
  TUN между пометкой и `fork`. Ядро, которое демон стартует сам (restore, reload, `DesktopService`), этим замком
  не охвачено; на этот случай после каждого запуска демон смотрит, нет ли у него непомеченного дескриптора,
  который под тем же номером и именем есть у клиента, и такого клиента сразу убивает и запускает заново (три раза
  подряд — ошибка). Остаток: в этом окне клиент успевает выполнить первые инструкции с унаследованным файлом;
- порт `127.0.0.1:P`, куда ядро отправляет звено, принадлежит только клиенту. Его видят все (аргументы клиента,
  `/proc/net/tcp`), и кто слушает на нём, тот получает всё, что ядро шлёт в туннель. Поэтому: (а) пока клиент не
  слушает, порт держит сам демон — от момента перед стартом ядра до `exec` клиента и в паузе перед повторным
  запуском (сокет слушает и ничего не принимает; соединение ядра ждёт и сбрасывается, когда порт отдан клиенту);
  (б) клиент считается поднятым, только когда на `127.0.0.1:P` (и на `0.0.0.0:P`, `[::]:P`) слушает ровно один
  сокет, он принадлежит процессу клиента (inode сокета есть среди `/proc/<pid>/fd`) и его uid — uid клиента;
  второй слушатель (`SO_REUSEPORT`), чужой процесс или чужой uid — клиент убивается; (в) если клиенты не поднялись
  после старта ядра, клиент завершился окончательно (коды 1 и 3), порт оказался чужим или занят в паузе — ядро
  останавливается (`StartedService.CloseService`, причина — в состоянии ядра и в журнале), а `Connect` отвечает
  ошибкой. Остаток: щель между тем, как демон отпустил порт, и `bind` клиента (один `exec`) — занявший порт в
  этот момент обнаруживается проверкой (б), ядро останавливается, но соединение, сделанное ядром в эту щель,
  ушло ему; и ядро, поднятое самим демоном при восстановлении, до запуска клиентов (до 1–2 с) порт не охраняет —
  чужой слушатель там тоже обнаруживается проверкой (б). Остановка идёт мимо жизненного цикла boxdd (у `Host` нет
  своей остановки): системный прокси владельца и флаг `WasRunning` остаются до следующего старта или остановки;
- вывод клиента идёт в журнал ядра с пометкой `[slipstream]` всю его жизнь. Аргументы сборки — как в приложении, с
  `--quiet`, который отправляет stdout клиента в `/dev/null`, а с ним и строки самого соединения: в подключённом
  состоянии в журнале не было ни одной строки клиента, и поздний отказ сессии был не виден (матрица 1.69.3). Поэтому
  `nikod` снимает `--quiet` и читает stdout и stderr раздельно: stderr — предупреждения и ошибки клиента, каждая строка
  уровнем warn, и последняя из них — слова клиента в ошибке его завершения; stdout — жизнь соединения (`Listening on …`,
  `Starting connection to …`, `Connection confirmed.`, `Connection closed.`, `Client exit, ret = …`) уровнем info, а
  строки отдельных потоков (`[<поток>:<сокет>] …`, `Accepted connection from …`, по несколько на каждое соединение через
  туннель) отбрасываются. Строки `nikod` о запуске («slipstream: trying/starting …», «the client runs: …») показывают
  аргументы и имена переменных окружения без значений; если среди аргументов всё же есть значения, что называют узел или его зону (`--domain`, `--pin`, `--alpn`, `--sni`; ALPN и SNI узел
  выбирает для сервиса случайно), — `<secret>`, как в rubench (`nikoconf.SlipstreamArgsForLog`); остальное (порты,
  резолверы — порты ядра на `127.0.0.1`, `--dnsauth`, `--clock-offset`) как есть. Те же значения вычищаются и из вывода
  клиента, вместе со значениями окружения (ключ): они вычищаются из потока до разбиения на строки, так что ни разрез
  длинной строки (куски по 4096 байт, без потерь), ни граница двух записей ключ не делят; начало ключа в оборванном
  выводе тоже скрывается. Текст приводится к показу по правилу `nikoctl` (`plain`): управляющие символы (C0, DEL, C1 — в
  том числе U+009B CSI), символы формата (bidi, нулевой ширины, BOM), разделители строк и абзацев и байты вне UTF-8
  заменяются на `?`, табуляция — на пробел. Завершившийся клиент запускается снова (1 с … 30 с), кроме кодов 1
  (аргументы) и 3 (ключ сервера не тот, что закреплён);
- ядро, которое демон поднимает сам (восстановление при старте, reload), получает клиентов последнего `Connect`:
  их запуски лежат рядом с конфигом владельца (`slipstream.json`: значения узла есть, ключа dnsauth нет) и берутся, только если запущен тот же
  конфиг. Какой конфиг запущен, демон узнаёт из файла `config.json`, а boxdd пишет его после старта ядра; поэтому
  файл сверяется ещё раз после запуска клиентов и затем каждую секунду, пока они работают: клиенты, взятые для
  конфига, который ядро не исполняет, останавливаются;
- URL-тест профиля со slipstream поднимает клиента рядом с ядром теста и останавливает вместе с ним.

Под Windows клиента нет (исходники под POSIX: pthreads, `poll`, сокеты BSD; сборки под Windows в форке нет) —
сборка конфига отклоняет профиль словами «slipstream is not supported here: its client is not built for Windows».
Собирает клиент `buildScript/lib/slipstream/linux.sh` (статически, Alpine и musl, из `COMMIT_SLIPSTREAM`); CI кладёт
его рядом с `nikod` в Linux-часть артефакта `desktop.yml` и проверяет профиль через `nikod` (задание `slipstream`).

## 3. `NikoService`: набросок API

Proto — в общем слое: `shared/proto/niko/v1/niko_service.proto`. Из него генерируются Go (`libcore/nikoservice`),
Dart (`lib/gen/niko` окна, arngory/niko-desktop) и позже Kotlin. Сгенерированное лежит в репозитории, CI проверяет
его скриптом `--check`: Go — `shared/tool/gen_proto_go.sh` здесь, Dart — `tool/gen_proto.sh` окна против коммита Niko,
который окно пинит.

```proto
syntax = "proto3";
package niko.v1;

service NikoService {
  // сведения и изменения
  rpc GetInfo(Empty) returns (Info);                           // версия Niko, схема хранилища
  rpc Watch(WatchRequest) returns (stream Change);             // что изменилось, ход задач

  // профили и группы (BG-02, D-MAIN-07, -10, D-SUB-01, D-PROFILE-01, -05, -08, D-GROUP-01)
  rpc ListGroups(Empty) returns (GroupList);
  rpc ListProfiles(ListProfilesRequest) returns (ProfileList); // строки списка, без бинов
  rpc GetProfile(ProfileId) returns (Profile);                 // с бином
  rpc SaveProfile(Profile) returns (Profile);                  // ручная форма, правка
  rpc DeleteProfiles(ProfileIds) returns (Empty);
  rpc MoveProfiles(MoveRequest) returns (Empty);               // порядок, другая группа
  rpc SaveGroup(Group) returns (Group);                        // своя группа, настройки подписки (D-SUB-08)
  rpc DeleteGroup(GroupId) returns (Empty);                    // D-SUB-04
  rpc ShareProfile(ProfileId) returns (ShareLink);             // ссылка и sn:// (D-PROFILE-07)

  // импорт (D-ADD-03…10)
  rpc Recognize(ImportInput) returns (ImportPreview);          // без записи: что это, что добавится и что заменит
  rpc Import(ImportRequest) returns (stream TaskProgress);     // с записью; приглашение — с PIN

  // обновление (D-SUB-03, -07, D-NODE-02)
  rpc Refresh(RefreshRequest) returns (stream TaskProgress);   // группа, узел или всё

  // узлы raycontrol, статическая часть (D-NODE-01…07, D-MAIN-13)
  rpc ListNodes(Empty) returns (NodeList);
  rpc DeleteNode(NodeId) returns (Empty);

  // подключение (BG-01, D-MAIN-04, -11)
  rpc Select(ProfileId) returns (Empty);        // ядро идёт: SelectOutbound в группе или перезапуск
  rpc Connect(ConnectRequest) returns (Empty);  // собрать конфиг и запустить ядро, как DesktopService.StartService
  rpc BuildConfig(BuildRequest) returns (BuiltConfig);         // D-PROFILE-02, экспорт; секреты скрыты
  rpc TestProfiles(TestRequest) returns (stream ProfileTest);  // D-MAIN-08, -12

  // правила и наборы (D-RULES-01, -03, -05, D-SET-08, BG-09)
  rpc ListRules(Empty) returns (RuleList);
  rpc SaveRule(Rule) returns (Rule);
  rpc DeleteRule(RuleId) returns (Empty);
  rpc MoveRule(MoveRequest) returns (Empty);
  rpc ApplyPreset(PresetRequest) returns (RuleList);
  rpc ListRuleSets(Empty) returns (RuleSetList);               // версия, дата, источник, интервал
  rpc UpdateRuleSets(RuleSetRequest) returns (stream TaskProgress);

  // настройки, резервная копия (D-SET-05, -15, -16, -18, -19, -32)
  rpc GetSettings(Empty) returns (Settings);
  rpc UpdateSettings(SettingsUpdate) returns (Settings);       // только поля из маски
  rpc ExportBackup(BackupRequest) returns (Backup);            // байты; файл сохраняет окно
  rpc ImportBackup(BackupImport) returns (ImportPreview);      // dry_run или запись

  // готовый Go за работающим ядром
  rpc ExitAddress(ExitAddressRequest) returns (ExitAddress);   // D-MAIN-03, -14
  rpc RouteTest(RouteTestRequest) returns (RouteTestResult);   // D-CHECK-03…06
}

message Change {
  uint64 revision = 1;
  bool reset = 2;              // первая посылка и после пропуска: перечитать всё показанное
  Kind kind = 3;               // PROFILES, GROUPS, NODES, RULES, RULE_SETS, SETTINGS, TESTS, SELECTED, TASK
  repeated int64 ids = 4;      // что изменилось; пусто — вся категория
  TaskProgress task = 5;       // при kind = TASK
}

message TaskProgress {
  string task_id = 1;
  string line = 2;             // строка для пользователя, на языке SetLocale
  bool done = 3;
  int32 code = 4;              // код gRPC итога
  string error = 5;
  PinNeeded pin = 6;           // приглашению нужен PIN: сколько попыток, был ли прошлый неверным
}

message Profile {
  int64 id = 1;
  int64 group_id = 2;
  int64 order = 3;
  string type = 4;             // как TypeMap: naive, hysteria, vmess…
  string name = 5;
  string address = 6;
  string bean_json = 7;        // полный бин: JSON с именами полей Kotlin, те же, что в golden-фикстурах
  int32 ping_ms = 8;
  string node_id = 9;          // профиль узла: правит узел, не пользователь
}

message ImportInput {
  string text = 1;             // вставка, буфер, текст QR
  bytes file = 2;              // импорт из файла (D-ADD-09): содержимое, не путь
  string file_name = 3;
}
```

**Унарные и потоковые вызовы.**

- Потоки только от сервера; двунаправленных нет. В Dart пакета `grpc` они есть, но на этапе 2d отмена потока уже
  роняла всё соединение (ошибка `http2`, `desktop/README.md:37-42`), поэтому потоков меньше и они долгие.
- Долгое (импорт, регистрация, обновление, проверка) — задача демона. Поток показывает её ход, но отмена потока
  задачу не отменяет: на Android ответ регистрации тоже может потеряться (`rayapi.ErrAnswerLost`), и задача должна
  дойти до конца без окна. Итог задачи приходит ещё и в `Watch`, так что окно, открытое заново, его увидит.
- PIN без двунаправленного потока: `Import` кончается итогом с `pin`, окно спрашивает PIN и зовёт `Import` снова,
  как цикл в `RayImport.import` (`raycontrol/RayImport.kt:61-86`).

**Как окно узнаёт об изменениях.** Один поток `Watch` на связь с демоном. События говорят только «что изменилось»
(категория и id), данные окно перечитывает унарными вызовами. Номер `revision` растёт в памяти демона; после
перезапуска демона или пропуска первая посылка идёт с `reset`, и окно перечитывает всё, что показывает. Так
изменения от фоновой работы (обновление подписки по времени, правка из другого окна) доходят без отдельных
подписок. Состояние ядра окно, как и сейчас, берёт из `SubscribeServiceStatus`.

**Бин как JSON, а не типизированные сообщения.** Семнадцать типов бинов (`database/ProxyEntity.kt:57-73`) с
полями Niko — это сотни полей proto, которые меняются почти каждую неделю. Одно описание — структуры Go с именами
полей Kotlin — служит и хранилищу, и golden-фикстурам, и форме. Для строки списка поля типизированы. Типизировать
бины целиком можно позже, когда форма устоится.

**Доступ.** Данные — того пользователя Windows, кто вызвал (каталог по SID). `Connect` проверяет владельца так же,
как `StartService`. Ошибки — кодами gRPC: `InvalidArgument` (ссылка не разобрана), `FailedPrecondition` (ядро не
запущено для `RouteTest`, `ExitAddress`), `PermissionDenied` (служба чужая). Текст — на языке из `SetLocale`, через
те же перехватчики `daemon.UnaryLocaleInterceptor`.

**Правило службы с правами SYSTEM.** Окно передаёт содержимое, никогда не путь: служба не читает файл по просьбе
пользователя, который сам его прочесть не может. Подписки — только `http` и `https`, с пределом размера; YAML — с
пределом псевдонимов и вложенности, как `ClashYamlConstructor` на Android (`group/RawUpdater.kt:914`).

**Как сделано в срезе 4 (2026-11-21).** Вызовы хранилища, `Watch`, `Recognize` и `Import` — в
`shared/proto/niko/v1/niko_service.proto`, `API = 2`. Где набросок не договаривал, решено так:

- `Watch(WatchRequest)`: запрос пуст, первая посылка — всегда `reset` с номером «сейчас», продолжить с номера окна
  нельзя. `revision` своя у каждого пользователя (одно хранилище — одна лента), в памяти демона, с 0 после его
  запуска. Кто отстал больше чем на 256 изменений, получает вместо них `reset`. Виды — все из наброска
  (`Change.Kind`); пока приходят `PROFILES`, `GROUPS` и `TASK`. Поток кончается вместе с демоном (`UNAVAILABLE`).
- `TaskProgress`: поле 6 (`pin`) оставлено узлам (срез 11); добавлено `ids` (7) — что задача добавила, чтобы окно
  сразу знало новые профили. Итог (`done`) — последняя посылка потока, и он же ещё раз в `Watch` как `TASK`. Ошибка
  задачи — в `code` и `error` итога, а поток кончается без ошибки; ошибка до задачи (вход больше 4 МиБ, нет
  хранилища) — статусом потока.
- `Import` для ссылок короткий, но идёт задачей, как пойдут подписки и приглашения: поток ждёт итога, отмена потока
  задачу не отменяет. Найденная ссылка подписки (`clash://install-config?`, `sn://subscription?`, http(s), который не
  прокси) делает подпиской весь ввод, как `SubscriptionFoundException` на Android: итог `UNIMPLEMENTED`, ничего не
  записано, а `Recognize` отвечает `SUBSCRIPTION` с этой ссылкой. Разбор — `nikofmt.ParseText`, это `parseProxies`:
  ссылки по словам и по строкам, берётся чтение, давшее больше профилей. Параметры разбора — значения Android по
  умолчанию: это резолверы DNS-туннелей, настройка узлов raycontrol (срез 11). За один импорт — не больше 10 000 профилей; больше
  отклоняет уже `Recognize` (`INVALID_ARGUMENT`).
- Пределы на пользователя (аудит 1.69.2, L-M4; демон один на всех пользователей компьютера, а задача живёт дольше
  своего потока и держит ввод или ответ подписки до 16 МиБ). Одна задача `Import` и одна `Refresh` на пользователя за
  раз (у каждого вида свой слот: `Refresh` по сотням молчащих провайдеров идёт часами, и приглашению нельзя отвечать
  отказом всё это время; вместе — не больше двух задач с 16 МиБ): вторая того же вида, пока первая идёт (и после
  отмены её потока), получает `ABORTED` «an import runs already» / «an update runs already» статусом потока — до задачи, ничего не записано и никуда не спрошено. Обновления по таймеру — задачи самого
  демона, в счёт не идут; от них группу по-прежнему бережёт «одно обновление группы за раз». Потолки хранилища
  (`nikostore`: `MaxProfiles` 20 000, `MaxGroups` 500, `MaxBytes` — `store.json` до 64 МиБ; правил, как и раньше,
  4096): изменение, которое вырастило бы хранилище выше потолка, отклоняется целиком — `RESOURCE_EXHAUSTED` «the
  store is full: over 20000 profiles» (`…groups`, `…64 MiB`), каким бы путём оно ни шло (импорт, сохранение профиля
  или группы, обновление подписки или узла). Что хранилище не растит (удаление, правка), проходит всегда, так что
  хранилище выше потолка открывается и чистится.
- `ImportInput.file` читается как текст UTF-8 (как `readText`), если `text` пуст; JSON, YAML и `.zip` придут с
  подписками и копиями.
- `ImportPreview`: `kind` (`NOTHING`, `PROFILES`, `SUBSCRIPTION`), профили строками без id и ссылка подписки. Что
  импорт заменит — с подписками и копиями.
- `Profile`: `name` и `address` — `displayName` и `displayAddress` бина, только для чтения; `ListProfiles` отдаёт те
  же `Profile` с пустым `bean_json`. `SaveProfile` с `id` меняет бин того же типа на его месте (группа и порядок — через
  `MoveProfiles`). Бин читается строго (`nikofmt.DecodeBean`: лишнее поле или значение другого типа —
  `INVALID_ARGUMENT`) и получает значения по умолчанию. `node_id` пришёл со срезом 11, результат проверки (`test`) — со
  срезом 12.
- `MoveRequest`: `ids` по порядку, `group_id` — куда, `before` — перед каким профилем той группы (0 — в конец); группа
  нумеруется заново с 1, как в `GroupManager.rearrange`. Группы подписок — только с подписками: `SaveGroup` с
  `SUBSCRIPTION` — `UNIMPLEMENTED`, переносить и импортировать в них нельзя.
- `Group.ungrouped` — группа по умолчанию (`ProxyGroup.ungrouped`): создаётся с хранилищем и не удаляется;
  `Group.profiles` — сколько в группе профилей.
- `Empty` — своё сообщение, без `google/protobuf/empty.proto`.

**Как сделано в срезе 9 (2026-11-22).** Подписки, `API = 9`:

- `Group.subscription` — подписка группы: настройки пользователя (адрес, дедупликация, принудительное разрешение,
  только при подключении, User-Agent, автообновление и интервал) и то, что сказали обновления (время последнего,
  трафик и срок из `subscription-userinfo`, объявление), `updating` — обновление идёт сейчас. `SaveGroup` с
  `SUBSCRIPTION` создаёт группу подписки (имя по умолчанию — «Subscription #…» приложения, первое обновление меняет его
  на имя провайдера) или меняет имя и настройки; что записали обновления, остаётся; новый адрес забывает запасной
  адрес и хост `x-hwid` старого. Сохранение не обновляет.
- `Refresh(group_id)` — задача, как `Import`: шаги и итог, итог ещё и в `Watch` (`TASK`), а группа — `GROUPS` в начале
  и в конце; `group_id` 0 — все подписки по очереди. Коды итога: `NOT_FOUND`, `FAILED_PRECONDITION` (не подписка; адрес
  запечатан на другой машине), `ABORTED` (группа уже обновляется по таймеру: одно обновление группы за раз, как
  `GroupUpdater.updating`; второй `Refresh` того же пользователя — `ABORTED` статусом потока, см. «Пределы на
  пользователя»), `UNAVAILABLE` (провайдер не ответил), `INVALID_ARGUMENT` (в ответе нет профилей, в нём
  чужая ссылка подписки), `PERMISSION_DENIED` (панель отказала устройству). `TaskProgress.group_id` — группа задачи.
  Не-владельцу службы ещё `PERMISSION_DENIED` (адрес не снаружи) и `FAILED_PRECONDITION` (работает ядро владельца):
  «Запросы демона за другого пользователя» ниже.
- `Import` ссылки подписки (http(s); `clash://install-config`, `sing-box://`, `hiddify://`, `v2rayng://` — как
  `parseSubscriptionDeepLink`) создаёт группу и обновляет её, как `MainActivity.importSubscription`; не обновилась —
  группа остаётся. `Recognize` отвечает `SUBSCRIPTION` и для ссылки другого клиента целиком. Приглашение и пакет
  устройства raycontrol (`rcinv1`, `RCINV2`, `RCINV3`, `rcdev1`) — `ImportPreview.NODE`, импорт — `UNIMPLEMENTED` до
  среза 11; группа целиком в `sn://subscription?<Kryo>` — тоже `UNIMPLEMENTED`.
- Обновление по времени — служба раз в минуту смотрит подписки открытых хранилищ (хранилища на диске открываются при
  старте службы, обновление идёт без окна): автообновление включено и с последнего обновления (или неудачной
  попытки) прошёл интервал, не меньше 15 минут (наименьший период WorkManager); «только при подключении» — только пока
  ядро запущено.
- Запросы службы идут напрямую, с User-Agent приложения (`NekoBox/Android/<версия> (Niko; Prefer ClashMeta Format)`,
  по нему провайдеры отдают формат ClashMeta), пределами `libcore` (16 МиБ, 120 с, 30 с без байта, только ответ 200)
  и проверкой сертификата. Обход TUN для них — `Control` среза 11.

**Как сделано в срезе 10 (2026-11-23).** Правила и наборы правил, `API = 10`:

- `ListRules`, `SaveRule`, `DeleteRules`, `MoveRules` — правила хранилища (`RuleEntity` под именами приложения),
  `RULES` в `Watch`. `SaveRule` с `id` 0 добавляет в конец (порядок — наибольший и один, как `createRule`), с `id`
  меняет поля на месте; порядок меняет только `MoveRules` (нумерует заново с 1), приложения телефона (`packages`)
  окно не задаёт — у правила остаются свои, наружу только их число. Проверка — как редактор приложения: выход —
  прокси, обход, блок или профиль хранилища (или тот, что был, если профиль удалён: сборка о нём предупредит), сеть
  `tcp`/`udp`/пусто, свой JSON — объект, списки до 1 МиБ, UTF-8; иначе `INVALID_ARGUMENT`.
- `ApplyPreset(RUSSIA)` — `RoutePresets.addRussia`: два правила пресета заменяют прежние правила пресета (своё правило
  пользователя с одним из списков runetfreedom остаётся) и встают в конец; имена — на языке окна, по умолчанию
  английские имена приложения. Ответ — правила и их наборы; скачивает их окно вызовом `UpdateRuleSets`.
- `ListRuleSets` — наборы, которые называют правила (`srs:` и удалённые `rule-set:` по https — их теперь тоже
  качает служба, а не ядро; `rule-set:` по http ядро по-прежнему качает само, в списке его нет): включено ли правило,
  скачан ли файл, размер, время, что в нём (домены, адреса: `kinds` 1, 2 или 3 — что проверка говорит о
  DNS-правилах, окну не отдаётся), последняя ошибка с запуска демона, идёт ли загрузка, ждёт ли новая версия
  следующего подключения (`pending`; остальные поля — о файле в работе), ждёт ли подключения сам набор (`waiting`:
  набор включённого правила не скачан, а ядра этого пользователя нет — ниже); `RULE_SETS` в `Watch`.
- `UpdateRuleSets` — задача, как `Refresh`: названные (только те, что есть в правилах: служба не ходит по адресу,
  которого нет в хранилище) или наборы включённых правил; каждый, если его нет или он старше интервала без 10 минут,
  или любой с `force`. Одно обновление за раз на пользователя (`ABORTED`). Загрузка — `libcore/ruleset`, как
  `RuleSetFiles.download`: только https (и переадресация только на https), ответ 200, 32 МиБ (объявленный больший
  размер — отказ до первого байта), 120 с всего и 30 с без байта, начало файла по формату, затем `CheckRuleSet`; файл
  заменяется переименованием только после проверки, `.kinds` пишется после файла. Коды итога: `UNAVAILABLE` (сервер не
  ответил или ответил не 200), `INVALID_ARGUMENT` (не https, не набор, ядро его не читает). Ни ошибка, ни строка хода
  не называют адрес набора с запросом (в нём может быть токен).
  **Маршрут загрузки** (срез 11, arngory/niko#279; `libcore/coreroute`, у службы — `nikoservice/coreroute.go`): только
  через запущенное ядро самого пользователя, как у приложения — через ядро его службы (`Libcore.throughCore`).
  Соединение отдаётся маршрутизатору ядра, как его отдаёт входящий
  (`RouteConnectionEx`; ответ — `HandshakeSuccess`/`HandshakeFailure`, как ответ SOCKS), и правила маршрута решают
  хост списка, как решают соединение приложения: хост правила «напрямую» — напрямую, отклонённый — отказ, любой
  другой — через прокси (`route.final`), в режиме прокси и в режиме VPN одинаково. Не исходящий по умолчанию ядра
  (`boxapi.DialContext`): это `final` для любого хоста, мимо правил. Не локальный порт: в режиме VPN он открыт, только
  если его настроил пользователь (иначе его может слушать другая программа). Не обычный dial: пока VPN не поднят (или
  уже опущен), он идёт мимо ядра; ядро не запущено — запрос не идёт. Так же и приложение (раньше оно шло через локальный
  порт в режиме прокси и через TUN в режиме VPN, а пока служба подключалась — мимо). У приложения с «Локальной сетью
  напрямую» в режиме VPN маршруты VPN не берут локальную сеть, и соединение приложения с адресом в ней идёт мимо ядра;
  список с таким адресом (`https://192.168.…`) идёт напрямую правилом сборки выше правил пользователя (`{"inbound":
  ["rule-sets-in"], "ip_is_private": true, "outbound": "bypass"}`, Kotlin и `nikoconf`), а не в `final`, прокси,
  которому локальная сеть не видна. По адресу: список, названный именем, решают правила, как прочие. Входящий соединения
  — `nikoconf.RuleSetsInbound` («rule-sets-in»): такого входящего в конфиге нет, правила по входящим (sniff `tun-in` и
  `mixed-in`) и по программе его не берут. Где
  через Niko идут только выбранные программы (`final` — `bypass`), сборка ставит последним правилом
  `{"inbound": ["rule-sets-in"], "outbound": <прокси>}`: хост списка, которого не взяло ни одно правило, идёт через
  прокси, а не с адреса компьютера (иначе пресет «Россия» в этом режиме скачивал бы списки заблокированного напрямую).
  Так же — списки, которые ядро качает само (удалённый `rule-set:`, ещё не скачанный службой, и `rule-set:` по
  http): у них в этом режиме `http_client` с `detour` на прокси (`nikoconf.remoteRuleSet`), иначе ядро качало бы их
  исходящим по умолчанию, то есть `final` — с адреса компьютера.
  Хост — по имени, его разрешает выбранный правилами исходящий. Ядро
  держится (`Instance.Hold`), пока устанавливается каждое соединение, переадресации тоже, и владелец проверяется при
  удержании; соединение закрывается с остановкой ядра. У приложения так же держится `BoxInstance` (`hold` в libcore):
  `Close` сначала отменяет контекст ядра, затем ждёт, пока соединение, которое отдаётся маршрутизатору, это увидит, и
  только потом закрывает ядро. С адреса компьютера мимо ядра — никогда: провайдер увидел бы хост списка и SNI (список
  заблокированного на хосте списков — то, что пользователь пресета «Россия» прячет). Ядра нет —
  `UpdateRuleSets` отвечает `FAILED_PRECONDITION` «rule-sets are downloaded through the connection: they wait until
  you connect» до любого запроса, а наборы ждут подключения (`waiting`). Ядро другого пользователя — тоже
  `FAILED_PRECONDITION` («…your rule-sets are downloaded once you connect»): списки пользователя не идут через ядро
  владельца, по его правилам и его прокси. Ядро остановилось во время обновления — набор, на котором оно было, и
  остальные ждут подключения (не ошибка; итог — `FAILED_PRECONDITION`, «N wait for a connection»), отметка раунда с
  них снята: после следующего `Connect` они скачиваются сразу, а не через 15 минут.
  В `.kinds` — число, биты проверки (`libcore/ruleset.Check`): 1 — домены, 2 — адреса, 4 (`NotForDNS`) — набор нельзя
  класть в DNS-правило: в нём есть правило с подсетями без единого домена (DNS ядра берёт такое правило для каждого
  запрошенного имени) или правило по `query_type` (с ним в наборе DNS-правила ядро не стартует); 8 (`DNSChecked`) —
  метка проверки, которая это различает. `.kinds` без метки писала прошлая версия, о раскладке набора он не говорит:
  при первой сборке, которой можно читать файл, набор проверяется заново и `.kinds` перезаписывается; где файл не
  читается (экспорт), набор с доменами и адресами в DNS-правило не идёт. `.kinds` старше своего файла — не о нём.
  Новая версия, которую DNS-правило взять не может, не заменяет файл, который может: работающий конфиг мог положить
  набор в DNS-правило, ядро перечитывает изменённый файл, а DNS-правила остаются как собраны (в legacy-режиме DNS,
  в котором правила сборки, ядро набор заново не смотрит) — и каждое имя ушло бы серверу этого правила, у правила
  «напрямую» прямому резолверу. Она ждёт рядом: `<файл>.pending` и его `.kinds`. Сборка берёт набор по её `.kinds`
  (вне DNS-правила, путь — прежний файл), и после запуска ядра этой сборки (`Connect`, `ruleset.Taken.Promote`) она
  встаёт на место файла — там, где сборка не могла положить набор в DNS-правило. Пригодная→непригодная — только
  так; непригодная→любая и пригодная→пригодная заменяют файл сразу и убирают ждущую версию. Свежесть для обновления
  — по самой новой из двух; `RemoveUnused` ждущую версию набора из правил не трогает. Приложение — так же
  (`RuleSetFiles.keep`, `promote`): там служба перезапускается один раз, если набор с ждущей версией в DNS-правилах
  работающего конфига (`dnsInConfig` — `srs:` и `rule-set:`), и ставит версию на место, если нет; сравнивает по
  файлу: у `srs:X` и `rule-set:X` он один, и версия, которую ждёт `srs:X` в DNS-правиле, не встаёт на место по
  `rule-set:X`. Служба компьютера — по `Kinds` сборки (`ruleset.Taken`): оба элемента читают один файл и его ждущую
  версию.
- `Connect` собирает с правилами, их профилями и скачанными наборами, затем в фоне скачивает (через только что
  запущенное ядро) недостающие и устаревшие наборы включённых правил; пока ядро работает, служба раз в минуту делает
  то же по интервалу (`ruleSetUpdateHours`) для наборов владельца ядра, неудачный набор — снова через 15 минут. Ядро
  берёт набор, которого не было при запуске, при следующем подключении: перезапуска, как у приложения, нет; так же —
  версию, которая ждёт (`pending`, выше).
- Настройки компьютера (`Settings`): `enable_dns_routing`, `rule_set_update_hours` (1…720), `dpi_direct`,
  `dpi_direct_preset`, `dpi_direct_custom` (строка ByeDPI, которую читает сборка) — без них «Обход DPI» у правил на
  компьютере ничего не делал бы.

**Как сделано в срезе 11 (2026-11-23).** Узлы raycontrol, статическая часть, `API = 11`:

- Разбор — `libcore/nikoray`, как `raycontrol/Rcdev1.kt`, `RayNames.kt`, `RaySubscription.parse` и `RayRows.kt`:
  `rcinv1`, `RCINV2`, `RCINV3` (`ParseInvite`), `rcdev1` (`ParseDevice`, с переносом строк терминала), узел (`Node`,
  JSON — имена `RayNode.toJson`), строки подписки (`Parse`: только схемы спецификации, без своего JSON и
  небезопасного TLS; DoH — удалённый DNS, его пины; имя и заметка с правилами приложения), `NextRefresh`. Ошибки —
  словами приложения и без ключей пакета. JSON узла читается строго (`encoding/json`): что принял бы мягкий разбор
  Gson (комментарии, имена без кавычек), здесь отклоняется.
- `Recognize` приглашения или пакета — `NODE` с `NodePreview`: хост, имя узла, нужен ли PIN, срок, заменит ли узел,
  который уже есть (и его прежний хост, если новый другой: узел переехал или ссылка чужая), как
  `RayImport.replaceQuestion`; что не читается — `INVALID_ARGUMENT`.
- `Import` приглашения — регистрация, как `RayApi.register`: срок по своим часам; PIN — в `ImportRequest.pin`
  (6 цифр, иначе `INVALID_ARGUMENT`); приглашение с PIN без него и неверный PIN дают итог с `pin` (`PinNeeded`: хост,
  остаток попыток, -1 — пока неизвестен, был ли неверным) и кодом `FAILED_PRECONDITION`, окно спрашивает и зовёт
  `Import` снова; `left` 0 — `PERMISSION_DENIED` («приглашение отозвано»). Клиентский ключ создаётся до первой попытки
  и хранится запечатанным по приглашению 30 минут от последней попытки (`pendingIdentity`), так что повтор после
  потерянного ответа получает то же устройство; забывается в той же записи, что сохраняет узел, и когда приглашение
  израсходовано зря (роль бота, пакет другого узла). Коды: `NOT_FOUND` (узел отказал: использовано, истекло,
  отозвано, часы), `FAILED_PRECONDITION` (приглашение интеграции, пакет бота или без подписки), `UNAVAILABLE`
  (не ответил, ответ потерян). `Import` пакета `rcdev1` хранит узел как есть. После — первая загрузка подписки;
  итог называет узел (`node_id`) и его группу.
- Подписка — `raysub.Fetch` (стук SPA, TLS с X25519MLKEM768 и пином, обе подписи), по имени узла с его адресами в
  запасе (names-v1). Строки — в группу узла (`ApplyNodeRows`); исчерпанный трафик и отказ по версии меняют только
  карточку. Следующая загрузка — к ротации или к трём четвертям срока, со сдвигом до 15 минут; неудача — через
  15 минут, удваиваясь до 6 часов, если узел не ответил или его ответ оборвался, иначе через 6 часов; отказ узла
  (404, чужая подпись) останавливает расписание. Ответ оборвался (`raysub.ErrBroken`) — соединение прошло TLS с
  пином и сломалось после: узел на месте и порт открыт, поэтому другой носитель стука и SPA v2 вслед за v3 не
  пробуются, только следующий адрес узла. Занятый узел (429 с `Retry-After`, raycontrol v0.37.3: узел выдерживает
  темп запросов `/sub/v1` на устройство) — не неудача: `RESOURCE_EXHAUSTED` с названным ожиданием, другой носитель
  и адрес не пробуются, счёт неудач подряд не меняется. Следующая загрузка — через время узла, из которого берётся
  не больше 15 минут (его темп называет 1…30 с), или через минуту, удваиваемую за каждый «занят» подряд до часа
  (60 с, 2, 4, 8, 16, 32, 60 минут), — что больше; сверху до половины, никогда не раньше. Счёт «занят» подряд
  служба держит в памяти (не в записи узла: схема хранилища прежняя; после перезапуска лестница начинается с
  минуты), его обнуляет любой другой исход загрузки. `Refresh` с `node_id` (или с группой узла) — вручную,
  задачей; служба раз в минуту обновляет узлы, у которых срок настал. Одно обновление узла за раз (`ABORTED`).
- `ListNodes` — то, что показывает карточка (`Node`: имя, заметка, группа и число профилей, имя узла, подписка,
  когда обновлено, до когда действует и следующее обновление, отказ, неудачи подряд и последняя ошибка, трафик,
  минимальная версия, расхождение часов, идёт ли обновление, запечатан ли на другой машине), ключей нет ни в одном
  вызове. `DeleteNode` удаляет узел, его группу с профилями и ключ из ядра. `Group.node_id` и `Profile.node_id`
  называют узел; группа узла не принимает профилей извне (импорт, перенос) и не удаляется сама — только с узлом.
- Сборка — `nikoconf` со статической частью `ConfigRay` (`nikoconf/ray.go`): строка узла (по хосту или имени узла,
  или по ключу строки) получает стук SPA v2 с ключом устройства по ссылке, TLS только с X25519MLKEM768 (uTLS —
  Chrome, REALITY — `key_share: hybrid`), запасное соединение REALITY, keepalive Hysteria2, вращающийся UDP-порт
  службы, DoH узла удалённым DNS, пир Yggdrasil по адресу узла, dnsauth DNS-туннеля; SNI прелюдии, который узел сам
  обслуживает, отбрасывается. Чего нет в данных сети (скорости Brutal, публичные пиры, резолверы и зоны
  DNS-туннелей, LAN) — как у приложения без данных; ретрансляторы не перенесены. `Connect` берёт узлы хранилища;
  ключи их устройств в ядре стоят по ссылкам (`knock.SetDeviceKey`) — только владельца демона (см. «ключи стука в
  ядре» в разделе 3), ключи удалённых узлов убираются.
- Обход TUN: пока ядро работает, запросы службы к узлу (регистрация, подписка) идут с `Control` сетевого менеджера
  ядра (`AutoDetectInterfaceFunc`: привязка к интерфейсу, как у `auto_detect_interface`), имя узла ищется прямым DNS
  ядра (`dns-direct`, DNS системы мимо TUN), а не FakeIP. Стук профилей — исходящий ядра, его обходит само ядро. Без
  ядра — обычный маршрут и резолвер системы. Обход — только владельцу службы; запросы другого пользователя — «Запросы
  демона за другого пользователя» ниже.
- Заголовок `X-Raycontrol-Client` — `niko/<версия> (<система>; <архитектура>)`; у сборки без версии (`dev`) его нет.

**Как сделано в срезе 12 (2026-12-01).** Проверка профилей без подключения, `API = 12`:

- `TestProfiles(TestRequest) returns (stream TaskProgress)`: режим `TCP_PING` или `URL_TEST`, группа (0 без `ids` —
  все) или список `ids` (каких нет — пропускаются). Каждый результат — шаг задачи (`TaskProgress.test`: `ProfileTest`
  с id, статусом, мс и причиной ошибки), итог — `done` с проверенными `ids`; время вышло — итог с
  `DEADLINE_EXCEEDED`. Пределы как у приложения (`ConfigsTest.kt`, `UrlTest.kt`): 5 профилей сразу, пинг 3 с (имя
  сервера — до 5 с), URL-тест 5 с на оба запроса, вся проверка — 10 минут; одна проверка пользователя за раз
  (`ABORTED`). В отличие от `Import`, проверка кончается с потоком, как у приложения с закрытием листа: что успели —
  сохраняется, результата прерванного профиля нет.
- TCP-пинг — `tcpPing` приложения: имя сервера бина ищется, берётся первый адрес (IPv4, если он есть), время
  соединения с ним; ядра нет. Мимо TUN, пока ядро работает (тот же `Control` и прямой DNS ядра, что у запросов службы
  к узлу, срез 11), — только у владельца ядра. Пинг другого пользователя (arngory/niko#204, затем follow-up):
  пока ядро владельца может держать TUN — отказ
  `FAILED_PRECONDITION` («the service's VPN is another user's: ping after it stops»), ничего не сохраняется: сокет
  демона ушёл бы в TUN владельца, и мерился бы путь через прокси владельца (мёртвый сервер — «refused») или ответ
  стека TUN (все — за 0–1 мс). Ядро запустилось посреди проверки — остальные профили `UNTESTED`. От проверки ядра
  перед поиском имени до конца соединения ядро не должно ни запуститься, ни остановиться: под TUN поиск дал бы
  FakeIP, а SYN ответил бы стек TUN за 0–1 мс. Это даёт форк: `StartedService.CoreState` — статус, `live` (экземпляр
  ядра задан, с момента до его старта, или ещё закрывается: снимается после возврата `Close` — после `STOPPING`,
  неудачного или прерванного старта, старого ядра перезагрузки) и поколение, которое растёт при каждой смене статуса
  или `live`. Не `live` и то же поколение до поиска и после соединения — значит, между ними ядра не было; иначе
  профиль `UNTESTED` с той же причиной, не сохраняется. Ни `RunningInstance`, ни статус для этого не годятся:
  `RunningInstance` даёт ядро только в `STARTED`, а TUN поднят уже в `STARTING` (`PostStart` внутри
  `instance.Start`) и ещё в `STOPPING` (до `Close`); `FATAL` же держится и без ядра — после ошибки `newInstance`,
  после закрытия ядра, чей старт не удался, после ошибки системного прокси (`SetError` после `CloseService`), и снять
  его нечем, так что по статусу чужой пинг после неудачного старта владельца отклонялся бы всегда. По тому же `live`
  URL-тест владельца решает, занят ли ключ Yggdrasil. Адреса — белым списком (`pingable`): только глобальный unicast,
  без частных (RFC 1918, ULA `fc00::/7`), CGNAT `100.64.0.0/10`, link-local, loopback, multicast, `0.0.0.0/8`,
  `240.0.0.0/4` (и broadcast), `192.0.0.0/24`, `198.18.0.0/15` (FakeIP); IPv4 внутри IPv6 — IPv4-mapped, NAT64
  `64:ff9b::/96`, 6to4 `2002::/16` — проверяется тем же правилом; local-use NAT64 `64:ff9b:1::/48` запрещён целиком
  (длина префикса сети в нём любая из RFC 6052, где лежит IPv4 — не узнать, а внешнему серверу он не нужен), как и
  Teredo `2001::/32`, IPv4-совместимые `::/96` и site-local `fec0::/10`. У имени
  проверяются все его адреса и ещё раз набираемый; иначе профиль получает `UNTESTED` «not tested for another user
  than the service's owner: a local address», сказано, но не сохранено.
  Частота — 120 профилей в минуту на пользователя (`nonOwnerPings`). Кто владеет ядром, спрашивается перед каждым
  профилем, а не раз на проверку: если посреди проверки (до 10 минут) подключился другой пользователь, бывший
  владелец дальше идёт путём не-владельца — без обхода TUN, только белый список, с пределом частоты, а при
  работающем ядре нового владельца — `UNTESTED`. **Принятый риск:** сокет демона (root, SYSTEM) для сетевой
  политики не равен сокету пользователя — правило по uid (`iptables -m owner`) или по учётной записи в брандмауэре
  Windows к нему не применяется. Поэтому другой пользователь может узнать, принимает ли TCP-соединения порт
  глобального адреса, куда ему самому ходить запрещено (до 120 портов в минуту), — но не адреса этого компьютера и
  его сетей. Профили
  без TCP-сервера (Hysteria, TUIC, WireGuard, свой конфиг — `canTCPing` false) пропускаются. Причины: `timeout`,
  `refused`, `unreachable`, `domain not found` — «недоступен»; другое — «ошибка» словами ошибки.
- URL-тест — `TestInstance` приложения: конфиг профиля для теста (`nikoconf`, `ForTest`, с группой, переходами и
  узлами, ключи стука — как в `Connect`), отдельное ядро в контексте демона (его протоколы, платформа, политика
  безопасности), запрос к адресу проверки настроек (`http://cp.cloudflare.com/`), замер — `latency.URL`, тот же, что
  у `Libcore.urlTest` (его тело вынесено из корня `libcore`). Профиль с плагином — «недоступен», как
  `PluginNotFoundException`.
- **URL-тест — только владелец службы.** Ядро теста работает в демоне с правами root или SYSTEM, а конфиг — профиля:
  свой конфиг (`ConfigBean` типа 0) берётся как есть, свой JSON профиля накладывается и при `ForTest`
  (`CustomConfigJson`, `CustomOutboundJson`). В таком конфиге файлы и порты, которые ядро откроет от имени демона:
  `log.output`, `experimental.cache_file.path`, вход на порт ниже 1024, `tls.key_path`, `rule_set.path`. Поэтому
  URL-тест другого пользователя отклоняется до чтения профилей и сборки (`PERMISSION_DENIED`, «URL test needs the
  service's owner; TCP ping works»); владелец — тот, кого называет `owner.json` демона, как в проверке владельца
  самого `boxdd` (`authorizeOwnerLocked`); владельца нет — нет и URL-теста. Владелец и так запускает ядро со своим
  конфигом (`StartService`), тест ему ничего не добавляет. TCP-пинг ядра не запускает — `PolicyCaller`, по
  хранилищу вызвавшего. Тест Go: не-владелец с профилем-конфигом, чей `log.output` указывает во временный каталог,
  получает отказ, файла нет и ни одно ядро не создано; у владельца тот же профиль файл пишет. Перед каждым ядром
  проверка повторяется, и ещё — что рабочий каталог демона сейчас каталог владельца (`boxdd` переходит в него при
  каждом запуске): файловый менеджер `boxdd` держит файлы ядра в рабочем каталоге, и в корне демона (после старта
  без восстановления) они были бы рядом с хранилищами всех пользователей — тогда «connect once». Профиль Yggdrasil
  при работающем ядре не проверяется (`YggKeyRunning`, как у приложения: второй узел сети с ключом устройства
  помешал бы работающему).
- Результаты — у профиля (`Profile.test`, `ProfileTest`), в `state.json` пользователя (`"tests"`, рядом с выбором:
  потеря не страшна), одной записью в конце проверки; `Watch` говорит `TESTS` с их id. Удалённый профиль уносит свой
  результат. Поле `ping_ms` наброска выше — это `Profile.test.ping_ms`.
- `nikoctl test [--url] [--group ГРУППА] [ПРОФИЛЬ…]` — результат каждого профиля строкой, по мере прихода.
- Не как у приложения: профиль, чьи секреты запечатаны на другой машине, пинг не берёт («ошибка»), хотя адрес
  секретом не является.

**Ping через профиль** (`Ping`, `API = 13`, `ping.go`; для 1.69.2). ICMP-эхо через подключённый профиль без TUN и
без системного `ping` — значит, без прав и в режиме прокси, где TUN нет вовсе. Нужен замерам с машины, где ничего
нельзя запускать от root.

- Ядро даёт выходу, который несёт пакеты, порт (`adapter.FlowOutbound`, `Port` из sing-tun): TUN отдаёт туда
  IP-пакеты приложения и забирает ответы по своему обратному пути. `Ping` — такой же клиент порта рядом с TUN: сам
  строит ICMPv4 и ICMPv6 echo request (`ping_packet.go`), отдаёт порту выхода профиля и забирает ответы по своему
  обратному пути; ответ узнаёт по адресу, id и seq. Отвечает: echo reply, `time exceeded`, `unreachable` (у узла
  raycontrol «запрещено» — код 13 для IPv4 и 1 для IPv6: так узел отвечает о своих адресах, не публичные до него не
  доходят, см. ниже) и «слишком большой» с MTU.
- Выход — `proxy` (выходной переход профиля; у селектора и автовыбора — выбранный сейчас участник), а в своём
  конфиге без такого тега — `route.final`. В цепочке решает **выходной переход**: echo шлёт его сервер.
- Порт есть у naive с опцией ядра `icmp` (raycontrol icmp-v1: echo идёт потоком к узлу, узел пингует сам) и у
  WireGuard (его туннель). Опцию `icmp` сборка ставит профилю со ссылкой `icmp=1`: на компьютере в режиме прокси —
  всегда (TUN там нет, порт простаивает, пока не спросят), в режиме VPN — с настройкой `icmp_through_node`
  (D-SET-28, как на телефоне: тогда и ping приложений через TUN идёт на узел). Остальные протоколы (VLESS, REALITY,
  XHTTP, Hysteria2, dnstt, MasterDnsVPN, SOCKS…) ICMP не несут: `FAILED_PRECONDITION` «no ICMP through this profile»
  с тегом и типом выхода, сразу, без единого запроса.
- Имя разрешает DNS ядра по его правилам (для имени без правила — удалённый DNS через профиль), не системный
  резолвер; поддельных адресов не бывает (они только у запросов TUN).
- Рядом с TUN (режим VPN). Порт предлагает ответ обратным путям по очереди, пока один не возьмёт. Путь TUN берёт
  только свои потоки (источник, назначение, id), путь `Ping` — только свои запросы. Источник запросов `Ping` — адрес
  самого порта, если он есть (WireGuard), иначе loopback: порт naive берёт любой источник и отвечает ему же, а у TUN
  потоков с loopback не бывает. id случайный, seq начинается со случайного числа: порт naive помнит ждущий echo
  только по семейству, id и seq (в icmp-v1 источника нет), и совпадение с ping приложения — 1 из 2^32 на echo.
  Порты naive и direct принимают несколько обратных путей; порт WireGuard — один, и в режиме VPN он нужен TUN (TUN
  цепляется с первым потоком и шлёт через тот же порт TCP и UDP): там `Ping` отказывает, а системный `ping` и так
  идёт через TUN и этот порт.
- Через узел naive назначение только публичное — ровно те адреса, что пингует сам узел (`Public()` raycontrol,
  icmp-v1 §3): не частные, не CGNAT, не loopback, не link-local, не multicast, не unspecified, не 64:ff9b::/96,
  64:ff9b:1::/48, 2002::/16, ::/96, 0.0.0.0/8, 192.0.0.0/24, 198.18.0.0/15, 240.0.0.0/4 и 168.63.129.16; IPv4-mapped
  — по IPv4 внутри (`nodePublic`, `ping.go`). Другой адрес (и имя, которое DNS ядра разрешил в такой) `Ping` и
  `Trace` отказывают до первой пробы, раньше, чем порт ядра о чём-то спрошен: `INVALID_ARGUMENT` «Niko sends no
  probes to АДРЕС through the raycontrol node of the outbound …: the node refuses an address that is not public …».
  Это отказ Niko, а не ответ узла или адреса; `nikoctl` пишет его по-русски в русской локали. Найдено матрицей
  трафика 1.69.3: `Ping` слал пробы на частный адрес, узел отвечал «запрещено» от имени адреса, и `nikoctl` печатал
  «From АДРЕС: Destination unreachable (code 13)», будто ответил сам хост. Документационные диапазоны
  (192.0.2.0/24, 198.51.100.0/24, 203.0.113.0/24, 2001:db8::/32) для узла публичные. Свои адреса узла знает только
  он: о них он отвечает «запрещено» сам. У WireGuard проверки нет: дальний конец — обычный пир и может
  маршрутизировать в частную сеть за собой.
- Узел без ICMP (в ссылке `icmp=1`, а на сервисе выключено) сбрасывает поток сразу; порт ядра после этого закрыт на
  5 минут. `Ping` говорит об отказе узла после таймаута первого запроса («was refused by its node»), а пока порт
  закрыт — сразу («does not take an echo … now»).
- Пределы: 1…1000 запросов (по умолчанию 4), интервал от 100 мс (1 с; узел берёт 30 echo в секунду на
  пользователя), данные 0…65000 байт (56), ожидание 100 мс…60 с (5 с; узел забывает echo через 5 с). Запросы идут с
  «не фрагментировать»: узел naive несёт не больше 1452 байт данных и на более длинный echo отвечает «слишком большой»
  с MTU 1480 (IPv4) или 1500 (IPv6). Время первого запроса включает открытие потока ICMP к узлу, если его ещё нет
  (как у первого ping через TUN).
- Только владелец службы, вне замка жизненного цикла (`PolicyOwnerUnlocked`, как `RouteTest`): держит ядро весь
  прогон и кончается с его контекстом (`ABORTED`) или со своим потоком.
- `nikoctl ping ХОСТ [-c N] [-i S] [-s БАЙТ] [-W S] [-t TTL]` — строки как у `ping`, статистика в конце; код 1,
  если не пришло ни одного ответа. `-t` (`PingRequest.ttl`, `API = 14`) — предел хопов запроса: 64, если не задан,
  до 255; через узел naive — до 64 (узел шлёт echo с пределом 1…64, больший заменил бы на 64 молча, поэтому `Ping`
  отказывает сам).

**Трассировка за узлом** (`Trace`, `API = 14`, `trace.go`, пакет `nikotrace`; для 1.69.3). Путь за узлом по хопам,
как отчёт `mtr`: те же запросы `Ping` с пределом хопов от 1. Маршрутизатор, на котором предел кончился, отвечает
`time exceeded` и тем называет себя; назначение отвечает на первый запрос, который до него дошёл.

- Отрезок от компьютера до узла — туннель, маршрутизаторов в нём для запроса нет. Поэтому **хоп 1 — первый
  маршрутизатор ПОСЛЕ узла**, а узел — хоп 0, со временем через туннель. Чем он измерен, зависит от того, кто шлёт
  echo (`TraceStart.node`):
  - `NODE_SENDS`, naive: echo шлёт сам узел, с пределом из кадра (порт ядра берёт его из заголовка пакета `Trace`:
    `nikoicmp`, 1…64). Предел 1 кончается на шлюзе узла — это хоп 1. Сам узел `time exceeded` не скажет никогда, и
    хоп 0 в каждом круге мерит echo на loopback (`127.0.0.1`, `::1`): узел отвечает на него «запрещено» сразу и
    ничего не шлёт (icmp-v1 §2: назначение не публичное), так что это время туннеля и ответа узла, без сети за ним.
    Адреса у хопа 0 нет;
  - `NODE_ROUTES`, WireGuard: туннель несёт IP-пакет целиком, дальний конец его маршрутизирует и на предел 1
    отвечает сам — это хоп 0 (с адресом), а хоп n — предел n+1. До 254 хопов;
  - `NODE_NONE`, `direct` (и `bridge`) в своём конфиге: узла нет, хоп 1 — первый маршрутизатор от компьютера. Без
    прав nikod в Linux на сокет ping не приходят ошибки ICMP (нет `IP_RECVERR`): `time exceeded` не придёт, все хопы
    до назначения `???`; `nikoctl` говорит это одной строкой.
- Темп — пределы узла raycontrol (icmp-v1 §3), лишнее он отбрасывает **молча**, и это читается как потери: 30 echo в
  секунду на пользователя (запас 60) во всех его потоках, 64 ждущих ответа echo на поток, каждый забывается через
  5 с. Поэтому запросы круга идут по одному, 10 в секунду (`rate`, не больше 20), ждущих ответа не больше 48
  (запрос без ответа считается занятым на узле 5 с, каким бы ни было ожидание), ожидание не больше 5 с, и идёт одна
  трассировка разом (`ABORTED` второй). Круг — запрос на каждый хоп; кругов 10 (до 100), хопов 30, всего запросов
  не больше 3000.
- Перед кругами идёт один запрос хопа 0 и ждётся его ответ: он открывает то, что открывает первый пакет (поток ICMP
  к узлу, рукопожатие WireGuard), иначе это время попало бы в первый круг. Узел с выключенным ICMP рвёт поток на
  нём, и отказ назван после одного таймаута.
- Конец пути (`TraceSummary.end`): ответ назначения — на ближайшем хопе, откуда он пришёл, дальше круги не идут;
  `unreachable` и «слишком большой» (с MTU) от маршрутизатора — на хопе за тем, где этот маршрутизатор ответил
  `time exceeded`: «хост недоступен» маршрутизатор говорит секундами позже (когда сосед не ответил) и тем запросам,
  что ещё держал, с любыми пределами; то, что узел говорит
  от адреса назначения сам (его «запрещено», «слишком большой» от порта ядра), — не хоп вовсе, а конец пути на узле
  (хоп 0), и круги на нём кончаются. Не публичное назначение через узел naive отказывается на клиенте до первой
  пробы, как у `Ping` (выше): `INVALID_ARGUMENT` до `TraceStart` — каждая проба тратила бы токены пользователя на
  узле. `END_PROHIBITED` демон больше не шлёт (так отказывали тестовые сборки 1.69.3, после `TraceStart`; `nikoctl`
  говорит о нём то же, что об отказе). Хоп 0 узла засчитывается только за
  «запрещено» от loopback; ответ другого рода хопом 0 не считается. Проба длиннее 1452 байт данных через naive
  отказывается (порт ядра ответил бы «слишком большой» сам, и до узла проба не дошла бы). Назначение молчит — после 5 молчащих хопов
  подряд за последним ответившим круги дальше не идут (первый круг проходит все хопы).
- Назначение ответило на самый малый предел (`first_limit_reached`): оно сосед узла — или узел предел не передаёт
  и так выглядит любое назначение. `nikoctl` говорит это словами.
- Маршрутизаторы с частными адресами через узел raycontrol молчат: узел их ошибок не передаёт (icmp-v1 §3). Такие
  хопы — `???` с потерей 100 %.
- Имён нет: ни `Trace`, ни `nikoctl` обратных запросов не делают (PTR через DNS профиля — это запрос на каждый хоп
  к чужому резолверу, а через системный — мимо туннеля). `-n` принят и ничего не меняет.
- Политика, профили без ICMP, DNS и ошибки — как у `Ping`. В режиме VPN с WireGuard `Trace` отказывает, как и
  `Ping`: там системные `mtr` и `traceroute -I` идут через TUN и тот же порт и показывают те же хопы (первый — узел).
- `nikoctl trace ХОСТ [-m ХОПОВ] [-c КРУГОВ] [-i S] [-s БАЙТ] [-W S] [--rate N] [--json]` — таблица после прогона
  (или после Ctrl-C — по тем ответам, что пришли): хоп, адрес (несколько при балансировке, с числом ответов),
  потери, отправлено, последнее/среднее/лучшее/худшее время и отклонение в мс. Путь, который не дошёл до
  назначения, — не ошибка (код 0); код 1 — ошибки службы, и отказ слать пробы на не публичный адрес через узел
  naive в их числе.
- Что показывает системный `traceroute` через TUN (проверено в своём сетевом пространстве имён, декабрь 2026).
  WireGuard: ICMP (`mtr`, `traceroute -I`) — настоящие хопы, первый — дальний конец туннеля; предел хопов по дороге
  никто не уменьшает. Профиль без порта ICMP (Shadowsocks и прочие): на echo отвечает стек клиента сам — любое
  назначение, и несуществующее тоже, «отвечает» на хопе 1. TCP (`traceroute -T`) у любого профиля: назначение на
  хопе 1 — SYN принимает стек клиента, дальше идёт поток, а не пакет. UDP (`traceroute -U`): тишина на всех хопах —
  стек несёт данные датаграммы, предел хопов и ответ «порт недоступен» теряются. naive с `icmp_through_node` прогоном
  не проверен (нужен узел raycontrol): по коду ICMP идёт через тот же порт, что у `Trace`, и первый хоп — шлюз узла.

**Что работает после неудачного `Connect`** (для 1.69.2, `connected.go`). Выбранный профиль (`GetSelected`) — тот,
который `Connect` берёт по умолчанию, а не подключённый; ядро демона знает конфиг, а не профиль. Найдено матрицей
трафика: `nikoctl connect <профиль>` получил отказ, прежний профиль продолжал работать, а `nikoctl status` показывал
«подключено» и новый (выбранный) профиль — замер шёл через профиль, который никто не выбирал. Что остаётся после
каждого вида отказа:

| Где отказ | Примеры | Ядро | `StartedService` | Что поднимет перезапуск демона |
|---|---|---|---|---|
| 1. В `NikoService`, до демона | нет выбранного профиля, нет такого профиля, профиль плагина, сборка отклонила профиль («slipstream is not supported here») или настройку (пробросы), нет такого режима | не тронуто: работает прежний конфиг | `STARTED` | прежний конфиг |
| 2. В старте демона, до ядра (`startServiceFor`) | демоном владеет другой пользователь, системный прокси рядом с TUN, который ставит свой | не тронуто | `STARTED` | прежний конфиг |
| 3. В ядре (`StartOrReloadService`) | ядро не приняло конфиг, порт занят, TUN не открылся, системный прокси не поставился | прежнее остановлено **до** разбора нового конфига, новое не запущено | `FATAL` с ошибкой | ничего: `was_running` сброшен (`cleanFailedStartLocked`), `config.json` — ещё прежний |

Стоп, пришедший во время неудачного старта, побеждает возврат прежнего профиля. «Отключить» (`StopService`) ждёт замок
жизненного цикла демона, пока `Connect` новый профиль стартует, и берёт его первым, когда старт упал, а возврат
берёт его после. Демон о стопе никому не сообщает (стоп ядра в `FATAL` ничего не меняет в `CoreState`), но пишет свои
параметры старта (`start_options.json`) заново — так же, как при неудавшемся старте. Поэтому сервис запоминает этот
файл сразу после отказа и перед самым стартом возврата (конфиг уже собран) сверяет: изменился — возврата нет, ответ
«…; not connected: ИМЯ (id N) was stopped and did not start again (the service was stopped meanwhile)». «Изменился» —
другой файл: демон пишет параметры в новый файл и ставит его на место (`atomicfile`: переименование, на Windows
`ReplaceFile`, у результата номер нового файла), а сервис читает номер файла при снимке (inode; на Windows — с
хэндла, `os.SameFile` там сравнивает по имени). По времени записи не отличить: стоп пишет те же байты сразу после
отказа, а часы файловой системы Windows идут шагом ~15,6 мс. Окно между концом отказавшего старта и снимком файла —
доли миллисекунды, а не сборка конфига; закрыть его целиком можно только в `boxdd` (старт с запасным конфигом под
замком). Свой старт сервиса ограничен 90 с (`startTime`: столько у окна и `nikoctl`), возврат — 2 минутами; вызов
`nikoctl connect` живёт 4 минуты и охватывает оба. `Info.connection` говорит о ядре только в `STARTED`.

Выбор от отказа не зависит: сервис его не меняет. До 1.69.2 его менял сам `nikoctl connect ПРОФИЛЬ` (выбирал до
подключения), а режим `--mode` записывал в настройки до подключения — теперь и то и другое после успеха.

Решения:

- Отказ, при котором ядро не тронуто (строки 1 и 2), прежний профиль не роняет: опечатка в имени или профиль, который
  эта сборка не умеет, не должны оставлять человека без работающего VPN. Но не молча: ошибка кончается словами
  «…; still connected through ИМЯ (id N)».
- Отказ в ядре (строка 3) оставил бы человека вовсе без VPN — трафик пошёл бы напрямую — за то, что он попросил другой
  профиль. Поэтому прежний профиль подключается снова: тем же `Connect`, что и был (конфиг собирается заново, в том же
  режиме; так работают и ключи стука, и всё, что старт делает кроме ядра), один раз, с ограничением в 2 минуты и без
  оглядки на отмену вызова. Получилось — «…; connected again through ИМЯ (id N)»; не получилось или прежнего профиля
  сервис не знает — «…; not connected» с причиной. Тот же профиль в том же режиме второй раз не запускается: его
  конфиг только что не стартовал.
- Код ошибки остаётся кодом причины; хвост — текст. Остальные хвосты: «not connected: the service's core is another
  user's» (ядро чужое), «still connected, by a config started without a profile» (ядро запущено окном напрямую,
  `DesktopService.StartService`), «not connected: what the core ran was stopped».

Откуда сервис знает подключённый профиль: после удавшегося `Connect` он пишет рядом с хранилищем пользователя
`connected.json` — id профиля, его имя в тот момент, режим и sha256 конфига, который демон сохранил для следующего
старта (`config.json` в каталоге пользователя, пишется после удавшегося старта). Запись верна, пока ядро работает
(`STARTED`), вызвавший — владелец демона и `config.json` тот же: после отказа без ядра, после того как демон сам
поднял сохранённый конфиг (свой старт, `ServiceReload`), и неверна после старта мимо `NikoService` — там в
`config.json` другой конфиг. Это же отдаёт `Info.connection` (`running`, `profile_id`, `name`, `mode`) — поле есть у
каждого демона, который это знает, и отсутствует у старого; номер `api` под него не занят. Другой пользователь видит
только `running`.

`nikoctl`: `connect` после отказа выходит с кодом 1, печатает ошибку демона и строку «Now: connected through ИМЯ
(id N), proxy mode — not through …, which was asked for» («Сейчас: …») по состоянию демона; `status` показывает
«Connected through» (подключённый профиль и его режим) и «Selected» (выбранный) отдельно, в `--json` — `connected`
и `profile` (выбранный), `tells_connected` — сообщает ли демон подключённый профиль. Окно (arngory/niko-desktop)
пока показывает текст ошибки как есть; `Info.connection` ему ещё предстоит взять.

**Кто вызвал** (срез 14, первая часть). Вызовы хранилища — `PolicyCaller`, и у каждого пользователя хранилище
своё. Вызвавшего называет `boxdd`: `Host.Caller` даёт личность, которую проверил транспорт при рукопожатии (та же, по
которой `boxdd` проверяет владельца, `peerIdentityFromContext`): на Linux uid собеседника сокета (`SO_PEERCRED`), на
Windows SID токена клиента канала, которого проверил `serverHandshake`; в режиме разработки — `local`
(`platformFallbackPeerIdentity`, TCP без учётных данных транспорта) с пометкой `Development`. Ни запрос, ни его
метаданные личности не дают. `Host.UserDirectory` — каталог пользователя в каталоге демона (`userWorkingDirectory`),
хранилище — `niko/` в нём (`nikoservice`, `verifiedCaller`). Демон от root на Linux, и в режиме разработки тоже, берёт рабочий каталог, только если
он и каталоги над ним принадлежат root, никто другой в них не пишет и в пути нет ссылок (как `set-insecure-mode`,
`validateProtectedLinuxDirectory`): иначе пользователь подложил бы ссылку туда, куда root пишет его секреты. Нет личности или пустой пользователь — `UNAUTHENTICATED`,
а не общее хранилище. Вызов без проверки (режим разработки) принимается только с этой машины (loopback): режим
разработки слушает 127.0.0.1, но хранилище секретов на это не опирается. Через сокет `nikoctl` работает с хранилищем
своего пользователя; CI (`desktop.yml`, `nikoctl`) поднимает `nikod` от root с сокетом и проверяет, что второй
пользователь видит своё хранилище, а не чужое, и не берёт ядро. Каталог демона для `owner.json` `nikoservice` берёт
как текущий: `boxdd` переходит в него до того, как строит службы (`prepareWorkingDirectory`).

**Запросы демона за другого пользователя** (аудит перед 1.69.2). Обновление подписки и запросы к узлу (регистрация
по приглашению, подписка узла) — соединения демона (root, SYSTEM) с хостом и портом, которые написал вызвавший
(ссылка, приглашение), и ответ возвращается ему же. Для владельца службы это его собственные запросы: ядро и так
работает с его конфигом и теми же правами. Для любого другого пользователя — политика TCP-пинга (срез 12), и
проверяется она на каждом сокете (`net.Dialer.Control`; `nikoservice/others.go`, `nikosub/fetch.go`), то есть на
каждом шаге перенаправления и на каждом адресе имени, что бы ни ответил DNS во второй раз:

- только адреса снаружи (`outThere`): белый список пинга (`pingable`) и ни одного адреса интерфейсов этого
  компьютера, даже глобального (соединение с ним не выходит из компьютера, мимо правил брандмауэра для входящих
  снаружи). Соседи по сети с глобальными адресами — снаружи. Иначе `PERMISSION_DENIED` «not fetched for another user
  than the service's owner: a local address», сервер не спрошен; для узла это не неудача узла (счётчик неудач и
  расписание не меняются) — пока ни один сокет запроса не ушёл. У узла с адресом в своей сети и адресом снаружи
  первый отклонён, запрос уходит по второму, и дальше исход — самого узла (не ответил: неудача и повтор по
  расписанию; не знает устройство: расписание остановлено), а не отказ;
- без обхода TUN: запросы к узлу идут обычным маршрутом и резолвером системы; `Control` и прямой DNS ядра — только
  владельцу;
- пока ядро владельца может держать TUN (`CoreState`, `live`, как у пинга) — `FAILED_PRECONDITION` «the service's VPN
  is another user's: update after it stops», до любого запроса; ядро запустилось посреди запроса — отказ следующим
  его сокетам. Обновления по времени такого пользователя ждут остановки ядра, а не следующего интервала;
- кто владелец, спрашивается на каждом сокете: запрос длится до 90–120 с, и после чужого `Connect` бывший владелец
  идёт дальше путём не-владельца;
- тело ответа с ошибкой (не 200) не-владельцу не пересказывается: статус и заголовки отказа панели, без первых
  100 байт.

Для всех, и для владельца: перенаправление подписки с https на http не выполняется; перенаправление, запасной адрес
провайдера (`fallback-url`) и переезд (`new-url`, `new-domain`) ведут на адрес не снаружи, только если собственный
адрес подписки сам не снаружи (подписка в своей сети может указывать внутрь неё, внешняя — нет); не больше 10
перенаправлений, как у `net/http`. Где собственный адрес подписки, говорит соединение, которое донесло запрос
(`httptrace`, `GotConn`), а не сокет, который пробовали: имя с адресом снаружи и ещё одним, мёртвым, в частной сети —
снаружи. Если не соединился ни один сокет — там, куда шли все пробованные (у лежащей подписки в своей сети запасной
адрес там же). `nikosub.Client` с чужим `Transport` не принимает `Control` и `Public`: спросить их было бы не у кого.

Что остаётся. Принятый риск пинга относится и к этим запросам: сокет демона для политики по uid не равен сокету
пользователя, и другой пользователь получает через демона ответ внешнего сервера, куда ему самому ходить запрещено.
Пока службой никто не владеет (до первого подключения), не-владельцы — все: подписка или узел в своей сети
заработают после первого `Connect`. Под TUN самого владельца с FakeIP сокет демона видит адреса FakeIP: собственный
адрес подписки считается не внешним, и правило о перенаправлениях ничего не запрещает (запрос идёт через ядро
владельца, по его правилам).

Наборы правил (срез 10) под эту политику не подведены: за не-владельца демон их не качает вовсе. С среза 11
(arngory/niko#279) список идёт только через запущенное ядро самого пользователя (`nikoservice/rules.go`
`ruleSetCore`; владелец спрашивается на каждом соединении, переадресации тоже), а запущенное ядро — владельца. Ядра
нет — `FAILED_PRECONDITION` «…they wait until you connect», работает ядро владельца — `FAILED_PRECONDITION` «…your
rule-sets are downloaded once you connect», оба до любого запроса; наборы ждут подключения (`waiting`), обновление по
времени их не трогает и не помечает. Сокета нет, поэтому нет ни обхода VPN владельца, ни адреса в своей сети или на
самом компьютере, ни ответа, о котором можно что-то рассказать. Наборы не-владельца скачаются после его `Connect`:
тогда он владелец, и они идут через его ядро по его правилам, как наборы владельца. В 1.69.2 (arngory/niko#271)
не-владелец качал без ядра, только на адрес снаружи (`ruleset.Client.Control`, `StatusOnly`); с загрузкой только
через ядро этот путь убран целиком.

Списки правил узла (rules-v1, API 17) — отдельное хранилище и отдельный путь: docs/design/desktop-1710.md, часть I.

Что не общее, а что общее между пользователями одной машины:

- хранилище (`store.json`: профили, группы, выбранный профиль, правила, узлы с ключами устройства и клиентскими
  ключами), `settings.json`, `state.json`, наборы правил — в каталоге пользователя;
- ключи DPAPI на Windows — один ключ SYSTEM и одна энтропия для всех пользователей: блоб одного пользователя
  раскрылся бы в хранилище другого. Перенести его туда может только тот, кто пишет в каталог демона, то есть
  администратор, а он и так может стать SYSTEM; ни один вызов `NikoService` не принимает запечатанных блобов. Файлы в
  свой каталог может положить и владелец ядра через своё ядро (например, распаковка `external_ui` Clash API), но чужого
  блоба ему взять неоткуда: каталоги других пользователей ему не читаются. Если
  импорт копии (D-SET-19) когда-нибудь станет принимать их, энтропию надо привязать к пользователю;
- ключи стука в ядре (`knock.SetDeviceKey`) — общая карта процесса, ключ ядро находит по одной ссылке, а ссылка не
  секрет. У каждого пользователя своё пространство ссылок: `raycontrol:<sha256(id)>:<узел>:<устройство>`
  (`nikoray.Node.KeySpace`, имя каталога пользователя в демоне), и в конфиге (стук, dnsauth), и в карте. Если узел
  выдал двум пользователям одно устройство (свой узел злоумышленника может отдать любые `node_id` и `device_id`),
  ссылки всё равно разные. Но пространство вычисляется по id пользователя, поэтому одного его мало: владелец демона
  мог назвать в своём конфиге (`DesktopService.StartService` принимает готовый) ссылку другого пользователя и
  стучать его ключом. Поэтому в карте лежат ключи только владельца демона (`keys.go`, аудит 1.69.2, L5):
  - `Connect` сам ключей вызвавшего не кладёт: владелец ли он, решает `StartService` демона под своей блокировкой, и
    ядро собирается там же. Ключи попадают в карту в момент сборки: конструктор исходящего `knock` в реестре демона
    обёрнут (`guardKeys`) и перед каждым стуком приводит карту к узлам хранилища того, кто записан в `owner.json`
    сейчас (`ownerKeysLocked`), а ссылку чужого пространства отклоняет («not a key of the service's owner»). Так же
    при восстановлении ядра на старте демона, при `ServiceReload` и в ядре URL-теста. dnsauth DNS-туннелей
    (`dnstt`, `masterdnsvpn`) спрашивает ключ у `NikoService` (`ownersKey`) — то же правило на каждый запрос;
  - отказанный `Connect` не оставляет в карте ничего; ключи прежнего владельца (демон перехвачен или занят заново)
    уходят при первой же сборке ядра или запросе ключа и не позже чем через минуту (общий таймер службы);
  - после остановки ядра ключи владельца остаются в карте: демон сам пересобирает его сохранённый конфиг (старт,
    `ServiceReload`), а взять их из карты может только ядро того же владельца;
  - ключ, записанный в самом конфиге (`device_key`), — дело конфига: `NikoService` таких не строит.

  В приложении Android ссылки прежние (`RayNode.keyRef`, без пространства). Конфиг, который демон восстанавливает при
  старте, мог быть собран до пространств: ключи владельца стоят и под ссылками без пространства, пока он снова не
  подключится (`restoreRefs`, `dropRestoredRefs`); никому другому ссылка без пространства не разрешена.

**Локальные пробросы** (настройка `forwards`, `API = 15`, `nikoconf/forward.go`; для 1.69.3). Слушатель на
порту loopback, `127.0.0.1:ПОРТ` и `[::1]:ПОРТ` (TCP, UDP или оба), чьи соединения и датаграммы идут на один заданный `ХОСТ:ПОРТ` через подключённый
профиль. Нужен программе, которая не умеет ни SOCKS, ни HTTP, и замерам системными средствами без прав: DNS по UDP и
TCP, DoT, DoQ, NTP, STUN, WireGuard через каждый профиль.

- Настройка — текст, по пробросу в строке: `tcp|udp|both:ПОРТ=ХОСТ:ПОРТ` (`udp:5353=1.1.1.1:53`,
  `both:5354=[2001:db8::53]:53`, `tcp:2222=host.example:22`); после строки может стоять слово
  `any-local-user` (см. «Кто может пользоваться»). Порт слушателя 1024…65535, цель — адрес или имя; не
  больше 64; один порт дважды для одной сети нельзя; порт локального прокси (`mixed_port`) нельзя — проверяется при
  смене любой из двух настроек (`INVALID_ARGUMENT`) и ещё раз при сборке конфига, вместе с портом Clash API.
- Адрес слушателя — только loopback, что бы ни говорила `allow_access`: адреса в строке нет, а строка с адресом
  (`tcp:0.0.0.0:5353=…`) отклоняется со словами «listens on 127.0.0.1 and ::1 alone». Порт занят на обоих адресах
  loopback, `127.0.0.1` и `::1`: иначе на свободном `[::1]:ПОРТ` мог бы встать другой пользователь, и программа,
  которая идёт на `localhost` (сначала `::1`), попала бы к нему вместо проброса. Есть ли у компьютера `::1`, демон
  проверяет перед каждым `Connect` с пробросами (на мгновение занимает порт на `::1`, `Input.NoLoopback6`): где
  IPv6 выключен, пробросы слушают только `127.0.0.1`, и ядро стартует; появится `::1` позже — он будет занят со
  следующего подключения.
- Порт проброса занят другой программой (в том числе чужой, занявшей его, пока владелец был отключён): ядро не
  стартует, и `Connect` падает целиком, со словами «port 2222 of the forward tcp:2222=… is taken by another program
  (127.0.0.1:2222, TCP)» (`nikoservice/forward.go`). Подключаться без этого проброса демон не станет: молча
  пропавший проброс отправил бы предназначенное профилю тому, кто занял порт.
- Цель — сервер за профилем, а не этот компьютер: адреса loopback (`127.0.0.0/8`, `::1`, они же в записи
  `::ffff:…`), неопределённый адрес, `localhost` и имена под ним отклоняются при разборе («this computer itself»).
  С «LAN напрямую» такая цель была бы портом этого компьютера, а не узла, и проброс на собственный слушатель ядра
  (свой порт, порт локального прокси) соединялся бы сам с собой, пока не кончатся дескрипторы; без неё — loopback
  самого узла, которого сервер давать не должен. Один смысл и никакой петли — отказ всем. Имя, которое только
  разрешается в loopback, при разборе не видно: его отклоняет правило маршрута (вход проброса, `ip_cidr` loopback
  и неопределённых адресов, `reject`) сразу после действия `resolve`, которое берёт пробросы, — там, где маршрут
  имя разрешил; где не разрешал, имя разрешает выход (узел, если трафик идёт в профиль).
- В конфиге это входы ядра `direct` с `override_address` и `override_port`, теги `forward-<сеть>-<порт>` на
  `127.0.0.1` и `forward-<сеть>6-<порт>` на `::1`, после TUN и локального прокси; `both` — две пары, TCP и UDP. Трафик идёт по тем же правилам, что у локального прокси (правила пользователя, обход локальных
  адресов, отказ QUIC), а без правила — в выход профиля. Действия `resolve` локального прокси берут и входы
  пробросов (`resolveDestination`; UDP у WireGuard).
- Два отличия от локального прокси. Перехват DNS пробросы не трогает: оба правила `hijack-dns` (порт 53 и протокол
  `dns`) становятся логическими «не вход проброса **и** прежнее условие», поэтому проброс на `1.1.1.1:53` доходит до
  `1.1.1.1` через туннель, а не до DNS ядра. И пробросы не снифятся: правило `sniff` называет свои входы, проброса
  среди них нет. Без пробросов конфиг прежний байт в байт.
- Кто может пользоваться пробросом. Логина у проброса нет: в проброшенном соединении его негде передать. Снаружи
  он недоступен (только loopback). Среди пользователей одной машины TCP и UDP — разное:
  - TCP, Linux: проброс принимает соединения только владельца — пользователя, для которого собран конфиг
    (`Input.OwnerUID`: кто вызвал `Connect`, uid из `SO_PEERCRED`; в режиме разработки — пользователь самого
    демона). Проверяет сам вход проброса, до маршрутизации: опция ядра `owner_user_id` у `direct`-входа (форк,
    `process.TCPOwner`). Вход спрашивает у ядра Linux (`sock_diag`, точный запрос по четырём адресам и портам
    принятого соединения) сокет, из которого соединение вышло, и принимает, только если у этого сокета совпадает
    весь кортеж и его пользователь — владелец. Сокет не найден, запрос не удался, сокетов в ответе больше одного,
    клиент уже закрыл соединение (ядро показывает такой сокет под пользователем 0), слушающий сокет на том же
    порту, сокет того же порта на другом адресе (`127.0.0.2` рядом с `127.0.0.1`) — отказ. Проверка стоит на
    приёме: вход берёт только то, что принял его собственный слушатель (`*net.TCPConn`); соединение, пришедшее
    иначе (`detour` другого входа), отклоняется. С `owner_user_id` ядро не соберёт вход, у которого среди сетей
    есть UDP или слушатель в другом сетевом пространстве имён (`netns`), и вход, чей владелец — «переполненный»
    uid ядра (`/proc/sys/kernel/overflowuid`, 65534): в пользовательском пространстве имён так читается любой
    пользователь без отображения. Вход на `::1` проверяет так же, как вход на `127.0.0.1`.
    Следствие проверки: клиент, который отправил данные и сразу закрыл соединение (`echo x > /dev/tcp/127.0.0.1/ПОРТ`,
    `nc -q0`), получает отказ, даже если он владелец, — к моменту запроса его сокет уже ничей. Клиент держит
    соединение открытым до ответа.
  - TCP, Windows, и где владелец неизвестен: пользователей различить нечем, проброс доступен любому локальному
    пользователю — как проброс UDP, и правило для него то же (ниже): рядом с паролем локального прокси и в демоне,
    который обслуживает не только своего пользователя (системная служба Windows — всегда), он принимается только
    со словом `any-local-user`.
  - UDP, везде: пробросом UDP может пользоваться любая программа любого пользователя этого компьютера. В
    датаграмме об отправителе есть только адрес и порт источника, а датаграмму с любым локальным источником может
    послать любой локальный пользователь: занять тот же порт на другом loopback-адресе и выбрать адрес источника
    через `IP_PKTINFO`. Учётных данных отправителя у UDP в Linux нет, поэтому поиск сокета по источнику ничего не
    доказывает, и конфиг не делает вид, что проверяет: у UDP-входа проброса владельца нет никогда. Там, где это
    важно, проброс должен сказать об этом сам: рядом с паролем локального прокси (пользователь просил прокси
    только для себя) и в демоне, который обслуживает не только своего пользователя (`Input.SharedDaemon`:
    системная служба, демон root), проброс, доступный любому локальному пользователю (`udp:`/`both:` везде, `tcp:`
    там, где владельца не установить), принимается только со словом `any-local-user` после строки
    (`nikoctl forward add --any-local-user …`), иначе — отказ со словами о причине и о том, что делать
    (`ErrForwardAnyUser`). В собственном демоне пользователя без пароля слово не нужно. Слово ничего не
    открывает: на строке `tcp:` там, где TCP закреплён за владельцем, оно отклоняется (`ErrForwardWord`), а на
    строке `both:` относится к UDP — TCP-половина остаётся за владельцем.
  - Отказы — и при смене настроек (`UpdateSettings`, `INVALID_ARGUMENT`, какая бы из настроек ни менялась
    второй: пробросы, порт и пароль локального прокси проверяются вместе под замком хранилища, там же, где
    пишутся, — `nikostore.UpdateSettingsIf`), и при сборке конфига (`Connect`); `nikoctl` говорит их по-русски и
    по-английски.
  - Не защищает: от программ того же пользователя (как и локальный прокси) и от root.
- Ядро берёт пробросы при старте: смена настройки применяется со следующим `Connect` (вживую — значит перезапуск
  ядра; `nikoctl` так и говорит). В конфиге для теста профиля и в экспорте их нет; у профиля «свой конфиг» — тоже.
- `nikoctl forward list`, `forward add tcp|udp|both:ПОРТ=ХОСТ:ПОРТ…`, `forward remove tcp|udp|both:ПОРТ | ПОРТ | all`.
- UDP. Каждый адрес и порт источника — свой поток; ядро забывает его через 5 минут без датаграмм, а на портах цели
  53, 123 и 3478 — через 10 секунд, на 443 — через 30 (таймауты ядра для DNS, NTP, STUN и QUIC по порту: проброс не
  снифится, протокол берётся по порту). WireGuard на таком порту живёт, пока keepalive чаще.
- Размер датаграмм, измерено в процессе через loopback (`forward_test.go`, `forward_datagram_test.go`; конфиг
  клиента — тот, что собирает `Connect`): вход проброса читает до 16122 байт (буфер ядра 16 КиБ без запаса), более
  длинную датаграмму обрезает до этого размера, а не отбрасывает. SOCKS5, Shadowsocks, VLESS, Trojan и TUIC несут её
  целиком; Hysteria 2 — до 4096 байт, длиннее обрезает до 4096 (предел сборки фрагментов). Датаграммы около и выше
  1500 байт (1472, 1473, 1500, 2000, 4096) проходят через все пять. На настоящем пути добавляется MTU: протоколы
  поверх потока (naive, VLESS, Trojan, XHTTP, dnstt) от него не зависят, а датаграмму наружу шлёт сервер;
  Shadowsocks шлёт UDP сам, и выше ~1400 байт это IP-фрагменты; naive, WireGuard и DNS-туннели здесь не измерялись
  (сервера для них в тесте нет).

## 4. Хранилище на компьютере

### Где

| | Каталог | Кто читает |
|---|---|---|
| Windows | `C:\ProgramData\Niko\users\<sha256(SID)>\niko\` (до смены имён, срез 14, — `C:\ProgramData\sing-box-daemon`) | служба (SYSTEM) и администраторы: DACL каталога демона наследуется |
| Linux | `/var/lib/niko/users/<sha256(uid)>/niko/`, 0700, root (до смены имён — `/var/lib/sing-box-daemon`) | служба |
| Разработка | `<--working-directory>/users/<sha256("local")>/niko/` | тот, кто запустил |
| Окно | `%APPDATA%\Niko`, `~/.config/niko`: только своё — `window.json`, недавние проверки (D-CHECK-07) | пользователь |

Данные в каталоге демона, а не в профиле пользователя: служба работает без окна и до входа в систему, а ядро без
небезопасного режима берёт файлы только оттуда. Удаление всех данных уже есть: `DestroyWorkingDirectory`.

Сделано в срезе 4: `<рабочий каталог демона>/users/<sha256(id)>/niko/`, рядом с файлами `boxdd` того же пользователя
(`userWorkingDirectory`); с первой частью среза 14 — и служба (раздел 3, «Кто вызвал»).

**Граница защиты — пользователь Windows, не подпись окна.** DACL каталога и SID в пути защищают данные от других
пользователей машины. От программы того же пользователя они не защищены: проверка клиента в демоне
(`serverHandshake`, `peer_windows.go:88-262`) смотрит путь, файл на диске, подпись Authenticode, командную строку и
родство процессов, но не код в памяти. Программа с правами того же пользователя может запустить подписанное окно
приостановленным и внедрить в него код или подключиться отладчиком, и тогда пройдёт все проверки и вызовет любой метод
`NikoService`. Отсюда правило для API: **ключи raycontrol (DPAPI) не отдаёт ни один вызов `NikoService`** — служба
пользуется ими сама (подпись запросов к ноде, расшифровка подписки), наружу выходят только результаты. Тогда от
программы того же пользователя ключи защищены, а пароли профилей (`GetProfile`, `ShareProfile`, `ExportBackup`,
`BuildConfig`) — нет, как и на Android, где их видит любой, кто управляет приложением: окну они нужны, чтобы
показать и поделиться профилем. DPAPI на всех секретных полях (решение 6) защищает их на диске, а не от этих
вызовов; хранилище под паролем, пока оно заперто, не отдаёт и их. Это надо сказать и в справке.

### Формат

```
niko/
  store.json     схема, счётчики id, группы, профили (бины JSON), правила
  settings.json  настройки компьютера
  nodes.json     узлы raycontrol: тот же JSON, что RayNode.toJson на Android
  state.json     пинги, трафик профилей, выбранный профиль; потеря не страшна
  rulesets/      скачанные наборы, их .kinds и ждущие .pending
  backup/        копии перед сменой схемы
```

| Вариант | За | Против |
|---|---|---|
| **JSON-файлы, запись через `atomicfile` (предложение)** | так уже пишет `boxdd`; читается глазами; те же JSON, что в golden и в резервной копии; писатель один — служба, хватает мьютекса | без транзакций между файлами; `store.json` переписывается целиком (при 1000 серверов в подписке — около 1–2 МБ, пишется редко) |
| bbolt | транзакции, запись по частям; уже в зависимостях (`github.com/sagernet/bbolt` через `cachefile`) | двоичный файл; схемы и переходы всё равно свои; разбирать руками неудобно |
| SQLite | запросы | `mattn/go-sqlite3` требует cgo, а CI собирает с `CGO_ENABLED=0`; `modernc.org/sqlite` — транслированный C, медленнее и требует точной версии `modernc.org/libc` |

Часто меняющееся (пинги, трафик) — в `state.json`, его пишем лениво. Целостность группа — профили — правила держит
один файл. Если `store.json` вырастет за 10 МБ или запись станет частой — переход на bbolt; формат значений тот же
JSON.

**Сделано в срезе 4** (`libcore/nikostore`): только `store.json` и `backup/`. `settings.json`, `nodes.json`,
`state.json` и `rulesets/` придут со своими срезами (13, 11, 12, 10), правила в `store.json` — со срезом 10 (сделано:
схема 3, ниже). Схема 1:

```json
{
  "schema": 1,
  "next_group": 3,
  "next_profile": 4,
  "groups": [{"id": 1, "order": 1, "ungrouped": true}, {"id": 2, "order": 2, "name": "work"}],
  "profiles": [{"id": 1, "group": 1, "order": 1, "type": "socks", "bean": {"serverAddress": "…"}, "sealed": "dpapi:…"}]
}
```

- `next_group`, `next_profile` — следующие id: id не выдаётся дважды, и в `Watch` окна удалённый профиль не
  возвращается под чужим номером.
- `type` — имя из `TypeMap` (`vmess` и для VLESS); `bean` — JSON бина, как пишет Gson и как в golden-фикстурах, без
  секретных полей там, где их держит `sealed`. Поля, которых эта сборка не знает, при перезаписи сохраняются.
- Запись — своя функция по образцу `atomicfile` (ради теста обрыва): временный файл рядом (0600), `fsync`,
  переименование поверх, `fsync` каталога; что оставила прерванная запись, удаляется при открытии. Не удалась
  запись — в памяти остаётся прежнее. Писатель один — мьютекс хранилища, и изменения для `Watch` сообщаются под ним
  же, в порядке записей.
- Каталоги 0700, файлы 0600; шире — сужаются при открытии. На Windows права — DACL каталога демона.
- Пишется с отступами: 1000 профилей — около 2 МБ.

**Сделано раньше среза 13** (2026-11-21, часть компьютера): `settings.json` — что пользователь поменял поверх
значений компьютера (`nikoconf.DesktopSettings`: значения приложения, но режим прокси), по именам приложения:
`{"schema": 1, "settings": {"mixedPort": 2081}, "sealed": "dpapi:…"}`. Секретное (пока пароль локального прокси) —
как секреты профилей: DPAPI на Windows, на Linux поле `"secrets"` файла 0600. Записанное остаётся выбором
пользователя, новое значение по умолчанию его не меняет; имена из новой сборки той же схемы сохраняются и не читаются.

### Секреты

- **Что секретно:** пароли и UUID профилей, ключи WireGuard, ссылки подписок с токенами, ключ устройства и ключ
  личности узла raycontrol, секрет Clash API, ключ Yggdrasil.
- **Как на Android:** база в закрытых файлах приложения; ключи узла обёрнуты неизвлекаемым ключом Android Keystore
  (`raycontrol/DeviceKeyVault.kt`; поля `device_key_wrapped` узла и `key_wrapped` личности, `RayNodes.kt:51-54`,
  `:218`).
- **На Windows (решение 6):** всё лежит в каталоге с DACL «SYSTEM и администраторы», и **все секретные поля** из
  списка выше дополнительно обёрнуты DPAPI, не только ключ устройства и ключ личности узла. `CryptProtectData` из
  службы, то есть в контексте SYSTEM, с флагом
  `CRYPTPROTECT_UI_FORBIDDEN`, **без** `CRYPTPROTECT_LOCAL_MACHINE` (с ним расшифровать может любой пользователь
  машины, так прямо в документации). В Go это `golang.org/x/sys/windows.CryptProtectData`, без cgo. Метка
  обёртки (`dpapi:`) отличает её от блоба Keystore.
- **Что DPAPI даёт, честно:** копия каталога или резервная копия ProgramData на другой машине бесполезна. От
  администратора этой машины не защищает: он может стать SYSTEM. С диска без BitLocker вместе с кустами реестра
  SYSTEM и SECURITY ключ DPAPI_SYSTEM тоже достаётся. Граница та же, что у самой службы.
- **Где секреты открыты:** в памяти службы и в `config.json` демона, который ядро читает при запуске, под тем же
  DACL. Обёртывать его нечем: ядру нужен открытый конфиг. Поэтому `config.json` пишется на время работы ядра и
  удаляется при остановке.
- **Хранилище под паролем — по желанию (решение 6),** его предлагают при первом запуске (как у VeraCrypt или
  Bitwarden). Пароль не хранится: из него Argon2id даёт ключ, которым зашифрованы секретные поля поверх DPAPI. Цена,
  которую окно говорит при выборе:
  - после перезагрузки или перезапуска службы хранилище заперто, пока пользователь не введёт пароль в окне: нет
    подключения при загрузке, нет фонового обновления подписок (их ссылки — тоже секрет), стук и подпись запросов к
    узлу ждут;
  - ключ живёт в памяти службы до выхода пользователя из системы (`HandleSessionChange`), блокировки по таймеру
    или кнопки «Запереть»;
  - забытый пароль не восстановить: только сброс хранилища и новое приглашение от узла;
  - на Android такого нет; если понадобится — отдельной задачей.
  Делается после хранилища и узла (срез 18).
- **Сделано в срезе 4.** Секретные поля профиля уходят из `bean` в `sealed`: JSON этих полей одним блобом,
  `dpapi:<base64>`. Поля: `password`, `uuid`, `token`, `authPayload`, `obfuscation`, `encryption` (у Trojan-Go в нём
  пароль слоя Shadowsocks), `realityShortId`, `privateKey`, `privateKeyPassphrase`, `peerPreSharedKey`,
  `dnsTunnelKey`, `dnsTunnelSeal`, `yggKey`, `knockSequence` и то, что пользователь пишет целиком и где может быть
  что угодно из этого: `customOutboundJson`, `customConfigJson`, `customJSON` (TUIC), `config`, `extraHeaders`,
  `plugin` (`nikostore/secrets.go`). Пустые поля остаются в `bean`. `CryptProtectData` с `CRYPTPROTECT_UI_FORBIDDEN`,
  без `CRYPTPROTECT_LOCAL_MACHINE`, с постоянной энтропией (`niko store secrets v1`), в контексте процесса демона:
  SYSTEM у службы, пользователь — в режиме разработки. Блоб считается один раз, когда профиль записан, а не при каждой
  перезаписи `store.json`. Профиль, чьи секреты здесь не открыть (каталог с другой машины), остаётся в списке,
  `GetProfile` отвечает `FAILED_PRECONDITION`, а блоб переписывается как был, пока профиль не сохранят заново.
  Обёртка — за интерфейсом `Sealer`: на Windows DPAPI, на Linux пока никакой (права каталога), `systemd-creds` встанет
  туда же. DPAPI проверяется на `windows-latest` (`desktop.yml`). Ссылки подписок обёрнуты так же со срезом 9
  (`link` и `fallbackLink` подписки — в `sealed` группы); ключи узлов — со
  срезом 11 (схема 4); секрет Clash API обернётся, когда его срез положит его в хранилище.
- **Linux:** файлы root 0600. Обёртка через `systemd-creds` (ключ хоста или TPM2) — решить на этапе 6.
- **TPM** (Platform Crypto Provider) дал бы неизвлекаемый ключ-обёртку, как Keystore. Ключ стука всё равно нужен
  ядру в памяти, так что это только обёртка. Не в этап 3.

### Смена схемы и копии

- В каждом файле `"schema": N`. Переходы — функции Go только вперёд, каждый с фикстурой старой схемы в тестах.
- Перед переходом файлы копируются в `backup/<N>-<дата>/`, хранятся три последние копии.
- Схема новее, чем знает демон (откат версии), — хранилище не открывается и не перезаписывается; окно говорит, что
  установлена более старая версия.
- **Сделано в срезе 4:** схема 1 первая, переходов ещё нет. Переход — функция из `migrations`
  (`nikostore/schema.go`) над полями верхнего уровня `store.json`. Копия перед ним — `backup/<N>-<ГГГГММДД-ччммсс,
  UTC>/store.json`; не удался переход — файл не тронут. Схема новее — `ErrNewerSchema`, окну `FAILED_PRECONDITION`.
  Путь проверен тестовым переходом 1→2 на фикстуре схемы 1 (`nikostore/testdata/store-schema1.json`); ту же
  фикстуру, пока схема 1 текущая, читает тест без перехода. `GetInfo.store_schema` — текущая схема тому, кого
  хранилище обслуживает; тому, кому оно откажет, — 0, как у демона без хранилища.
- **Сделано в срезе 10:** схема 3 — правила (`"rules"`, поля `RuleEntity` под именами приложения, и `"next_rule"`,
  `nikostore/rules.go`). Переход 2→3 добавляет пустой список; сама смена номера не даёт сборке схемы 2 открыть
  хранилище и при перезаписи выбросить правила. Тест — на фикстуре схемы 2, как её писала сборка среза 9
  (`nikostore/testdata/store-schema2.json`, с группой подписки), с копией в `backup/2-…`. Наборы правил — в
  `rulesets/` рядом с `store.json`: файл по SHA-256 адреса, как `RuleSetFiles.file`, и `.kinds` рядом (что нашла в
  наборе проверка: раздел 3, `UpdateRuleSets`), и `.pending` с его `.kinds` — новая версия, которая ждёт подключения.
- **Сделано в срезе 11:** схема 4 — узлы raycontrol и ключи регистраций в работе прямо в `store.json`, а не в
  отдельном `nodes.json`, как задумано выше: узел, его группа и её строки меняются одной записью (приложению для
  этого нужны ключи `stale:` между двумя базами). `"nodes"` — JSON `RayNode.toJson`, но ключ устройства, клиентские
  ключи, учётные данные строк (`links`) и DoH — в `"sealed"` рядом (DPAPI на Windows); `"pending_registrations"` —
  клиентский ключ по приглашению, запечатанный так же. У группы узла `"node"` — id узла. Переход 3→4 добавляет
  пустые списки; тест — на фикстуре схемы 3 (`nikostore/testdata/store-schema3.json`) с копией в `backup/3-…`.
- **Сделано в срезе 9:** схема 2 — у группы подписки (`"type": 1`) её подписка: `"subscription"` с полями
  `SubscriptionBean` под именами приложения и `"sealed"` с её адресами (`nikostore/subscription.go`). Переход 1→2
  настоящий: в схеме 1 групп подписок быть не могло (`SaveGroup` их отклонял), группа типа 1 без подписки становится
  обычной; сама смена номера не даёт сборке схемы 1 открыть хранилище и при перезаписи выбросить подписки. Тест —
  на той же фикстуре схемы 1, с копией в `backup/1-…`; тестовый переход прежнего теста идёт теперь поверх настоящих.

### Резервная копия и перенос с телефона (D-SET-19)

- Своя копия компьютера: `ExportBackup` даёт JSON (профили, группы, правила, настройки без секретов установки — тот
  же список, что `DataStore.installSecretKeys`), окно сохраняет файл. `ImportBackup` сначала показывает, что
  заменится.
- **Узлы raycontrol не переносятся ни с телефона, ни на телефон.** Android их в копию не кладёт
  (`RAYCONTROL_NODES` в `installSecretKeys`, `database/DataStore.kt:244-251`), ключ устройства привязан к
  устройству. Компьютер получает узел своим приглашением. Это стоит сказать в справке и на экране импорта.
- **Копия Android сейчас (версия 1)** — JSON, где каждая запись — base64 от `Parcel.marshall()`
  (`ui/BackupFragment.kt:138-168`):
  - профили и группы: `writeByteArray` от Kryo-байтов бина — разбирается легко (длина `int32` и байты);
  - правила: `@Parcelize` `RuleEntity` — строки Parcel в UTF-16, раскладка из сгенерированного кода;
  - настройки: свой `writeToParcel` у `KeyValuePair`.

  Android прямо пишет, что Parcel не для хранения: формат может меняться между версиями системы. В JVM-тестах
  `Parcel` — заглушка, фикстуры из Kotlin не получить, только с эмулятора.

  Предложение: копия версии 2 на Android — тот же JSON бинов, что в golden, правила и настройки обычным JSON.
  Компьютер читает только её, версию 1 не читает (решение 7).

## 5. Сборка конфига в Go и golden-тесты

### Шов в Kotlin

Без него Kotlin golden-входы не прогонит (раздел 1, п. 3). Предложение:

- `ConfigInput` — всё, что сборка читает: профиль и цепочка, группа, включённые правила и их профили, 46 настроек,
  решения raycontrol (узел профиля, параметры стука, скорости Brutal, Yggdrasil через узел, резолвер DNS-туннеля,
  устройства lan-v1), какие наборы правил скачаны, платформа;
- `ConfigInput.fromApp()` собирает его из `DataStore`, Room и `Ray*` — так же, как сейчас;
- `buildConfig(input)` — чистая функция. Заметки (`notes`) и предупреждения (сейчас `Toast`) — в результат, их
  применяет вызывающий;
- сборщики исходящих и `applyNikoParams` получают нужные настройки параметром.

Правка механическая, но это 1759 строк, которые меняются чаще всего: 77 коммитов за месяц до 2026-11-17. Делать
короткими коммитами без изменения логики и проверять e2e на эмуляторе (`ci.yml`, узел raycontrol на стенде). Та же
`ConfigInput` — спецификация входов сборщика Go.

### Фикстуры

```
shared/golden/
  links/<имя>.txt           ссылка, sn:// или текст из нескольких строк
  links/<имя>.json          бины после initializeDefaultValues, имена полей Kotlin (Gson)
  subscriptions/<имя>.*     тело и заголовки ответа → бины и userinfo
  raycontrol/<имя>.*        payload подписки узла → профили (RaySubscription.parse), векторы RCINV2
  outbounds/<имя>.json      бин → исходящий ядра
  config/<случай>/input.json     ConfigInput
  config/<случай>/android.json   конфиг от Kotlin
  config/<случай>/windows.json   конфиг компьютера: только Go, проверяется ревью
  DIVERGENCES               известные расхождения: случай и причина
```

- Ожидаемое пишет Kotlin: `app/src/test/java/io/niko/golden/*` с флагом обновления переписывает файлы, без флага
  сверяет. Go читает те же файлы (`libcore/nikofmt/golden_test.go` и др.) и сверяет свой вывод.
- Входы для `links/` и `raycontrol/` — то, что реально раздают узлы: `internal/sub/conformance_test.go` raycontrol
  перечисляет все виды ссылок, а `app/src/test/resources/raycontrol/subscription-v0.11.1.json` уже есть. Векторы
  RCINV2 — из `raycontrol/Rcinv2Test.kt` (они же у raycontrol `TestInvite2Vectors`).
- Kryo в JVM работает (`fmt/LinkParsersTest.kt` пишет и читает бины), поэтому фикстуры `sn://` Kotlin делает сам.
- **Сделано в срезе 11:** `raycontrol/invites/<имя>.txt` → `<имя>.json` (приглашение или пакет устройства, как их
  хранит приложение, или его слова отказа; 38 случаев: векторы RCINV2 и RCINV3 из спецификации, rcinv1 и rcdev1 с
  выдуманными ключами) и `raycontrol/payloads/<случай>/` (`payload.json`, `node.json` → `result.json`: строки с
  ключами, бинами и учётными данными, DoH, что берёт запись узла, следующая загрузка; 5 случаев), пишет
  `RaycontrolGoldenTest`. `config/node-*` — 7 конфигов со строками узла: `input.json` с `nodes` (JSON
  `RayNode.toJson`), `ConfigGoldenTest` подаёт их через `ConfigRay` приложения без данных сети; и снимок
  `desktop-node-vpn`. Kotlin и Go совпадают.

### Как сравнивать

- Бины: JSON по смыслу (числа как числа, порядок ключей не важен).
- Конфиги: обе стороны прогоняются через парсер опций закреплённого ядра (`option.Options.UnmarshalJSONContext` с
  реестрами Niko, как `libcore/config_check_test.go`), затем снова в JSON, и сравниваются они. Так не мешают
  порядок полей и явно записанные значения по умолчанию (Kotlin пишет `false` и `0`, структуры Go их опускают), но
  ловится всё, на что ядро действительно реагирует. Заодно каждый ожидаемый конфиг — рабочий конфиг этого ядра.
- Отличия платформ: Kotlin делает только Android (TUN через `VpnService`, правила по пакетам). Сравнение
  Go = Kotlin — для `platform: android`. Что только у компьютера (TUN с `auto_route` и `strict_route`, режим прокси,
  правила по `process_path`), проверяют снимки `windows.json`, одобренные на ревью.

### CI

- Новая задача `golden` в одном workflow: `./gradlew app:testOssReleaseUnitTest --tests 'io.niko.golden.*'` и
  `go test` пакетов Go с фикстурами. Запуск по путям: `shared/golden/**`, `fmt/**`, `raycontrol/**`, `group/**`,
  `database/**`, `libcore/**`, закреплённое ядро.
- На проверку Go в `build.yml` полагаться нельзя: тесты `libcore` там идут только при промахе кэша, а ключ кэша
  строится из `buildScript`, `libcore` и `SingBoxOptions.java` (`.github/workflows/build.yml:35-40`). Правка Kotlin с
  новыми фикстурами Go там не перепроверит.
- `desktop.yml` прогоняет те же тесты Go на Windows.
- Правка Kotlin, меняющая вывод, обновляет фикстуры в том же PR. Go тогда падает, пока его не догонят, или случай
  явно попадает в `DIVERGENCES` с причиной.

### Один сборщик в итоге

Два сборщика навсегда — это каждая правка конфига дважды. При 77 коммитах в месяц в `ConfigBuilder.kt` golden будет
краснеть постоянно. Варианты:

- **А. Два сборщика и golden навсегда.** Android не трогаем. Цена — двойная работа без конца и расхождения, которые
  golden ловит только на заведённых случаях.
- **Б. Go — единственный сборщик, Android зовёт его через `libcore`** (`Libcore.buildConfig(inputJSON)`). Kotlin
  собирает `ConfigInput` и применяет заметки.
  - За: одна логика; типы и проверка ядра прямо при сборке; не нужны `SingBoxOptions.java` (5632 строки) и
    `options_drift_test.go`; телефон и компьютер ведут себя одинаково.
  - Против: риск для главного продукта; Android-части (адреса `VpnService`, пакеты приложений, slipstream, ключи
    Yggdrasil) надо выразить данными; решения raycontrol до этапа 4 живут в Kotlin и пересекают границу JSON при
    каждой сборке (сборка редкая, это дёшево); правка сборщика требует пересборки `libcore` — цикл разработки
    Android медленнее; ошибки через gomobile беднее.
  - Как снизить риск: «теневой» режим. Android собирает Kotlin'ом, в отладочной сборке и в e2e собирает ещё и Go,
    сравнивает тем же способом, что golden, и пишет расхождения в журнал. Потом флаг переключает на Go. Потом
    сборщик Kotlin удаляется, фикстуры остаются регрессионными тестами Go.
- **В. Один сборщик на Kotlin** — на компьютере нет JVM, и Kotlin/Native этот код не возьмёт. Отпадает.

Решение 2: Б через теневой режим, переключение, только если Go не хуже. Шов из этого раздела нужен в обоих вариантах.

## 6. Упаковка: `nikod`

### Что вынести из `package main` в форке

- Во всех файлах `experimental/boxdd` поменять `package main` на `package boxdd` (по строке на файл). `main()` — в
  новый `cmd/boxdd/main.go` в корне форка, рядом с `cmd/sing-box`, чтобы `boxdd` апстрима собирался как раньше.
  `go_package` в `desktop_service.proto` — на `;boxdd`, перегенерировать `*.pb.go`. **Сделано в форке `1b576e4`.**
- Дифф при слиянии с апстримом: конфликты почти только в строке `package` у новых файлов апстрима, и они видны
  сразу — сборка падает. Перенос файлов в другой каталог дал бы больше конфликтов: так не делаем.
- `desktop.yml` собирает `./cmd/boxdd` форка и `libcore/cmd/nikod`; `tool/dev.dart` запускает тот демон, путь к
  которому ему дали (`--daemon`).

### Какие крючки нужны (около 150–250 новых строк в форке)

- `boxdd.Main(Options)`: корневая команда cobra (`run`, `service`, `worker`, `version`) с параметрами:
  - имена: служба, отображаемое имя, файлы демона и окна, канал, каталог по умолчанию, префикс действий polkit —
    **сделано** (`Options.Names`, срез 14; `experimental/boxdd/names.go` форка): ещё сокет на Linux, префикс каналов
    worker'а и имя продукта обновления. Пустое поле — имя апстрима, `cmd/boxdd` собирается с прежними. Канал вне
    `\\.\pipe\ProtectedPrefix\Administrators\` и имена с разделителями пути `Main` не принимает;
  - дополнительные службы gRPC.
- Интерфейс дополнительной службы: зарегистрироваться на `grpc.Server`; сказать политику своих методов
  (`caller` — любой проверенный пользователь, свои данные; `owner` — только владелец); дать конфиг при
  восстановлении и `ReloadService`; закрыться.
- Host для службы:
  - личность вызвавшего из контекста (`peerIdentityFromContext`) — **сделано** (`Host.Caller`, срез 14);
  - каталог пользователя — **сделано** (`Host.UserDirectory`, срез 14; раздел 3, «Кто вызвал»);
  - «запустить конфиг от имени вызвавшего» с логикой владельца из `StartService`;
  - `StartedService`;
  - монитор интерфейсов для `Control`.
- `(*daemon.Instance).Context()` — для `RouteTest`, `ExitAddress`, `DohCheck`, `NaiveDatagramState`.
- Крючок в журнал ядра для скрытия секретов (BG-10).
- `--listen` — только `127.0.0.1:<порт>`, проверка в коде (обещано в `docs/design/desktop.md:149`) — **сделано**
  (срез 14, `validateListenAddress` форка): `127.0.0.1` или `::1` с портом, всё остальное — отказ до запуска; CI
  `desktop.yml` проверяет отказ `0.0.0.0` и `localhost`.

`libcore/cmd/nikod/main.go` — это `boxdd.Main` с именами Niko и `nikoservice`. Один файл — и демон, и worker, как
требует `boxdd`.

### Имена

Сменить вторым PR после выноса в пакет, до первой публичной сборки: служба `niko-daemon` и отображаемое имя «Niko»,
канал `\\.\pipe\ProtectedPrefix\Administrators\niko`, каталог `C:\ProgramData\Niko`, файлы `niko.exe` (окно) и
`resources\daemon\niko-daemon.exe`, действия polkit Niko. Так Niko и «sing-box for desktop» уживаются на одной
машине. Встроенное обновление (`update_windows.go`, NSIS с именем продукта `sing-box`) — этап 5, но параметр туда
же.

**Сделано (срез 14, `libcore/cmd/nikod/main.go`):** всё перечисленное, каналы worker'а `\\.\pipe\niko-worker.*`,
действия polkit `io.niko.daemon.take-over-service` и `io.niko.daemon.set-insecure-mode` (файла политики polkit пока
нет — он ставится с установщиком, этап 5), продукт обновления `Niko`. Linux: рабочий каталог `/var/lib/niko` (0700,
root), сокет — вне его, `/run/niko/niko.sock` (каталог 0755, сокет 0666): демон создаёт `/run/niko` и от root
принимает его, только если писать туда может лишь root. `nikoctl` по умолчанию ходит туда же; если там никого, а
есть сокет тестовой сборки до смены имён (`/var/lib/sing-box-daemon/sing-box-daemon.sock`, `/run/sing-box-daemon.sock`),
говорит об этом. Окно собирается как `niko.exe` (Windows) и `niko` (Linux). Хранилища тестовых сборок в
`…/sing-box-daemon/users/` новый демон не видит: переносить нечего, публичных сборок не было.

### Служба Windows и права

Так `boxdd` делает уже сейчас:

- служба — LocalSystem, автозапуск, зависит от `Tcpip`, перезапуск через 5 с три раза, SID службы unrestricted
  (`cmd_service_windows.go:157-200`);
- `service install` требует администратора: его вызывает установщик (этап 5) или окно через UAC (D-STATE-SVC);
- на каталог установки ставится DACL: SYSTEM и администраторы — полный доступ, прошедшие проверку — чтение и
  запуск (`security_windows.go`);
- канал под `ProtectedPrefix\Administrators`: чужой процесс без прав не займёт имя раньше демона;
- окно и worker работают без повышения. Worker проверяет, что его родитель — установленное окно, и пересылает
  окну проверенное соединение с демоном (`cmd_worker_windows.go`).

Что из этого следует для `NikoService`:

- всё работает как SYSTEM: сеть без прокси пользователя, файлы — только в каталоге пользователя демона, разбор
  чужих подписок — в процессе с наибольшими правами (Go без небезопасной памяти, но пределы размера обязательны);
- служба работает до входа пользователя: обновление подписок по расписанию идёт без окна; ключи DPAPI в контексте
  SYSTEM доступны и при загрузке (у ключа пользователя так не вышло бы);
- `HandleSessionChange` в демоне уже есть: при выходе владельца из системы фоновую работу можно приостановить.

### Транспорт окна в релизе: (а) или (в)

Выбор назначен на этап 3 (`docs/design/desktop.md:163-187`). Что известно:

- (а) свой транспорт для `grpc` в Dart: у пакета есть `ClientTransportConnectorChannel` и абстрактный
  `ClientTransportConnector`, то есть свой поток вместо сокета. Канал Windows придётся открывать через FFI
  (`CreateFile`, перекрывающийся ввод-вывод в отдельном изоляте). Работы больше, но проверка клиента в форке не
  меняется.
- (в) AF_UNIX между окном и worker'ом: в Dart работает и на Windows (проверено на этапе 2b), `grpc` умеет
  `InternetAddressType.unix` сам. Обязательные условия, без которых (в) брать нельзя:
  - файл сокета лежит в каталоге пользователя с DACL только на него (не в `ProgramData`, не в общем `Temp`); путь
    задаёт окно и передаёт его worker'у при запуске;
  - окно проверяет, что на другом конце его собственный дочерний worker: по `SIO_AF_UNIX_GETPEERPID` на стороне
    клиента (PID совпадает с PID процесса, который окно запустило) и по владельцу файла сокета. Иначе процесс другого
    пользователя, заранее создавший сокет там, где писать может каждый, получит от окна приглашение с PIN или
    подписки;
  - worker со своей стороны берёт PID клиента через `SIO_AF_UNIX_GETPEERPID`. Известная странность:
  вызов возвращает верный PID, но сообщает длину ответа 0 (WSL #4676, Windows 10 1903–2004, исправления не видно;
  GLib помечает это «Windows bug»). Код должен брать PID и не верить длине. Подмены PID worker не боится: он держит
  открытый дескриптор родителя, и PID не переиспользуется, пока тот жив. Меняется только звено «окно — worker»
  внутри одного пользователя; «worker — демон» остаётся каналом с проверкой подписи.

Предложение: короткая проба (в) в CI на `windows-latest` (слушатель Go на AF_UNIX, клиент Dart, сверка PID через
`SIO_AF_UNIX_GETPEERPID` с обеих сторон). Прошла — (в) с отдельным ревью безопасности и условиями выше; нет — (а).
(б) остаётся запасным, как и сейчас. **Это отходит от `docs/design/desktop.md`**, где предпочтительным назван (а):
(в) проще (без FFI и своего транспорта), но проверка клиента переезжает в правку форка, а сервер окну надо
проверять самому. **Владелец выбрал (в) после пробы, (а) — если проба не пройдёт** (решение 8); README поправлен.

**Сделано (срез 14).** Проба прошла на `windows-latest` и Linux (arngory/niko-desktop#6: слушатель Go на AF_UNIX,
клиент Dart, `SIO_AF_UNIX_GETPEERPID`, взаимный HMAC). Взамен проверки PID на стороне окна (её в Dart нет без FFI)
окно доказывает себе, что на другом конце его worker, секретом: только дочерний процесс получил его в stdin.

- Форк: `worker --daemon-relay-unix-socket <путь> --parent-pid <PID>` (`worker_unix_relay_windows.go`) — единственная
  конечная точка worker'а. Родитель проверяется как для каналов; секрет (32 байта) — из stdin; каталог сокета —
  настоящий каталог пользователя, DACL защищён и только его (и владельца новых файлов, если токен повышен); чужой
  файл на месте сокета не трогается, старый сокет удаляется, длинный путь — в коротком виде 8.3; владелец сокета
  проверяется. Соединение — только от PID родителя и только после обмена: nonce окна; nonce worker'а и его MAC; MAC
  окна (HMAC-SHA256 секрета по обоим nonce, у каждой стороны свой домен). Дальше — тот же `windowsWorkerDaemonRelay`,
  что и для `--daemon-relay-socket`: демон проверяет worker и окно по подписи и раскладке, как раньше, и принимает
  командную строку worker'а этого вида (путь абсолютный, PID родителя — его). Worker останавливается, когда
  закрыт stdin или вышел родитель.
- Окно (`lib/daemon/release.dart` в arngory/niko-desktop): без `NIKO_DEV` на Linux — сокет `/run/niko/niko.sock`,
  на Windows — worker из `<каталог окна>\resources\daemon\niko-daemon.exe`, сокет в `%LOCALAPPDATA%\Niko\run`,
  перезапуск worker'а при следующем соединении, если он вышел. `niko --check-daemon` — проверка без окна.
- CI окна: релизная сборка против `nikod`, установленного службой на `windows-latest` (раскладка в Program Files,
  `niko.exe` и `niko-daemon.exe` подписаны одним самоподписанным сертификатом прогона, `service install` от
  администратора раннера; копия окна вне установки получает отказ), и против `nikod` от root на Linux.
- Ревью безопасности — по PR форка и окна (срез 14).

### CI

- `desktop.yml` собирает `nikod.exe` (amd64, arm64) и `nikod` для Linux рядом с `boxdd` (пока он нужен).
- Тест окна с настоящим демоном (`test/real_daemon_test.dart`) идёт против `nikod`: переменная `NIKO_DAEMON`
  вместо `NIKO_BOXDD`.
- `test` на Windows добавляет новые пакеты Go.

### Где живёт окно (с 2026-11-23)

Решение владельца от 2026-11-23 ([решения](../decisions.md)): после среза 11 окно на Flutter, его сборки архивом и
их CI ушли в свой репозиторий, [arngory/niko-desktop](https://github.com/arngory/niko-desktop) (публичный, с историей:
`git subtree split` каталога `desktop/` на `c51d3b0`). Здесь остались демон и его Go (`libcore/cmd/nikod`,
`nikoservice`, `nikostore`, `nikoconf`, `nikofmt`, `nikosub`, `nikoray`, `ruleset`) и общий слой `shared/` (proto,
токены, значки, golden) — рядом с Kotlin, с которым их сверяют.

- Окно пинит `niko` по коммиту его `main` в `.github/niko.env`. CI окна (`ci.yml` там) кладёт Niko на этом коммите
  рядом с собой (`niko/`, ядро на пине Niko — `sing-box/`), собирает там `nikod` и `boxdd` теми же тегами и флагами,
  что `desktop.yml` здесь, и проверяет: Dart из `shared/proto` (`tool/gen_proto.sh --check`), тему, шрифты и значки
  окна (`shared/tool/gen_tokens.py` и `gen_icons.py` с `--desktop <checkout окна>`), анализ, тесты и снимки экранов,
  тест окна с настоящим `nikod` на Windows и Linux, режим VPN и системный прокси на Windows, сборки окна.
- Здесь `desktop.yml` — сторона демона: `nikod`, `boxdd` и ядро для Windows amd64/arm64 и Linux (артефакт
  `desktop-windows` — для ручной проверки коммита; окно собирает свои из своего пина), Go на Windows, сгенерированный
  Go (`gen_proto_go.sh --check`). Без `--desktop` генераторы `shared/tool` файлы окна не трогают. Шрифты Geist
  теперь берутся из `app/src/main/res/font`, у окна — их копии.
- Срез, который трогает обе стороны: сначала PR здесь (proto, служба, golden, генераторы), после его слияния — PR в
  niko-desktop, который ставит новый коммит `main` в `.github/niko.env` и делает сторону окна. Пока пин не сдвинут,
  окно собирается и проверяется против прежнего коммита, так что PR здесь окно не ломает. Проверить окно против PR
  здесь до слияния можно ручным запуском `ci.yml` окна с коммитом этого PR (вход `niko`).

## 7. Нарезка

Каждый срез сливается сам и сам проверяется в CI.

| № | Срез | Что даёт | Чем проверяет CI |
|---|---|---|---|
| 1 | `nikod`: `boxdd` как пакет, пустой `NikoService` с `GetInfo` и `RouteTest` — **сделано 2026-11-17** (форк: `boxdd` пакетом с политиками методов, `Instance.Hold`; `RouteTest` вне блокировки демона, ABORTED после остановки ядра; тест окна против `nikod` на Windows и Linux) | основа всего; D-CHECK-03…05 на стороне демона | тест окна с настоящим `nikod` на Windows и Linux; тест политики авторизатора в форке |
| 2 | Каркас golden и ссылки узлов: naive, Hysteria2, VLESS REALITY и XHTTP с параметрами Niko (`nikofmt`) — **сделано 2026-11-19** (22 ссылки в `shared/golden/links`, `null` — ссылка, которую приложение отбрасывает; Go разбирает URL как OkHttp и `java.net.URI`, с причудами парсеров; хост не ASCII Go отвергает, Kotlin переводит в punycode) | первые профили в Go | задача `golden`: Kotlin пишет и сверяет, Go сверяет |
| 3 | Остальные ссылки и `sn://` (Kryo) — **сделано 2026-11-21** (ещё 97 ссылок: ss, socks, http(s), VMess во всех формах, Trojan, Trojan-Go, mieru, Hysteria 1, TUIC, AnyTLS, `sn://` всех типов, кроме `neko`; base64 — как у Android, JSON v2rayN — как у Gson; целые Kryo 5 — little-endian; ссылки подписок Go отличает от отброшенных) | весь D-ADD-03 для ссылок | `golden` |
| 4 | `nikostore`, CRUD, `Watch`, `Recognize`/`Import` для ссылок — **сделано 2026-11-21** (`store.json`: группы и профили с бинами, атомарная запись, один писатель; секретные поля под DPAPI на Windows за интерфейсом `Sealer`, на Linux — права 0700/0600; схема 1, переходы вперёд с копией в `backup/`, путь проверен тестовым переходом; `Watch` с номером на пользователя и `reset` после пропуска; `Import` задачей, итог и в `Watch`; ссылка подписки распознаётся, импорт — `UNIMPLEMENTED` до среза 9; `nikofmt.ParseText` как `parseProxies`. Осталось: хранилище работает только в режиме разработки, пока форк не назовёт службе вызвавшего (раздел 3); правил, `state.json` и обёртки секретов на Linux нет) | профили живут в службе | тесты Go: хранилище, переходы схемы, gRPC через `bufconn`; тест окна: импорт ссылки виден через `Watch` |
| 5 | Окно: список профилей, экран добавления (D-ADD-02…04, -07, -08), выбор (D-MAIN-07, -10, -11), «поделиться» (D-PROFILE-07). **5а сделано 2026-11-21**: раздел «Узлы» (группы, профили группы, выбор нажатием), `Select`/`GetSelected` и `state.json` в службе, SELECTED в `Watch`, API 3. **5б сделано 2026-11-21**: экран добавления по ссылке (`Recognize` до записи, импорт в показанную группу, подписка — «придёт позже»), удаление с «Вернуть» на прежнее место и с прежним выбором. **5в сделано 2026-11-21**: «поделиться» — ссылка профиля как её пишет приложение (`nikofmt.ShareLink`: `toUri` каждого типа на копии OkHttp `HttpUrl.Builder`, для остальных `sn://` с Kryo; эталоны `<name>.share` из Kotlin, все 100 совпадают, `sn://` — по байтам Kryo), `ShareProfile` в службе (API 4), в окне — «Скопировать ссылку» в строке профиля | первое, что видит пользователь | тесты виджетов и снимки; тест с настоящим `nikod` |
| 6 | Шов `ConfigInput` в Kotlin, без изменения логики — **сделано 2026-11-21** (`fmt/ConfigInput.kt`: `buildConfig(input)` читает только вход — настройки сборки данными, `ConfigSettings` (секреты отдельно, в журнал не попадают), хранилище `ConfigStore`, решения raycontrol `ConfigRay` и то, что знает только телефон, `ConfigDevice`: порты, приложения, Private DNS, плагины, часы, предупреждения вместо `Toast`; `ConfigInput.fromApp` собирает его как раньше; сборщики исходящих получают «разрешать небезопасные» параметром. Осталось: файлы наборов правил — по каталогу `RuleSetFiles`, заметки raycontrol — вызовами `ConfigRay`, а не в результат) | Kotlin может прогнать golden-конфиги | unit-тесты Android; e2e на эмуляторе с узлом |
| 7 | Исходящие и конфиг одного профиля без адаптивного raycontrol (`nikoconf`), `Connect`. **7а сделано 2026-11-21**: исходящие (`nikoconf.Outbound`: сборщики каждого типа как в приложении, с их причудами; эталоны `shared/golden/outbounds/<name>.json` пишет Kotlin — `buildSingBoxOutbound` бина каждой ссылки, кроме профилей с плагином; все 97 совпадают по смыслу). **7б сделано 2026-11-21**: конфиг одного профиля без raycontrol (`nikoconf.Build(Input)`: вход как `ConfigInput`, устройство интерфейсом; эталоны `shared/golden/config/<случай>`: `input.json` пишется руками, `android.json`, `warnings.json` и `error.txt` пишет Kotlin; все 29 совпадают, порядок `HashSet` JVM повторён). Вне сборщика Go пока: профили с плагином, slipstream, цепочки (`ChainBean`), ShadowTLS и всё, что требует узла raycontrol. **7в сделано 2026-11-21**: `Connect` в `nikod` (API 5): профиль хранилища (0 — выбранный) с его группой собирает `nikoconf.Build`, ядро запускает `Host.StartService` форка — то же тело, что у `DesktopService.StartService` без параметров запуска (проверка владельца, конфиг и параметры — на следующий запуск демона); политика вызова `PolicyCaller`, владельца проверяет сам запуск. Настройки — значения приложения по умолчанию, но в режиме прокси: локальный прокси 127.0.0.1:2080 без входа, TUN нет; устройство — свободные порты от системы и часы. Ошибки: ничего не выбрано — `FAILED_PRECONDITION`, сборка не прошла — `INVALID_ARGUMENT`, профиль с плагином — `UNIMPLEMENTED`, служба чужая — `PERMISSION_DENIED`. В окне — `Daemon.connect`, кнопки пока нет. Осталось срезу 8: TUN и режим VPN; свои настройки компьютера вместо значений приложения (порт, вход, DNS) — срез 13 (сделано раньше, см. его строку) | подключение к сохранённому профилю | `golden` (исходящие, конфиги, круг через ядро); тест с `nikod`: профиль `socks5://` к SOCKS-серверу самого теста, запрос через локальный прокси доходит до HTTP-сервера теста через этот SOCKS-сервер |
| 8 | Части только компьютера: TUN, режим прокси (D-NAV-02), программы (D-RULES-02, -06), локальная сеть (D-SET-16), DNS (D-SET-18). **8а сделано 2026-11-21**: `nikoconf` собирает конфиг компьютера (`Input.Platform`: `android` по умолчанию, `windows`, `linux`; `nikoconf/desktop.go`), вывод Android не изменился — все 29 `android.json` совпадают. VPN: TUN `Niko` на Windows, `niko0` на Linux, `auto_route` и `strict_route`, адреса, MTU и стек — как у телефона; без `protect_path` и стража `tun0` (`package_name`), это `VpnService`. Свои соединения ядра мимо TUN ведёт `auto_detect_interface`, и сокеты клиента masterdnsvpn тоже: с ядра `cbb34985` они получают привязку диалера ядра (`embed.Options.Control`). До того его резолверы TUN исключал из маршрутов (`route_exclude_address`), а на Linux режим VPN с masterdns был закрыт. Прокси: mixed и системный прокси по настройке компьютера `systemProxy` (в 8а — `set_system_proxy` у mixed, по умолчанию выключен; в 8б — от имени владельца, см. ниже). Правила по программам (`Rule.programs`: имя — `process_name`, путь — `process_path`, то и другое — одним `process_path_regex`, ведь поля правила ядра складываются по «и»); правило с одними пакетами компьютер пропускает с предупреждением «rule needs Android», на Android `programs` не читаются. D-SET-16 — `bypassLanInCore`: сеть самого компьютера и так идёт мимо TUN по более узким маршрутам (Windows) и главной таблице (Linux), правило ведёт напрямую остальные частные адреса. D-SET-18 — те же настройки: `local` на компьютере — DNS системы (серверы интерфейсов, кроме TUN), запрос — диалером ядра. Снимки: 7 случаев приложения (`windows.json`, `windows-warnings.json`) и 5 своих (в 8б ещё 2) (`desktop-*`, `platform` во входе; тест Kotlin их пропускает), каждый читает парсер опций ядра с реестрами демона. `Connect` берёт режим из запроса (`ConnectRequest.mode`, API 6, в окне `Daemon.connect(mode:)`), платформу — из `runtime.GOOS`; по умолчанию режим прокси. **8б: окно и тест VPN сделаны 2026-11-22**: выбор режима — на главной (переключатель под статусом, где кнопка без `--config` подключает выбранный профиль службы, API ≥ 7) и в настройках; кнопка зовёт `Connect` в выбранном режиме, смена режима при работающем ядре запускает его в новом режиме. Программы через Niko (D-RULES-06) — настройки компьютера, как приложения через VPN на телефоне: `programsMode` (0 — все, 1 — только выбранные, 2 — кроме выбранных) и `programs` (строка — имя или полный путь), API 8, в окне — раздел «Программы» настроек; сборка ставит правило по программам (`Rule.programs`) первым, перед правилами пользователя: при «Только выбранные» — через узел, а `route.final` — `bypass` и `dns.final` — `dns-direct`, при «Кроме выбранных» — напрямую. Снимки `desktop-programs-only` (Windows, VPN) и `desktop-programs-except` (Linux, прокси). Тест режима VPN: `nikod` на `windows-latest` (`NIKO_VPN_TEST=1`) поднимает TUN, запрос к адресу TEST-NET-3 приходит на SOCKS-сервер профиля; программа самого теста — единственная через Niko, затем исключённая; системный прокси раннера сверяется до, во время и после. **Системный прокси от имени владельца (8б, вариант (а) владельца, 2026-11-22)**: у `Host.StartService` форка параметр системного прокси (адрес, порт, исключения — исключения только на Windows), он хранится в стартовых опциях и после перезапуска демона ставится снова. После запуска ядра демон ставит его через свою платформу, как `tun.platform.http_proxy`: от имени владельца (олицетворение на Windows, `executeAsOwner` на Linux), его же переключает `ManagedService.SetSystemProxyEnabled`, снимают остановка и `ResetPlatformOptions`, переносит смена сессии. Перед включением демон сохраняет свои настройки прокси пользователя (значения WinINet в HKCU: `ProxyEnable`, `ProxyServer`, `ProxyOverride`, `AutoConfigURL`, `Connections\DefaultConnectionSettings`) в файле рядом со стартовыми опциями, при выключении и остановке возвращает их в точности (после сброса апстрима) и сообщает WinINet; сбой с включённым прокси их не теряет, а где сохранённых нет — только сброс апстрима. Если поставить не вышло, ядро закрывается, как при отказе в конфиге (запуск, перезагрузка, восстановление); рядом с TUN, у которого есть `platform.http_proxy`, — `INVALID_ARGUMENT`. Тест форка `TestNekoSystemProxy` проверяет вызовы платформы на поддельной платформе, в CI — на Windows. `nikoconf` больше не ставит `set_system_proxy` у mixed: системный прокси идёт рядом с конфигом (`Result.SystemProxy`, снимок `<platform>-system-proxy.json`), `Connect` передаёт его демону. `systemProxy` по умолчанию включён на Windows и выключен на Linux. **Системный прокси и вход (2026-12-10)**: при доступе из сети и без пароля пользователя локальный порт открыт для сети и просит только вход приложения (запечатанный пароль, который не знает ни одна программа), и системный прокси на нём не работал; теперь в этом случае (и только в нём: режим прокси на компьютере, системный прокси включён, `allowAccess`, `mixedPassword` пуст) сборка добавляет второй вход `system-proxy-in` — mixed на 127.0.0.1, без входа, на свободном порту, который даёт устройство (`Device.Port`, у демона — порт от системы; в снимках — `FixedDevice`, 20000), и `Result.SystemProxy` указывает на него, а порт пользователя остаётся прежним. Нет свободного порта — сборка не удаётся («no free local port for the system proxy»), системный прокси не ставится на порт, которому нужен вход, которого ни у кого нет. С паролем пользователя (с доступом из сети и без) порта без входа не появляется: системный прокси на порту пользователя, браузер просит его вход; без доступа и без пароля ничего не меняется. Правила, называющие `mixed-in` (sniff, resolve, честное соединение, resolve проброса), называют и `system-proxy-in`; страж доступа из сети его не называет — на 127.0.0.1 другое устройство не придёт. Снимки: `lan-access-proxy-no-password` (`windows*.json`), `desktop-linux-proxy-lan-access`, `desktop-proxy-system-proxy-login`; `android.json` не менялись. Тест на `windows-latest` включает прокси через `nikod`, читает значения WinINet в HKCU, выключает и сверяет с прежними; прежние значения раннера сохраняются до шага и возвращаются после него в любом случае. Запросы самого `nikod` (подписки, регистрация: срезы 9 и 11) `auto_detect_interface` не покрывает, см. раздел 8 | VPN на компьютере | снимки `windows.json` и `linux.json` (`TestDesktopSnapshots`, `NIKO_GOLDEN_UPDATE=1` переписывает); тест системного прокси с `SetSystemProxyEnabled` на `windows-latest`; `TestNekoSystemProxy` в форке |
| 9 | Обычные подписки (`nikosub`), D-SUB-01…04, обновление по времени — **сделано 2026-11-22** (`nikosub.Parse` — `RawUpdater.parseRaw`: Clash YAML по SnakeYAML 1.33 — его шаблоны неявных типов из jar (`yes`, `0777`, `1:30`), ключи слияния, последнее значение повторного ключа, пределы псевдонимов и вложенности, `!str`; WireGuard `.conf` как его читает ini4j — все `[Peer]` одна секция, то есть профиль из последних значений; JSON через org.json платформы (Hysteria 1, Shadowsocks, SIP008, Trojan-Go с его причудами, `outbounds` sing-box своими конфигами); base64 ссылок; ссылки — `nikofmt.ParseText`. `Prepare` и `Merge` — слияние `doUpdate`: полный конфиг отброшен, имена с « (1)», дедупликация по адресу+порту+классу (1.2.3.4:443 и 1.2.3.44:43 — один сервер), сопоставление по имени, свои настройки профиля сохраняются; порядок — с причудой приложения: изменённый профиль сохраняет старый номер. Профиль — то, что хранилище приложения вернёт из Kryo: в `nikofmt` Kryo всех бинов (`KryoClone`, `KryoEqual` без имени, как `equals`), бин с `null`, который приложение распаковывает (одиночный JSON Shadowsocks или Hysteria 1), валит обновление, как у приложения. Заголовки: `subscription-userinfo`, `profile-title` (и `base64:`), `content-disposition`, `announce`, `profile-update-interval` при первом обновлении, отказ панели HWID, переезд `new-url`/`new-domain` и запасной `fallback-url`; `forceResolve` с перевёрнутым порядком адресов приложения. Шов Kotlin: слияние и заголовки — `group/SubscriptionMerge.kt` без базы, `doUpdate` зовёт его. `golden`: 26 случаев `shared/golden/subscriptions/<случай>/` (тело и заголовки ответа, группа и её профили → `result.json` или `error.txt` от Kotlin), все совпадают; JSON своих конфигов сравнивается по смыслу — JSON-java в JVM пишет имена в порядке хеша, org.json платформы и Go — в своём, а с текстом меняется и хеш в имени «Custom N» (его Go сверяет по тексту Kotlin). Служба и окно — раздел 3, «Как сделано в срезе 9»; хранилище — схема 2, раздел 4. Окно: у группы подписки — трафик, срок, время обновления, объявление и «Обновить»; ссылка подписки на экране добавления создаёт группу подписки. Осталось: заголовки устройства для панелей HWID (`sendHwid`: нет секрета установки на компьютере, поле хранится, заголовки не уходят); подтверждение обновления по http:// и «только при подключении» вручную (приложение спрашивает, служба обновляет); в окне — настройки подписки (D-SUB-08), удаление группы (D-SUB-04), «Обновить все» (D-SUB-07) — в API есть; импорт файла YAML и `.conf` (D-ADD-09); `sn://subscription` с группой; частичная запись приложения, когда Kryo падает посреди слияния, не повторяется — служба не пишет ничего) | подписки провайдеров | `golden` подписок; тест Go с локальным HTTP-сервером (`nikoservice/subscriptions_test.go`) |
| 10 | Правила, пресет «Россия», наборы правил (D-RULES-01, -03, -05, D-SET-08, BG-09, D-CHECK-06) — **сделано 2026-11-23** (сборка: правила в `nikoconf` уже были со среза 7б — домены, IP, порты, сеть, источник, протокол, выход, DNS-правила, порядок, «вкл.», «Обход DPI» у прямого правила, программы компьютера; теперь и наборы, которые скачивает приложение (`srs:`): скачанный — локальный набор по своему файлу (`nikoconf.RuleSets`, имя файла — `RuleSetFiles.file`), DNS-правило берёт набор по тому, что в нём нашла проверка: есть домены и нет `NotForDNS` (правила с подсетями без доменов или по `query_type` — раздел 3, `UpdateRuleSets`); набор, чей файл не прочитан (экспорт набора, которого здесь нет), в DNS-правило не идёт, правило маршрута его берёт — так с arngory/niko#272, в срезе 10 набор с доменами шёл в DNS-правило при любой раскладке, а без сведений — по имени; удалённый набор `rule-set:https://…` теперь качает и проверяет служба (приложение) в тот же `rulesets/`, как `srs:`: скачанный — локальный набор по своему файлу, в DNS-правило — по проверке; ещё не скачанный — удалённый набор ядра, как раньше, для правила маршрута, но не в DNS-правиле, и он в `MissingRuleSets`; `rule-set:http://…` — удалённый набор ядра, вне DNS-правил; правило «напрямую» пресета ждёт, пока не скачаны все списки правила заблокированного; `Result.MissingRuleSets` — `missingInConfig` приложения. На компьютере нет geo-ассетов приложения: `geosite:` и `geoip:` (кроме `geoip:private`) он пропускает как нескачанные, с предупреждением «rule needs geo assets». Пресет — `nikoconf.RussiaPreset` и `IsRussia`, как `RoutePresets`. `golden`: `ConfigGoldenTest` читает `rule_sets` во входе (файл и `.kinds` в каталоге теста, пути конфига — `/golden/rule-sets`); 4 новых случая — пресет ждёт списков, всё скачано (наборы каждого вида, JSON-набор, набор по http, отсутствующий, IP-набор среди доменов, «Обход DPI» на правиле «напрямую»), скачано частично, экспорт со сведениями о наборах — Kotlin и Go совпадают; два из них — и снимками Windows. Проверка набора — `libcore/ruleset.Check` (тело `CheckRuleSet` вынесено из корня, корень — обёртка); теперь она не читает файл больше 32 МиБ и двоичный набор, чей zlib распаковывается больше чем в 256 МиБ (ядро читает его целиком при каждом запуске). Хранилище — схема 3, служба — раздел 3, «Как сделано в срезе 10». Окно: раздел «Правила» в виде «Расширенный» (D-NAV-03) — список по порядку, переключатель, выше и ниже, удаление, новое правило и правка общих полей, ошибка службы словами, пресет «Россия» с загрузкой его списков, наборы правил с размером, временем, содержимым и ошибкой, «Обновить»; шесть разделов шапки стоят теснее, чтобы уместиться в строку. Осталось: правило рекламы при первом запуске (D-SET-08) — у приложения это `geosite:category-ads-all` из geo-ассетов, которых на компьютере нет: нужен набор `srs:` (репозиторий списков) или geo-ассеты в `nikod`; перезапуск ядра, когда пришёл набор, которого не было при запуске (приложение перезапускает само; служба — только при следующем `Connect`: перезапуск от её имени требует личности вызвавшего, раздел 3); загрузка через ядро — сделана в срезе 11 (arngory/niko#279: через маршрутизатор запущенного ядра пользователя, без ядра наборы ждут подключения, как и на Android без службы); в окне — свой JSON правила, выход на профиль (сохраняется, но не выбирается), «Сбросить правила», настройки интервала, DNS-маршрутизации и DPI (в API есть), импорт и удаление наборов, geo `.db` (D-RULES-03); D-CHECK-06 — данные в службе есть (`ListRuleSets`: когда обновлён каждый список, текст правила в `RouteTest`), показ — с разделом «Проверка маршрута»; проверка возможностей `tcp_desync` платформы, как `DpiDirect.capabilities` у приложения) | маршрутизация как на телефоне | `golden` конфигов с правилами; загрузка набора с локального сервера, `CheckRuleSet` (`ruleset/files_test.go`, `nikoservice/rules_test.go`) |
| 11 | Узел по приглашению, статическая часть: RCINV1, RCINV2, rcdev1, регистрация, подписка, профили узла, DPAPI, стук, обход туннеля (D-ADD-06, D-NODE-01…07, D-MAIN-13) — **сделано 2026-11-23** (`libcore/nikoray`: `rcinv1`, `RCINV2`, `RCINV3`, `rcdev1`, names-v1, узел, строки подписки, как в приложении; `golden` raycontrol: 38 пакетов и 5 подписок, Kotlin пишет, Go сверяет. Хранилище — схема 4: узлы, их группы и ключи регистраций в `store.json`, ключи устройства и клиентские, учётные данные строк и DoH запечатаны (DPAPI на Windows). Служба — `API = 11`: регистрация по приглашению с PIN и клиентским ключом, сохранённым до первой попытки; пакет устройства; подписка вручную и по расписанию; `ListNodes`, `DeleteNode`; `Connect` со строками узла — стук SPA с ключом по ссылке, TLS узла, DoH узла, вращающийся порт, dnsauth (`nikoconf/ray.go`, 7 golden-конфигов со строками узла и снимок); запросы службы к узлу мимо TUN при работающем ядре. Раздел 3, «Как сделано в срезе 11»; раздел 4. Окно: приглашение на экране добавления с PIN, карточка узла в «Узлах», строка узла на главной. Осталось: ретрансляторы (relay-v1: строки `via`, стук через ретранслятор, подписка через него); ротация клиентского ключа (`rotateIfDue`) и режим администратора; ~~переход строки на `next` по времени (`applyDue`), откат на другую учётку (`useAlternative`), перезапуск ядра, когда сменилась его строка~~ (сделано в 1.71.0: сторож, [desktop-1710.md](desktop-1710.md), часть III); прошлые имена узла (`pastNames`) для SNI прелюдии; slipstream с dnsauth (`dnsAuthKeyHex`); скрытие адресов узлов в журнале (BG-10); проверка обхода TUN в тесте с TUN на Windows; обход TUN для подписок и наборов правил; минимальная версия по версии этой сборки (`RayClient.below`) — показывается только отказ узла; обработчик ссылок `rcinv` в системе (D-ADD-11) и QR (D-ADD-05)) | главный сценарий Niko | `golden` raycontrol (приглашения, подписки, конфиги со строками узла); тесты `nikostore` и `nikoservice` с подменой узла; interop `desktop` в `raycontrol-interop.yml`: `nikod` регистрируется по приглашению с PIN от `rayctl device invite` и подключается через каждый профиль узла |
| 12 | Проверка профилей без подключения (D-MAIN-08, -12, D-PROFILE-06 в части «проверить группу») — **служба сделана 2026-12-01** (`TestProfiles`, `API = 12`: TCP-пинг любого пользователя по его хранилищу, мимо TUN, без ядра; URL-тест через ядро профиля — **только владелец службы**, другому — `PERMISSION_DENIED` до сборки конфига; пределы приложения: 5 сразу, 3 с и 5 с, всё — 10 минут, одна проверка за раз, конец с потоком; результаты у профиля, в `state.json` и `TESTS` в `Watch`; `nikoctl test`. Раздел 3, «Как сделано в срезе 12». Окно — свой PR arngory/niko-desktop: пинг в строке и «Проверить все» у группы. Осталось: остальное D-PROFILE-06 — очистить результаты и недоступные, удалить дубликаты, обнулить статистику; настройки адреса проверки и одновременности (в приложении есть, на компьютере — значения по умолчанию); группа «автовыбор» (urltest ядра)) | пинги в списке | тесты `nikoservice/tests_test.go` (с follow-up: пинг не-владельца — отказ при работающем ядре без записи в `state.json`, локальные адреса не набираются, предел частоты): TCP-пинг локального сервера (отвечает, отказ, нет имени), URL-тест через SOCKS5-сервер теста к его HTTP-серверу, отказ не-владельцу с профилем-конфигом (файл `log.output` не создан, ядро не запущено), отмена с потоком и предел времени, два пользователя не видят результатов друг друга |
| 13 | Настройки и резервная копия версии 2 (D-SET-05, -15, -19, -32), сначала на Android. **Часть компьютера сделана 2026-11-21, раньше среза**: настройки компьютера в `settings.json` (раздел 4), `GetSettings` и `UpdateSettings` (API 7): поля — только то, что сборка компьютера применяет сейчас (режим, системный прокси, стек и MTU TUN, IPv6, «не проверять сертификаты», удалённый и прямой DNS, FakeIP, стратегии доменов, оптимистичный кэш, локальная сеть напрямую, порт, вход и доступ из сети локального прокси, сниффинг, разрешение адреса, QUIC → TCP, ответ на ping, уровень журнала), с именами приложения; меняются поля, названные в запросе; проверка — диапазоны, перечисления, DNS так, как его читает сборка; `SETTINGS` в `Watch`. `Connect` собирает с ними, режим запроса — поверх их; свой вход приложения в локальный прокси — новый на каждый запуск. В окне — раздел «Настройки» руками по B-Settings, каждое изменение сразу в службу. Нет в окне: разделов того, чего у окна ещё нет (тема, язык, автозапуск, узлы raycontrol, naive, Yggdrasil, копия, обновления), и настроек, которых сборка компьютера пока не применяет: Clash API (панель — путь Android), DNS-маршрутизация и фрагментация TLS (нет правил, срез 10), проверка соединения (нет групп с автовыбором), сброс соединений при смене сети (это служба Android), общий свой конфиг (нет многострочного поля). Осталось: копия версии 2 | перенос с телефона | `golden` копий: Kotlin пишет, Go читает |
| 14 | Транспорт релиза: проба (в), затем реализация в форке и окне; имена Niko. **Первая часть** — хранилище на пользователя (`Host.Caller`, `Host.UserDirectory`, раздел 3, «Кто вызвал»). **Вторая часть сделана 2026-12-01**: имена Niko через `boxdd.Options.Names`, `--listen` только на loopback, worker по AF_UNIX с секретом, окно в релизе — к службе (раздел 6) | окно в релизе видит демон | проба на `windows-latest`; релизное окно против службы на `windows-latest` и против `nikod` от root на Linux; ревью безопасности |
| 15 | Android на сборщике Go: теневой режим, затем переключение, только если Go не хуже | один сборщик | e2e: Kotlin и Go дают одинаковый конфиг; потом e2e на Go |
| 16 | Режим «Прокси» без службы: ядро в процессе без прав, системный прокси, без TUN (D-STATE-SVC) — **сделано в 1.71.0** ([desktop-1710.md](desktop-1710.md), часть V: `nikod private`, а не worker) | Niko без прав администратора, переносная версия | тест окна с worker'ом без службы на `windows-latest`: профиль `ss://` к `sing-box.exe`, запрос через системный прокси |
| 17 | Плагины, которые ядро не заменило, и API плагинов; исполняемый файл плагина запускает окно или worker от имени пользователя, ядро в службе ходит к нему на локальный порт — пользовательские дополнения, 1.73 (2026-11-30) | профили-плагины NekoBox | тест: служба не запускает файлов из каталога пользователя; плагин-заглушка от имени пользователя, запрос через него |
| 18 | Хранилище под паролем (по желанию, предложение при первом запуске) | секреты заперты, пока пароль не введён | тесты Go: запертое хранилище не отдаёт секретов, неверный пароль, смена пароля; тест окна: ввод пароля после перезапуска службы |

Срезы 2–3 и 6 не зависят от 1, их можно вести параллельно. Срез 15 — теневой режим, переключение, только если Go не
хуже (решение 2). Срезы 16 и 17 — после 8, срез 18 — после 11.

**Готово для этапа 3:** golden ссылок, подписок, исходящих и конфигов (`platform: android`) зелёные на обеих
сторонах; профиль из ссылки и из подписки подключается в `nikod` в CI на Windows; хранилище переживает перезапуск
службы и смену схемы; узел по приглашению подключается против `rayd` (решение 1).

### Срез 1 подробно

**Цель:** один бинарник `nikod` = `boxdd` + `NikoService`. Поведение окна не меняется, кроме того, что оно говорит с
`nikod`.

**Форк** (отдельный PR, затем перенос закрепления):

1. `package main` → `package boxdd` в `experimental/boxdd/*.go`; `cmd/boxdd/main.go`; `go_package`; перегенерировать
   `desktop_service.pb.go`.
2. `Options` и `Main` с именами по умолчанию как сейчас. `boxdd` апстрима ведёт себя как раньше.
3. Дополнительные службы: регистрация, политика методов в `daemonAuthorizer.Authorize` и `InvokeUnary`
   (`server.go:347-404`), статус в health.
4. `(*daemon.Instance).Context()`.
5. Тесты: политика авторизатора (метод чужой службы с политикой `caller` проходит у проверенного клиента и не
   проходит без личности; без политики — отказ, как сейчас); существующие тесты `boxdd` и `daemon`;
   `GOOS=windows go build` и `GOOS=linux go build` обоих `main`.

**Этот репозиторий:**

1. `shared/proto/niko/v1/niko_service.proto`: `GetInfo` и `RouteTest`. Скрипт генерации Go и Dart с `--check`
   (версии `protoc-gen-go`, `protoc-gen-go-grpc` и `protoc_plugin` закреплены, как сейчас у Dart).
2. `libcore/routetest`: тело `routeTest` из корня, на `context.Context`. Корневой `RouteTest` для Android остаётся
   тонкой обёрткой, его тест переезжает вместе с телом.
3. `libcore/nikoservice`: сервер с `GetInfo` (версия Niko, ядро, схема хранилища — пока 0) и `RouteTest`
   (`FailedPrecondition`, если ядро не запущено).
4. `libcore/cmd/nikod/main.go`. Корневой пакет `libcore` (он для gomobile) `nikod` не импортирует, только
   подпакеты.
5. Окно: `tool/gen_proto.sh` берёт ещё `shared/proto`; `GrpcDaemon` получает `NikoServiceClient`; экранов нет.
6. `test/real_daemon_test.dart`: после запуска конфига с правилом `domain_suffix: example.com → direct` вызвать
   `RouteTest("example.com:443")` и увидеть это правило и `direct`. Без сети: `resolve` не включён.
7. `desktop.yml`: сборка `nikod` вместо `boxdd` для теста окна; `go test ./nikoservice ./routetest` на Windows.

**Готово, когда:** тест окна проходит против `nikod` на `windows-latest` и `ubuntu-latest`; `boxdd` из форка
собирается и проходит свои тесты; релизная сборка окна не изменилась (проверка `desktop.yml` на строки режима
разработки проходит).

**Не входит:** имена Niko, транспорт релиза, хранилище.

**Риск:** форк меняют несколько сессий сразу (за время этой проверки в него пришёл `489ccbd`). PR форка должен быть
коротким и сливаться первым, закрепление в этом репозитории переносится отдельным коммитом.

## 8. Риски и вопросы владельцу

### Риски

- **Шов в Kotlin задевает главный продукт.** Смягчение: коммиты без изменения логики, e2e на каждый, теневой режим
  до переключения.
- **Темп правок сборщика.** 77 коммитов в месяц в `ConfigBuilder.kt`: пока сборщиков два, golden будет падать
  часто. Смягчение: короткий срок двойной поддержки (решение 2).
- **Расхождение с апстримом `boxdd`.** Смягчение: правка только строк `package` и крючков, файлы не переносить.
- **Разбор чужих подписок в процессе SYSTEM.** Смягчение: пределы размера и YAML, только `http(s)`, никаких путей
  от окна.
- **Запросы службы при включённом TUN** уйдут в туннель (регистрация, стук, подписки). Смягчение: `Control` с
  привязкой к физическому интерфейсу, проверка в тесте с TUN на Windows (срез 8 или 11). Проверено в срезе 8а:
  `route.auto_detect_interface` привязывает к физическому интерфейсу только диалер ядра (исходящие, DNS, стук — он
  теперь исходящий ядра, пиры Yggdrasil, dnstt), а не `net/http` самого `nikod`: его запросы надо вести диалером
  запущенного ядра или с той же привязкой. Сделано в срезе 11 для узлов: `Control` сетевого менеджера работающего
  ядра и его прямой DNS (раздел 3); в тесте с TUN на Windows не проверено. Наборы правил (срез 10) идут через
  маршрутизатор запущенного ядра (раздел 3, `UpdateRuleSets`), без ядра не качаются; подписки (срез 9) пока идут без
  него.
- **Несколько ядер в одном процессе** для проверки профилей (D-MAIN-08): общее состояние — ключи стука, журнал.
  На Android так уже работает, но в `boxdd` не проверялось.
- **`SIO_AF_UNIX_GETPEERPID`** — поведение известно по чужим отчётам, описания у Microsoft найти не удалось. Отсюда проба
  до решения.
- **Граница DPAPI**: защищает от копии на другую машину, не от администратора этой машины.
- **Ключи стука разных пользователей в одном ядре** (раздел 3, «Кто вызвал»): карта ключей общая для процесса.
  Сначала совпавшая с чужим открытым хранилищем ссылка отказывалась, и тогда другой пользователь импортом приглашения
  от своего узла с той же парой узел — устройство запрещал владельцу любой `Connect`, даже профиля без узла. Теперь у
  каждого пользователя своё пространство ссылок, совпадений нет, отказ убран.

### Решения владельца (2026-11-17)

Вопросы этого плана и ответы на них. Где ответ — «по рекомендации», это сказано.

1. **raycontrol в этапе 3 — да.** Приглашение, регистрация, первая загрузка подписки и статические профили узла —
   в этапе 3 (срез 11). Сторож, канал, Brutal, отчёты, резолверы и lan-v1 — этап 4.
2. **Один сборщик — через теневой режим.** Go-сборщик на Android работает рядом с Kotlin, конфиги сравниваются,
   пользователь этого не видит. Переключение — только если Go не хуже: golden и e2e совпадают, в журнале теневого
   режима нет расхождений. Иначе остаётся Kotlin (срез 15).
3. **Правка форка — да:** `package boxdd` и крючки, затем имена Niko, двумя шагами.
4. **Хранилище — JSON-файлы** (по рекомендации); bbolt — если вырастет за 10 МБ. **Принцип владельца для всего
   этапа:** различать, что клиент делает в общем режиме, а что — с подпиской raycontrol. Главная цель — raycontrol,
   но сторонние конфиги, ссылки и подписки поддерживаются полностью. Возможности узлов raycontrol, которым нужна их
   серверная часть, для сторонних профилей опускаются, только когда их технически не сделать на ядре и клиенте. На
   формат хранилища это не влияет: у профиля raycontrol просто больше полей.
5. **Хранилище на пользователя Windows** (каталог по SID): один пользователь — одно хранилище.
6. **Секреты — DPAPI для всех секретных полей**, а не только для ключей raycontrol; **по желанию — хранилище под
   паролем**, его предлагают при первом запуске (раздел 4, «Секреты»; срез 18).
7. **Перенос с телефона — копия версии 2 в JSON**, сначала на Android (по рекомендации, срез 13). Копию версии 1
   (Parcel) компьютер не читает.
8. **Транспорт — (в) AF_UNIX после пробы в CI**, с условиями раздела 6 и отдельным ревью безопасности; не пройдёт —
   (а), свой транспорт по именованному каналу через FFI (по рекомендации). (б) — запасной.
9. **Режим «Прокси» без службы — оставить** (рекомендация была убрать). Он нужен на компьютерах без прав
   администратора и для переносной версии. Новая работа в форке: ядро в worker'е без прав, системный прокси, без TUN
   (срез 16).
10. ~~**Плагины — поддерживать**, кроме тех, что уже заменены поддержкой в ядре (naive, Hysteria2, mieru, trojan-go —
    в ядре); **API плагинов сохранить**. Условие безопасности: исполняемый файл плагина запускает не служба (она
    работает как SYSTEM, и запуск файла из каталога пользователя стал бы способом поднять права), а окно или worker
    от имени пользователя; ядро в службе ходит к плагину на локальный порт (срез 17).~~ (заменено 2026-11-30:
    пользовательские дополнения, срез 17, 1.73)
11. **proto — в `shared/proto`** (по рекомендации); `docs/design/desktop.md` поправлен.
12. **Матрица — да** (по рекомендации): 38 ID из описи и колонка «Окно» в `desktop-requirements.md`, до среза 5.

## Источники

- CryptProtectData (DPAPI), Microsoft:
  https://learn.microsoft.com/en-us/windows/win32/api/dpapi/nf-dpapi-cryptprotectdata
- `golang.org/x/sys/windows` (CryptProtectData, CryptUnprotectData): https://pkg.go.dev/golang.org/x/sys/windows
- DPAPI_SYSTEM и ключи SYSTEM: https://docs.specterops.io/ghostpack-docs/SharpDPAPI-mdx/commands/machinemasterkeys,
  https://specterops.io/blog/2026/03/04/offensive-dpapi-with-nemesis/
- systemd-creds: https://man7.org/linux/man-pages/man1/systemd-creds.1.html, https://systemd.io/CREDENTIALS/
- modernc.org/sqlite: https://pkg.go.dev/modernc.org/sqlite
- Parcel не для хранения: https://developer.android.com/reference/android/os/Parcel,
  https://medium.com/@yukuku/androids-parcel-serialized-format-was-changed-in-android-13-a7017c25a246
- SIO_AF_UNIX_GETPEERPID: https://github.com/microsoft/WSL/issues/4676,
  https://gitlab.gnome.org/GNOME/glib/-/merge_requests/2445
- ProtectedPrefix для каналов: https://tyranidslair.blogspot.com.au/2017/
- grpc для Dart: https://pub.dev/documentation/grpc/latest/,
  https://pub.dev/documentation/grpc/4.2.0/grpc/ClientTransportConnectorChannel-class.html
- `boxdd` в апстриме sing-box: https://pkg.go.dev/github.com/sagernet/sing-box/experimental/boxdd,
  https://pkg.go.dev/github.com/sagernet/sing-box@v1.15.0-alpha.13
- sing-box for desktop: https://sing-box.sagernet.org/clients/desktop/
