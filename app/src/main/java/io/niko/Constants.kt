package io.niko

const val CONNECTION_TEST_URL = "http://cp.cloudflare.com/"

// the remote DNS of the defaults: Cloudflare's DoH, Quad9's when it fails (a line each, the config's fallback server
// between them: ConfigBuilder)
const val DEFAULT_REMOTE_DNS = "https://cloudflare-dns.com/dns-query\nhttps://dns.quad9.net/dns-query"

// where the app looks for its own updates; GitHub redirects the API after a repository rename
const val RELEASE_REPO = "arngory/niko"

/** The owner's page with the ways to support the project (decided 2026-11-24): a link, no addresses in the app. */
const val DONATE_URL = "https://donotpromise.space/donate"

object Key {

    const val DB_PUBLIC = "configuration.db"
    const val DB_PROFILE = "sager_net.db"

    const val PERSIST_ACROSS_REBOOT = "isAutoConnect"

    const val APP_EXPERT = "isExpert"
    const val NIGHT_THEME = "nightTheme"
    const val SERVICE_MODE = "serviceMode"
    const val MODE_VPN = "vpn"
    const val MODE_PROXY = "proxy"

    const val GLOBAL_CUSTOM_CONFIG = "globalCustomConfig"

    const val REMOTE_DNS = "remoteDns"
    const val DIRECT_DNS = "directDns"
    const val ENABLE_DNS_ROUTING = "enableDnsRouting"
    const val ENABLE_FAKEDNS = "enableFakeDns"
    const val DNS_OPTIMISTIC_CACHE = "dnsOptimisticCache"

    const val IPV6_MODE = "ipv6Mode"

    const val PROXY_APPS = "proxyApps"
    const val ALLOW_TETHERING = "allowTethering"
    const val BYPASS_MODE = "bypassMode"
    const val INDIVIDUAL = "individual"
    const val METERED_NETWORK = "meteredNetwork"

    const val TRAFFIC_SNIFFING = "trafficSniffing"
    const val RESOLVE_DESTINATION = "resolveDestination"

    const val BYPASS_LAN = "bypassLan"
    const val BYPASS_LAN_IN_CORE = "bypassLanInCore"
    const val REFUSE_QUIC_OVER_STREAMS = "refuseQuicOverStreams"
    const val HONEST_CONNECT = "honestConnect"
    const val ICMP_THROUGH_NODE = "icmpThroughNode"
    const val ICMP_NO_LOCAL_REPLY = "icmpNoLocalReply"
    const val HY2_PROBE = "hy2Probe"
    const val HY2_LOG_CONNECTIONS = "hy2LogConnections"
    /** the old «Фрагментация TLS для прямых правил» ("1" records, "2" TCP), read once by migrateLegacySettings */
    const val TLS_FRAGMENT_BYPASS = "tlsFragmentBypass"
    const val DPI_DIRECT = "dpiDirect"
    const val DPI_DIRECT_PRESET = "dpiDirectPreset"
    const val DPI_DIRECT_CUSTOM = "dpiDirectCustom"
    const val RULE_SET_UPDATE_HOURS = "ruleSetUpdateHours"

    const val MIXED_PORT = "mixedPort"
    const val MIXED_USERNAME = "mixedUsername"
    const val MIXED_PASSWORD = "mixedPassword"
    const val LOCAL_PROXY_NO_AUTH_IN_VPN = "localProxyNoAuthInVpn"
    const val ALLOW_ACCESS = "allowAccess"
    const val SPEED_INTERVAL = "speedInterval"
    const val SHOW_DIRECT_SPEED = "showDirectSpeed"

    const val APPEND_HTTP_PROXY = "appendHttpProxy"

    const val CONNECTION_TEST_URL = "connectionTestURL"

    const val NETWORK_CHANGE_RESET_CONNECTIONS = "networkChangeResetConnections"
    const val WAKE_RESET_CONNECTIONS = "wakeResetConnections"
    const val RULES_PROVIDER = "rulesProvider"
    const val LOG_LEVEL = "logLevel"
    const val LOG_BUF_SIZE = "logBufSize"
    const val MTU = "mtu"
    const val ALWAYS_SHOW_ADDRESS = "alwaysShowAddress"

    // Protocol Settings
    const val GLOBAL_ALLOW_INSECURE = "globalAllowInsecure"

    const val ACQUIRE_WAKE_LOCK = "acquireWakeLock"
    const val UPDATE_PREVIEW = "updatePreview"

    // the main screen's view, Простой or Расширенный (D-NAV-01; ui/home/HomeState.kt)
    const val HOME_VIEW = "homeView"
    const val SWITCH_BY_DELAY = "switchByDelay"
    const val PREVIOUS_PROXY = "previousProxy"
    const val SWITCH_STRIP = "switchStrip"

    // when the core came up, for the main screen's time online (ms since the epoch, 0 while it is down)
    const val CONNECTED_SINCE = "connectedSince"

    const val ALLOW_INSECURE_ON_REQUEST = "allowInsecureOnRequest"

    const val TUN_IMPLEMENTATION = "tunImplementation"
    const val PROFILE_TRAFFIC_STATISTICS = "profileTrafficStatistics"

    const val PROFILE_DIRTY = "profileDirty"
    const val PROFILE_ID = "profileId"
    const val PROFILE_NAME = "profileName"
    const val PROFILE_GROUP = "profileGroup"
    const val PROFILE_CURRENT = "profileCurrent"

    const val SERVER_ADDRESS = "serverAddress"
    const val SERVER_PORT = "serverPort"
    const val SERVER_USERNAME = "serverUsername"
    const val SERVER_PASSWORD = "serverPassword"
    const val SERVER_METHOD = "serverMethod"
    const val SERVER_PASSWORD1 = "serverPassword1"

    const val PROTOCOL_VERSION = "protocolVersion"

    const val SERVER_PROTOCOL = "serverProtocol"
    const val SERVER_OBFS = "serverObfs"

    const val SERVER_NETWORK = "serverNetwork"
    const val SERVER_HOST = "serverHost"
    const val SERVER_PATH = "serverPath"
    const val SERVER_SNI = "serverSNI"
    const val SERVER_ENCRYPTION = "serverEncryption"
    const val SERVER_ALPN = "serverALPN"
    const val SERVER_CERTIFICATES = "serverCertificates"
    const val SERVER_MTU = "serverMTU"

    const val SERVER_CONFIG = "serverConfig"
    const val SERVER_CUSTOM = "serverCustom"
    const val SERVER_CUSTOM_OUTBOUND = "serverCustomOutbound"
    const val SERVER_KNOCK_SEQUENCE = "serverKnockSequence"
    const val SERVER_KNOCK_INTERVAL = "serverKnockInterval"
    const val SERVER_KNOCK_TTL = "serverKnockTtl"
    const val SERVER_KNOCK_SILENCE = "serverKnockSilence"
    const val SERVER_TLS_FRAGMENT = "serverTlsFragment"
    const val SERVER_CERT_PINS = "serverCertPins"
    const val SERVER_DNS_TUNNEL = "serverDnsTunnel"
    const val SERVER_DNS_TUNNEL_RESOLVER = "serverDnsTunnelResolver"
    const val SERVER_DNS_TUNNEL_DOMAIN = "serverDnsTunnelDomain"
    const val SERVER_DNS_TUNNEL_KEY = "serverDnsTunnelKey"
    const val SERVER_DNS_TUNNEL_METHOD = "serverDnsTunnelMethod"
    const val SERVER_UDP_PRELUDE = "serverUdpPrelude"
    const val SERVER_UDP_PRELUDE_SNI = "serverUdpPreludeSni"
    const val SERVER_UDP_PRELUDE_TTL = "serverUdpPreludeTtl"
    const val SERVER_UDP_REORDER_INITIAL = "serverUdpReorderInitial"
    const val SERVER_DNS_TUNNEL_FIXED_UPSTREAM = "serverDnsTunnelFixedUpstream"

    const val SERVER_SECURITY_CATEGORY = "serverSecurityCategory"
    const val SERVER_TLS_CAMOUFLAGE_CATEGORY = "serverTlsCamouflageCategory"
    const val SERVER_ECH_CATEORY = "serverECHCategory"
    const val SERVER_WS_CATEGORY = "serverWsCategory"
    const val SERVER_SS_CATEGORY = "serverSsCategory"
    const val SERVER_HEADERS = "serverHeaders"
    const val SERVER_ALLOW_INSECURE = "serverAllowInsecure"

    const val SERVER_AUTH_TYPE = "serverAuthType"
    const val SERVER_UPLOAD_SPEED = "serverUploadSpeed"
    const val SERVER_DOWNLOAD_SPEED = "serverDownloadSpeed"
    const val SERVER_STREAM_RECEIVE_WINDOW = "serverStreamReceiveWindow"
    const val SERVER_CONNECTION_RECEIVE_WINDOW = "serverConnectionReceiveWindow"
    const val SERVER_DISABLE_MTU_DISCOVERY = "serverDisableMtuDiscovery"
    const val SERVER_HOP_INTERVAL = "hopInterval"
    const val SERVER_HOP_INTERVAL_MAX = "hopIntervalMax"

    const val SERVER_PRIVATE_KEY = "serverPrivateKey"
    const val SERVER_INSECURE_CONCURRENCY = "serverInsecureConcurrency"

    const val SERVER_UDP_RELAY_MODE = "serverUDPRelayMode"
    const val SERVER_CONGESTION_CONTROLLER = "serverCongestionController"
    const val SERVER_DISABLE_SNI = "serverDisableSNI"
    const val SERVER_REDUCE_RTT = "serverReduceRTT"

    const val ROUTE_NAME = "routeName"
    const val ROUTE_DOMAIN = "routeDomain"
    const val ROUTE_IP = "routeIP"
    const val ROUTE_PORT = "routePort"
    const val ROUTE_SOURCE_PORT = "routeSourcePort"
    const val ROUTE_NETWORK = "routeNetwork"
    const val ROUTE_SOURCE = "routeSource"
    const val ROUTE_PROTOCOL = "routeProtocol"
    const val ROUTE_OUTBOUND = "routeOutbound"
    const val ROUTE_PACKAGES = "routePackages"
    const val ROUTE_DPI_BYPASS = "routeDpiBypass"

    const val GROUP_NAME = "groupName"
    const val GROUP_TYPE = "groupType"
    const val GROUP_ORDER = "groupOrder"
    const val GROUP_IS_SELECTOR = "groupIsSelector"
    const val GROUP_AUTO_SELECT = "groupAutoSelect"
    const val GROUP_FRONT_PROXY = "groupFrontProxy"
    const val GROUP_LANDING_PROXY = "groupLandingProxy"

    const val GROUP_SUBSCRIPTION = "groupSubscription"
    const val SUBSCRIPTION_LINK = "subscriptionLink"
    const val SUBSCRIPTION_FORCE_RESOLVE = "subscriptionForceResolve"
    const val SUBSCRIPTION_DEDUPLICATION = "subscriptionDeduplication"
    const val SUBSCRIPTION_UPDATE = "subscriptionUpdate"
    const val SUBSCRIPTION_UPDATE_WHEN_CONNECTED_ONLY = "subscriptionUpdateWhenConnectedOnly"
    const val SUBSCRIPTION_USER_AGENT = "subscriptionUserAgent"
    const val SUBSCRIPTION_SEND_HWID = "subscriptionSendHwid"
    const val SUBSCRIPTION_AUTO_UPDATE = "subscriptionAutoUpdate"
    const val SUBSCRIPTION_AUTO_UPDATE_DELAY = "subscriptionAutoUpdateDelay"

    //

    const val APP_TLS_VERSION = "appTLSVersion"
    const val ROOT_STORE = "rootStore"
    const val NAIVE_QUIC_PHONE_ROOTS = "naiveQuicPhoneRoots"
    const val ENABLE_CLASH_API = "enableClashAPI"
    const val YGGDRASIL_ENABLED = "yggdrasilEnabled"
    const val YGGDRASIL_PEERS = "yggdrasilPeers"
    const val YGGDRASIL_PRIVATE_KEY = "yggdrasilPrivateKey"
    const val YGGDRASIL_ALLOW_INBOUND = "yggdrasilAllowInbound"
    const val YGGDRASIL_INBOUND_PORTS = "yggdrasilInboundPorts"
    const val LAN_INBOUND_PORTS = "lanInboundPorts"
    const val LAN_RUNNING = "lanRunning"
    const val LAN_DIRECT = "lanDirect"
    const val LAN_DIRECT_BY = "lanDirectBy"
    const val LAN_TRUSTED_WIFI = "lanTrustedWifi"
    const val RAYCONTROL_PENDING_REGISTER = "raycontrolPendingRegister"
    const val PLUGIN_TRUST = "pluginTrust"
    const val YGGDRASIL_PEERS_VIA_PROXY = "yggdrasilPeersViaProxy"
    const val YGGDRASIL_TLS_CHROME = "yggdrasilTlsChrome"
    const val YGGDRASIL_ADDRESS = "yggdrasilAddress"
    const val RAYCONTROL_NODES = "raycontrolNodes"
    const val RAYCONTROL_CHANNEL = "raycontrolChannel"
    const val RAYCONTROL_DATAGRAMS = "raycontrolDatagrams"
    const val RAYCONTROL_AUTO_SWITCH = "raycontrolAutoSwitch"
    const val RAYCONTROL_YGG_RUNNING = "raycontrolYggRunning"
    const val RAYCONTROL_BRUTAL = "raycontrolBrutal"
    const val RAYCONTROL_REPORTS = "raycontrolReports"
    const val RAYCONTROL_DNSTT_RESOLVER = "raycontrolDnsttResolver"
    const val RAYCONTROL_MASTERDNS_RESOLVERS = "raycontrolMasterDnsResolvers"
    const val MIGRATED_DNS_RESOLVERS_AUTO = "migratedDnsResolversAuto"
    const val MIGRATED_DPI_DIRECT = "migratedDpiDirect"
}

object TunImplementation {
    const val GVISOR = 0
    const val SYSTEM = 1
    const val MIXED = 2
}

object IPv6Mode {
    const val DISABLE = 0
    const val ENABLE = 1
    const val PREFER = 2
    const val ONLY = 3
}

object GroupType {
    const val BASIC = 0
    const val SUBSCRIPTION = 1
}

object GroupOrder {
    const val ORIGIN = 0
    const val BY_NAME = 1
    const val BY_DELAY = 2
}

object Action {
    const val SERVICE = "io.niko.SERVICE"
    const val CLOSE = "io.niko.CLOSE"
    const val RELOAD = "io.niko.RELOAD"

    // RELOAD: restart the core even where a selector switch would do (raycontrol, P5)
    const val EXTRA_FORCE = "io.niko.extra.FORCE"

    // const val SWITCH_WAKE_LOCK = "io.niko.SWITCH_WAKELOCK"
    const val RESET_UPSTREAM_CONNECTIONS = "io.niko.RESET_UPSTREAM_CONNECTIONS"

    // the lists checked against GitHub now, through the running core (P-RulesLists «Check now»), and its answer to
    // the screens, sent once the check is over whatever it found
    const val RULES_CHECK = "io.niko.RULES_CHECK"
    const val RULES_CHECKED = "io.niko.RULES_CHECKED"
}
