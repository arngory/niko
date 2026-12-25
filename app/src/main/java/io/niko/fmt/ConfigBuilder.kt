package io.niko.fmt

import io.niko.*
import io.niko.bg.VpnService
import io.niko.database.DataStore
import io.niko.database.ProxyEntity
import io.niko.database.ProxyEntity.Companion.TYPE_CONFIG
import io.niko.fmt.ConfigBuildResult.IndexEntity
import io.niko.fmt.hysteria.HysteriaBean
import io.niko.fmt.naive.NaiveBean
import io.niko.fmt.naive.buildSingBoxOutboundNaiveBean
import io.niko.fmt.hysteria.buildSingBoxOutboundHysteriaBean
import io.niko.fmt.internal.ChainBean
import io.niko.fmt.shadowsocks.ShadowsocksBean
import io.niko.fmt.shadowsocks.buildSingBoxOutboundShadowsocksBean
import io.niko.fmt.socks.SOCKSBean
import io.niko.fmt.socks.buildSingBoxOutboundSocksBean
import io.niko.fmt.ssh.SSHBean
import io.niko.fmt.ssh.buildSingBoxOutboundSSHBean
import io.niko.fmt.tuic.TuicBean
import io.niko.fmt.tuic.buildSingBoxOutboundTuicBean
import io.niko.fmt.v2ray.StandardV2RayBean
import io.niko.fmt.v2ray.buildSingBoxOutboundStandardV2RayBean
import io.niko.fmt.v2ray.throughCdn
import io.niko.fmt.wireguard.WireGuardBean
import io.niko.fmt.wireguard.buildSingBoxEndpointWireguardBean
import io.niko.ktx.Logs
import io.niko.raycontrol.RayNode
import io.niko.raycontrol.RayBrutal
import io.niko.raycontrol.RayNaiveWindow
import io.niko.raycontrol.RayNames
import io.niko.raycontrol.RayRelay
import io.niko.raycontrol.RayRows
import io.niko.raycontrol.RayLanDirect
import io.niko.raycontrol.RayLanNet
import io.niko.raycontrol.knockOptions
import io.niko.ktx.isIpAddress
import io.niko.*
import io.niko.SingBoxOptions.*
import io.niko.proxy.anytls.AnyTLSBean
import io.niko.proxy.anytls.buildSingBoxOutboundAnyTLSBean
import io.niko.proxy.config.ConfigBean
import io.niko.proxy.shadowtls.ShadowTLSBean
import io.niko.proxy.shadowtls.buildSingBoxOutboundShadowTLSBean
import io.niko.utils.JavaUtil.gson
import io.niko.utils.Util
import io.niko.utils.listByLineOrComma
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull

// UDP of naive as HTTP/3 datagrams (raycontrol naive-udp-v1, udp=1): the core keeps it over TCP until the app's
// probe has passed on the network (RayDatagrams, libcore's SetNaiveDatagramAllowed). Off, a node's udp=1 is kept on
// the profile and UDP stays over TCP
const val NAIVE_UDP_DATAGRAMS = true

// naive's congestion control over QUIC: sing-box's "bbr" is QUICHE's BbrSender, BBR v1 (cronet-go's TBBR tag), where
// Chromium's own is CUBIC, which a path's random or policer loss holds to a fraction of its rate (ru to CZ, 2.5 % loss,
// 50 ms: cubic 1.3-1.6 Mbit/s, BBR v3 21-22, BBR v1 46-47; docs/decisions.md 2026-12-05)
const val NAIVE_QUIC_CONGESTION_CONTROL = "bbr"

const val TAG_MIXED = "mixed-in"

// the package name libcore gives a connection whose owner the VPN does not apply to (libcore OutsideVPNPackage)
const val OUTSIDE_VPN_PACKAGE = "niko:outside-vpn"

/**
 * Per-app proxy leaves apps out of the VPN, yet an app left out can bind a socket to tun0 by name (SO_BINDTODEVICE):
 * the system lets it, and its packets come into the tunnel with no owner Android names. Through the proxy it would
 * learn the node's address. This rule refuses such connections before anything is dialled. It goes below the DNS
 * hijack: a query to the tunnel's DNS is answered as any.
 *
 * TCP alone: Android names no owner either for a socket it no longer finds, and a UDP socket can be closed before the
 * lookup (a datagram sent and the socket dropped). Such UDP of an app inside the VPN goes through the proxy, as before
 * the guard; a TCP connection's socket is there when its SYN arrives, so no owner on TCP means outside the VPN.
 *
 * A device on the phone's hotspot let through the VPN (VPN tethering, LineageOS and others) has no owner on the phone
 * either and comes from the tunnel's own address: the guard refuses all of its TCP. «Раздача через VPN» turns it off.
 */
fun outsideVpnGuard() = Rule_DefaultOptions().apply {
    inbound = listOf("tun-in")
    network = listOf("tcp")
    package_name = listOf(OUTSIDE_VPN_PACKAGE)
    action = "reject"
}

// user name the app itself uses for the local proxy, see DataStore.localProxyPassword
const val LOCAL_PROXY_USER = "nekobox-app"

/** the user name of a plugin's local SOCKS port, see ConfigBuildResult.pluginPasswords */
const val PLUGIN_SOCKS_USER = "niko"

/** the user name of the user's own login where none is set */
const val LOCAL_PROXY_DEFAULT_USER = "user"

/** Stands for a secret of this install in an exported config. */
const val EXPORT_SECRET_PLACEHOLDER = "<a secret of the app, not exported>"

const val TAG_PROXY = "proxy"
const val TAG_DIRECT = "direct"
const val TAG_BYPASS = "bypass"
const val TAG_BLOCK = "block"
const val TAG_YGGDRASIL = "yggdrasil"

/** the inbound the app's rule-set downloads come in by (Libcore.throughCore; libcore/nikoconf's RuleSetsInbound) */
const val TAG_RULE_SETS_IN = "rule-sets-in"

// lan-v1: the names of the user's devices (RayLanNet.names)
const val TAG_DNS_LAN = "dns-lan"

/** the Yggdrasil address space */
private val YGGDRASIL_PREFIX = "200::/7"

const val LOCALHOST = "127.0.0.1"

private val TLS_FRAGMENT_TYPES = setOf("vmess", "vless", "trojan", "http", "anytls", "shadowtls")

// QUIC clients whose UDP the core can shape (common/udpdesync)
private val UDP_DESYNC_TYPES = setOf("hysteria2", "tuic")

/**
 * Whether the outbound opens a QUIC connection of its own, which the core can shape (udp_desync): Hysteria2 and TUIC
 * always, naive when the profile goes over QUIC or carries UDP as HTTP/3 datagrams ([naiveDatagrams]: the second,
 * QUIC connection beside HTTP/2). naive over HTTP/2 alone has none.
 */
internal fun udpDesyncApplies(outboundType: String?, bean: AbstractBean, naiveDatagrams: Boolean): Boolean =
    outboundType in UDP_DESYNC_TYPES || (bean is NaiveBean && (bean.proto == "quic" || naiveDatagrams))
private val TLS_PIN_TYPES = TLS_FRAGMENT_TYPES + setOf("hysteria", "hysteria2", "tuic", "naive")

/**
 * Credentials of the local mixed inbound. In VPN mode any app on the device could otherwise
 * use it to learn the proxy exit address, so it requires authentication unless allowed.
 * The app always authenticates with its own credentials (see LOCAL_PROXY_USER).
 */
fun localProxyUsers(isVPN: Boolean): List<User>? = localProxyUsers(isVPN, localProxySettings())

internal fun localProxyUsers(isVPN: Boolean, settings: ConfigSettings): List<User>? {
    val custom = settings.secrets.mixedPassword.takeIf { it.isNotBlank() }?.let {
        User().apply {
            username = settings.mixedUsername.ifBlank { LOCAL_PROXY_DEFAULT_USER }
            password = it
        }
    }
    // on 127.0.0.1 alone a port may go without a login; open to the LAN it always asks for one: the user's, or with
    // none set the app's own alone, which no other device knows
    if (custom == null && !settings.allowAccess && (!isVPN || settings.localProxyNoAuthInVpn)) return null
    return listOfNotNull(User().apply {
        username = LOCAL_PROXY_USER
        password = settings.secrets.localProxyPassword
    }, custom)
}

/** what the local proxy's login takes, from the settings stored */
private fun localProxySettings() = ConfigSettings(
    allowAccess = DataStore.allowAccess,
    mixedUsername = DataStore.mixedUsername,
    localProxyNoAuthInVpn = DataStore.localProxyNoAuthInVpn,
    secrets = ConfigSecrets(localProxyPassword = DataStore.localProxyPassword, mixedPassword = DataStore.mixedPassword),
)

/**
 * The log level of test cores in this process while a test run goes (RayTestRun): never stored, so a killed run or
 * the service leaves no trace in the settings.
 */
@Volatile
var testLogLevel: Int? = null

/** Whether the local proxy port opens: always in proxy mode; in VPN mode when the user set it up for other apps. */
fun localProxyWanted(isVPN: Boolean, settings: ConfigSettings) =
    !isVPN || settings.secrets.mixedPassword.isNotBlank() || settings.localProxyNoAuthInVpn

/**
 * Proxy mode with the service started: the app's own requests go through its port and never around it, which would
 * show the device's address (a core restarting is waited for).
 */
fun localProxyRequired() = DataStore.serviceState.started && DataStore.serviceMode != Key.MODE_VPN

class ConfigBuildResult(
    var config: String,
    var externalIndex: List<IndexEntity>,
    var mainEntId: Long,
    var trafficMap: Map<String, List<ProxyEntity>>,
    var profileTagMap: Map<Long, String>,
    val selectorGroupId: Long,
    // the device keys of the raycontrol Yggdrasil profiles in this config (their mesh nodes)
    val yggKeys: Set<String> = emptySet(),
    // the slipstream clients the config's DNS tunnels dial through, processes of their own
    val slipstream: List<SlipstreamLaunch> = emptyList(),
    // the naive outbounds whose UDP may go as HTTP/3 datagrams (udp_datagram), by tag: the profile each is; the app
    // allows them per network after its probe (RayDatagrams)
    val naiveDatagramTags: Map<String, Long> = emptyMap(),
    // the logins of the plugins' local SOCKS ports that take one (Hysteria 1), by port: PLUGIN_SOCKS_USER and a
    // password of this start
    val pluginPasswords: Map<Int, String> = emptyMap(),
    // honest connect on: why it does not hold in this config, or null where it does (the switch's sub-line)
    val honestOff: HonestOff? = null,
    // app-attest-v1 §5: the sets the config tags flows with and their checked apps' uids, given to libcore apart from
    // the config (Libcore.setAttestAppSets): a set on any other rule (custom JSON, a shared config) is dropped there
    val appSets: Map<String, List<Int>> = emptyMap(),
    // app-attest-v1: the naive outbounds with attest, by tag: the node each proves to (RayAttestRegistration.refused)
    val attestTags: Map<String, String> = emptyMap(),
    // the relays whose entries the config dials, by their node_id: the node whose key the phone proves with there
    val attestRelays: Map<String, String> = emptyMap(),
    // the outbounds the enforced rules lead to a relay's entry by: their traffic is counted beside the profile's
    val relayTags: List<String> = emptyList(),
) {
    data class IndexEntity(var chain: LinkedHashMap<Int, ProxyEntity>)

    /**
     * A slipstream client to run with the config: its arguments (no secret among them), its environment (the node's
     * values, SLIPSTREAM_DOMAIN, _PIN, _ALPN and _SNI, and dnsauth's key, SLIPSTREAM_DNSAUTH_KEY, there only) and the
     * port it listens on, 127.0.0.1's (one of the app's own
     * listeners: the mesh never reaches it, S7).
     */
    class SlipstreamLaunch(val args: List<String>, val env: Map<String, String>, val localPort: Int) {
        override fun toString() = "SlipstreamLaunch(args=$args, env=${env.keys}, localPort=$localPort)"
    }
}

/**
 * The core's outbound of a profile that needs no plugin, as the app builds it (each type's builder); Niko's own
 * parameters (knocking, pins, fragments, DNS tunnels, raycontrol's) are the build's. Go's libcore/nikoconf gives the
 * same for each golden link (shared/golden/outbounds).
 */
fun buildSingBoxOutbound(bean: AbstractBean, globalInsecure: Boolean): SingBoxOption {
    return when (bean) {
        is ConfigBean -> CustomSingBoxOption(bean.config)

        is ShadowTLSBean -> // before StandardV2RayBean
            buildSingBoxOutboundShadowTLSBean(bean, globalInsecure)

        is StandardV2RayBean -> // http/trojan/vmess/vless
            buildSingBoxOutboundStandardV2RayBean(bean, globalInsecure)

        is HysteriaBean ->
            buildSingBoxOutboundHysteriaBean(bean, globalInsecure)

        is TuicBean ->
            buildSingBoxOutboundTuicBean(bean, globalInsecure)

        is SOCKSBean ->
            buildSingBoxOutboundSocksBean(bean)

        is ShadowsocksBean ->
            buildSingBoxOutboundShadowsocksBean(bean)

        is WireGuardBean ->
            buildSingBoxEndpointWireguardBean(bean)

        is SSHBean ->
            buildSingBoxOutboundSSHBean(bean)

        is AnyTLSBean ->
            buildSingBoxOutboundAnyTLSBean(bean)

        is NaiveBean ->
            buildSingBoxOutboundNaiveBean(bean)

        is io.niko.fmt.trojan_go.TrojanGoBean ->
            io.niko.fmt.trojan_go.buildSingBoxOutboundTrojanGoBean(bean, globalInsecure)

        is io.niko.fmt.mieru.MieruBean ->
            io.niko.fmt.mieru.buildSingBoxOutboundMieruBean(bean)

        else -> throw IllegalStateException("can't reach")
    }
}

/**
 * [notes]: the config will run, so raycontrol records what it applies (Brutal rates, Yggdrasil public peers) for
 * the watchdog; a temporary build to compare with (a selector switch) must not, or the watchdog would take the
 * running core for one that has them (P5).
 */
fun buildConfig(
    proxy: ProxyEntity, forTest: Boolean = false, forExport: Boolean = false, notes: Boolean = !forTest && !forExport,
): ConfigBuildResult = buildConfig(ConfigInput.fromApp(proxy), forTest, forExport, notes)

/** [buildConfig] of what [input] gives: it reads nothing else (desktop-stage3.md, section 5). */
fun buildConfig(
    input: ConfigInput, forTest: Boolean = false, forExport: Boolean = false, notes: Boolean = !forTest && !forExport,
): ConfigBuildResult {
    val proxy = input.proxy
    val settings = input.settings
    val store = input.store
    val ray = input.ray
    val device = input.device

    // raycontrol: a removed node's device key leaves this process's core with the next build (running outbounds
    // copied their keys when they started; keys of current nodes stay for builds running in parallel)
    if (!forExport) ray.retainCoreKeys()
    // what the DNS tunnels of a config that will run take, noted anew below (a network change compares, RayWatchdog)
    if (notes) ray.clearDnsRunning()
    // and the Brutal rates it declares (RayBrutal.noteApplied), anew: an earlier config's give no restart
    if (notes) ray.clearBrutalNotes()
    // and the rule-sets in its DNS rules, set below: none put in place meanwhile (RuleSetFiles.promote)
    if (notes) RuleSetFiles.dnsInConfig = null

    if (proxy.type == TYPE_CONFIG) {
        val bean = proxy.requireBean() as ConfigBean
        if (bean.type == 0) {
            return ConfigBuildResult(
                bean.config,
                listOf(),
                proxy.id, //
                mapOf(TAG_PROXY to listOf(proxy)), //
                mapOf(proxy.id to TAG_PROXY), //
                -1L,
                honestOff = if (input.settings.honestConnect && !forTest && !forExport) HonestOff.CUSTOM_JSON else null,
            )
        }
    }

    val trafficMap = HashMap<String, List<ProxyEntity>>()
    val tagMap = HashMap<Long, String>()
    val globalOutbounds = HashMap<Long, String>()
    val selectorNames = ArrayList<String>()
    val group = store.group(proxy.groupId)

    // [above]: the chains this one is inside of; one that has itself inside has nothing there
    fun ProxyEntity.resolveChainInternal(above: List<Long> = emptyList()): MutableList<ProxyEntity> {
        val bean = requireBean()
        if (bean is ChainBean) {
            if (id in above) return mutableListOf()
            val beans = store.profiles(bean.proxies)
            val beansMap = beans.associateBy { it.id }
            val beanList = ArrayList<ProxyEntity>()
            for (proxyId in bean.proxies) {
                val item = beansMap[proxyId] ?: continue
                beanList.addAll(item.resolveChainInternal(above + id))
            }
            return beanList.asReversed()
        }
        return mutableListOf(this)
    }

    fun selectorName(name_: String): String {
        var name = name_
        var count = 0
        while (selectorNames.contains(name)) {
            count++
            name = "$name_-$count"
        }
        selectorNames.add(name)
        return name
    }

    fun ProxyEntity.resolveChain(): MutableList<ProxyEntity> {
        val thisGroup = store.group(groupId)
        val frontProxy = thisGroup?.frontProxy?.let { store.profile(it) }
        val landingProxy = thisGroup?.landingProxy?.let { store.profile(it) }
        val list = resolveChainInternal()
        // a profile that is one of the two itself does not go through itself
        if (frontProxy != null && list.lastOrNull()?.id != frontProxy.id) {
            list.add(frontProxy)
        }
        if (landingProxy != null && list.firstOrNull()?.id != landingProxy.id) {
            list.add(0, landingProxy)
        }
        return list
    }

    val extraRules = if (forTest) listOf() else store.enabledRules()
    val extraProxies =
        if (forTest) mapOf() else store.profiles(extraRules.mapNotNull { rule ->
            rule.outbound.takeIf { it > 0 && it != proxy.id }
        }.toHashSet().toList()).associateBy { it.id }
    // auto select (urltest) takes precedence over the manual selector
    val buildAuto = !forTest && group?.autoSelect == true && !forExport
    val buildSelector = !forTest && group?.isSelector == true && !forExport && !buildAuto
    val userDNSRuleList = mutableListOf<DNSRule_DefaultOptions>()
    // the DNS rules of the rules the subscription enforces: above the user's, and with «DNS routing» off too
    val enforcedDNSRuleList = mutableListOf<DNSRule_DefaultOptions>()
    // what the plan gave the config, to put back where the user's JSON takes it (reinsertEnforced)
    var enforcedKept: EnforcedRules? = null
    val domainListDNSDirectForce = mutableListOf<String>()
    val bypassDNSBeans = hashSetOf<AbstractBean>()
    val isVPN = settings.isVPN
    // an exported config is run elsewhere, and its login is written in this file: no proxy for a whole network
    val bind = if (!forTest && !forExport && settings.allowAccess) "0.0.0.0" else LOCALHOST
    val remoteDns = settings.remoteDns.split("\n")
        .mapNotNull { dns -> dns.trim().takeIf { it.isNotBlank() && !it.startsWith("#") } }
    val directDNS = settings.directDns.split("\n")
        .mapNotNull { dns -> dns.trim().takeIf { it.isNotBlank() && !it.startsWith("#") } }
    val enableDnsRouting = settings.enableDnsRouting
    val useFakeDns = settings.enableFakeDns && !forTest
    // a plan with a rule on a set of names has every connection sniffed, whatever the switch says (enforcedByName)
    val needSniff = settings.trafficSniffing > 0 || !forTest && !forExport && enforcedByName(input.enforce)
    // honest connect: whether the apps' connections through the VPN come with their names (SniffNarrowing.namesOff),
    // and whether an outbound waits for its dial (set where it is built)
    // asked of the device only where honest connect is on in a running config, as before
    val honestNamesOff by lazy {
        namesOff(
            isVPN, useFakeDns, device.strictPrivateDnsHost() != null,
            changesDnsAnswers(settings.globalCustomConfig) || changesDnsAnswers(proxy.requireBean().customConfigJson),
        )
    }
    var awaitsDial = false
    // the chain buildChain built last has an outbound that waits for its dial
    var chainAwaits = false
    // the outbounds that wait for their dial, by tag: a chain that reuses one waits as it does
    val awaitingTags = HashSet<String>()
    // variant A where it applies, and the direct DNS's strategy for its resolves (honestDirectNames)
    var honestDirect = false
    var honestDirectStrategy: String? = null
    val externalIndexMap = ArrayList<IndexEntity>()
    // slipstream's clients, and the rules of their mapping ports (above the DNS hijack: their queries go to port 53)
    val slipstreamLaunches = mutableListOf<ConfigBuildResult.SlipstreamLaunch>()
    val slipstreamRules = mutableListOf<Rule_DefaultOptions>()
    val naiveDatagramTags = mutableMapOf<String, Long>()
    val attestTags = mutableMapOf<String, String>()
    val attestRelays = mutableMapOf<String, String>()
    val pluginPasswords = mutableMapOf<Int, String>()
    val ipv6Mode = if (forTest) IPv6Mode.ENABLE else settings.ipv6Mode

    fun genDomainStrategy(noAsIs: Boolean): String {
        return when {
            !noAsIs -> ""
            ipv6Mode == IPv6Mode.DISABLE -> "ipv4_only"
            ipv6Mode == IPv6Mode.PREFER -> "prefer_ipv6"
            ipv6Mode == IPv6Mode.ONLY -> "ipv6_only"
            else -> "prefer_ipv4"
        }
    }

    // the mesh nodes of raycontrol Yggdrasil profiles, one per device key (key to tag and peer): nothing comes in
    // through them; the service's result names their keys
    val yggProfileEndpoints = mutableMapOf<String, Pair<String, String>>()
    // per node: whether a mesh node of its Yggdrasil profiles runs with the node's public peers
    val yggViaNotes = mutableMapOf<String, Boolean>()
    return MyOptions().apply {
        // an exported config is shared: it carries no secret of this install (Clash secret, local proxy
        // passwords, the Yggdrasil key)
        if (!forTest && !forExport && settings.enableClashAPI) experimental = ExperimentalOptions().apply {
            clash_api = ClashAPIOptions().apply {
                external_controller = "127.0.0.1:9090"
                external_ui = "../files/yacd"
                secret = settings.secrets.clashApi
            }
        }

        log = LogOptions().apply {
            // the Hysteria2 connection log (a debug setting) wants the core's lines and the Brutal sender's: debug
            val asked = if (forTest) testLogLevel ?: settings.logLevel else settings.logLevel
            level = when (if (settings.hy2LogConnections) maxOf(asked, 3) else asked) {
                0 -> "panic"
                1 -> "warn"
                2 -> "info"
                3 -> "debug"
                4 -> "trace"
                else -> "info"
            }
        }

        dns = DNSOptions().apply {
            servers = mutableListOf()
            rules = mutableListOf()
            // answer from an expired cache entry at once and refresh it in the background
            if (!forTest && settings.dnsOptimisticCache) _hack_config_map["optimistic"] = true
        }

        fun autoDnsDomainStrategy(s: String): String? {
            if (s.isNotEmpty()) {
                return s
            }
            return when (ipv6Mode) {
                IPv6Mode.DISABLE -> "ipv4_only"
                IPv6Mode.ENABLE -> "prefer_ipv4"
                IPv6Mode.PREFER -> "prefer_ipv6"
                IPv6Mode.ONLY -> "ipv6_only"
                else -> null
            }
        }

        inbounds = mutableListOf()

        if (!forTest) {
            if (isVPN) inbounds.add(Inbound_TunOptions().apply {
                type = "tun"
                tag = "tun-in"
                stack = when (settings.tunImplementation) {
                    TunImplementation.GVISOR -> "gvisor"
                    TunImplementation.SYSTEM -> "system"
                    else -> "mixed"
                }
                mtu = settings.mtu
                address = when (ipv6Mode) {
                    IPv6Mode.DISABLE -> listOf(VpnService.PRIVATE_VLAN4_CLIENT + "/28")
                    IPv6Mode.ONLY -> listOf(VpnService.PRIVATE_VLAN6_CLIENT + "/126")
                    else -> listOf(
                        VpnService.PRIVATE_VLAN4_CLIENT + "/28",
                        VpnService.PRIVATE_VLAN6_CLIENT + "/126"
                    )
                }
            })
            // in VPN mode the app itself goes through the TUN: the port only serves what the user set up for it (an
            // own login, or no login allowed). Without that it stays closed, so no app on the device can learn the
            // exit address through it (R3)
            if (localProxyWanted(isVPN, settings)) inbounds.add(Inbound_MixedOptions().apply {
                type = "mixed"
                tag = TAG_MIXED
                listen = bind
                listen_port = settings.mixedPort
                users = localProxyUsers(isVPN, settings)?.onEach { if (forExport) it.password = EXPORT_SECRET_PLACEHOLDER }
            })
        }

        outbounds = mutableListOf()
        endpoints = mutableListOf()

        // init routing object
        route = RouteOptions().apply {
            auto_detect_interface = true
            default_domain_resolver = "dns-direct"
            rules = mutableListOf()
            rule_set = mutableListOf()
        }

        if (!forTest) {
            val inboundTags = mutableListOf(TAG_MIXED)
            if (isVPN) inboundTags.add(0, "tun-in")
            if (settings.resolveDestination) route.rules.add(Rule_DefaultOptions().apply {
                inbound = inboundTags
                action = "resolve"
                strategy = genDomainStrategy(true)
            })
        }

        // Yggdrasil (experimental): the mesh endpoint, 200::/7 through it ahead of user rules
        val yggdrasil = settings.yggdrasilEnabled
        var yggdrasilEndpoint: Outbound? = null
        // the proxy reaches its server through the mesh: then the mesh cannot reach its peers
        // through the proxy
        var proxyThroughYggdrasil = false
        fun addYggdrasilEndpoint(privateKey: String) {
            if (yggdrasilEndpoint != null) return
            yggdrasilEndpoint = Outbound().apply {
                type = "yggdrasil"
                tag = TAG_YGGDRASIL
                _hack_config_map["private_key"] = privateKey
                _hack_config_map["peers"] = settings.yggdrasilPeers.lines().map { it.trim() }
                    .filter { it.isNotEmpty() && !it.startsWith("#") }.filter { peer ->
                        // the core resolves a quic:// name with the system resolver, and outside a VPN that is the
                        // network's DNS: in proxy mode such a peer goes, an address stays
                        val name = peer.substringAfter("://").substringBefore('/').substringBefore('?')
                            .substringBeforeLast(':').trim('[', ']')
                        val dropped = !isVPN && peer.startsWith("quic://", ignoreCase = true) && !name.isIpAddress()
                        if (dropped) Logs.w("Yggdrasil: $peer left out in proxy mode, the system resolver would look it up")
                        !dropped
                    }
                _hack_config_map["node_info_privacy"] = true
                // hybrid post-quantum sessions (ML-KEM-768 + X25519) with the nodes that offer them, classic with
                // the rest: the owner's choice, "on" here, "answer" on the node
                _hack_config_map["pq"] = "on"
                // a Chrome ClientHello on tls:// links unless turned off (core default: chrome)
                if (!settings.yggdrasilTlsChrome) _hack_config_map["tls_fingerprint"] = "go"
            }
            endpoints.add(yggdrasilEndpoint!!)
        }
        // other nodes reach this device only when allowed, and then only its own services; it
        // goes first, above the DNS hijack, or every node would get a resolver
        var yggdrasilInboundRule: Rule_DefaultOptions? = null
        // a hop behind a DNS tunnel may carry no UDP at all (SOCKS, HTTP, SSH, Shadowsocks
        // without UoT): remote DNS through the proxy then goes over TCP
        var tunnelledHop = false
        // the chains behind TAG_PROXY, which remote DNS uses, as opposed to route-rule outbounds
        var buildingProxy = false
        // the main profile dials a raycontrol node with a DoH service: that DoH is the remote DNS, through the
        // node's knock outbound (SPA, then straight to the node)
        var nodeDoh: Pair<RayNode, String>? = null
        if (yggdrasil && !forTest) {
            addYggdrasilEndpoint(if (forExport) EXPORT_SECRET_PLACEHOLDER else settings.secrets.yggdrasilKey)
            yggdrasilInboundRule = Rule_DefaultOptions().apply {
                inbound = listOf(TAG_YGGDRASIL)
                if (settings.yggdrasilAllowInbound) outbound = TAG_DIRECT else action = "reject"
            }
            route.rules.add(Rule_DefaultOptions().apply {
                ip_cidr = listOf(YGGDRASIL_PREFIX)
                outbound = TAG_YGGDRASIL
            })
        }

        // returns outbound tag
        fun buildChain(
            chainId: Long, entity: ProxyEntity
        ): String {
            chainAwaits = false
            val profileList = entity.resolveChain()
            val chainTrafficSet = HashSet<ProxyEntity>().apply {
                plusAssign(profileList)
                add(entity)
            }

            var currentOutbound: SingBoxOption
            lateinit var pastOutbound: SingBoxOption
            lateinit var pastInboundTag: String
            var pastEntity: ProxyEntity? = null
            // where the next hop has to be attached: the past outbound or its knock outbound
            var pastDetourHolder: SingBoxOption? = null
            val externalChainMap = LinkedHashMap<Int, ProxyEntity>()
            externalIndexMap.add(IndexEntity(externalChainMap))
            val chainOutbounds = ArrayList<SingBoxOption>()

            // chainTagOut: v2ray outbound tag for this chain
            var chainTagOut = ""
            val chainTag = "c-$chainId"
            var muxApplied = false

            val defaultServerDomainStrategy = settings.domainStrategy("server")

            profileList.forEachIndexed { index, proxyEntity ->
                val bean = proxyEntity.requireBean()

                // tagOut: v2ray outbound tag for a profile
                // profile2 (in) (global)   tag g-(id)
                // profile1                 tag (chainTag)-(id)
                // profile0 (out)           tag (chainTag)-(id) / single: "proxy"
                var tagOut = "$chainTag-${proxyEntity.id}"
                // one the chain and its group's hops both name: a tag of its own each time
                if (profileList.subList(0, index).any { it.id == proxyEntity.id }) tagOut += "-$index"

                // needGlobal: can only contain one?
                var needGlobal = false

                // first profile set as global
                if (index == profileList.lastIndex) {
                    needGlobal = true
                    tagOut = "g-" + proxyEntity.id
                    bypassDNSBeans += proxyEntity.requireBean()
                }

                // last profile set as "proxy"
                if (chainId == 0L && index == 0) {
                    tagOut = TAG_PROXY
                }

                // selector human readable name
                if (buildSelector && index == 0) {
                    tagOut = selectorName(bean.displayName())
                }

                // built already, as the first one dialled of another chain or as the profile itself: that one is dialled
                val built = if (needGlobal) globalOutbounds[proxyEntity.id] else null
                if (built != null) tagOut = built

                // chain rules
                if (index > 0) {
                    // chain route/proxy rules
                    if (pastEntity!!.needExternal()) {
                        route.rules.add(Rule_DefaultOptions().apply {
                            inbound = listOf(pastInboundTag)
                            outbound = tagOut
                        })
                    } else {
                        (pastDetourHolder ?: pastOutbound)._hack_config_map["detour"] = tagOut
                    }
                } else {
                    // index == 0 means last profile in chain / not chain
                    chainTagOut = tagOut
                }

                // now tagOut is determined
                if (needGlobal) {
                    if (built != null) {
                        if (index == 0) chainAwaits = built in awaitingTags // single, duplicate chain
                        return@forEachIndexed
                    }
                    globalOutbounds[proxyEntity.id] = tagOut
                }

                if (proxyEntity.needExternal()) { // externel outbound
                    val localPort = device.port()
                    externalChainMap[localPort] = proxyEntity
                    currentOutbound = Outbound_SocksOptions().apply {
                        type = "socks"
                        server = LOCALHOST
                        server_port = localPort
                        // the plugin's port is any app's to connect to: where the plugin takes a login, it asks for
                        // one of this start alone
                        if (bean is HysteriaBean) {
                            username = PLUGIN_SOCKS_USER
                            password = if (forExport) EXPORT_SECRET_PLACEHOLDER else device.secret()
                            pluginPasswords[localPort] = password
                        }
                    }
                } else {
                    // internal outbound

                    currentOutbound = buildSingBoxOutbound(bean, settings.globalAllowInsecure)

                    // internal mux
                    if (!muxApplied) {
                        val muxObj = proxyEntity.singMux()
                        if (muxObj != null && muxObj.enabled) {
                            muxApplied = true
                            currentOutbound._hack_config_map["multiplex"] = muxObj.asMap()
                            // keep the old Neko core behaviour: mux replaces VLESS flow
                            if (currentOutbound is Outbound_VLESSOptions) {
                                (currentOutbound as Outbound_VLESSOptions).flow = null
                            }
                        }
                    }
                }

                // internal & external
                currentOutbound.apply {
                    // udp over tcp
                    try {
                        val sUoT = bean.javaClass.getField("sUoT").get(bean)
                        if (sUoT is Boolean && sUoT) {
                            _hack_config_map["udp_over_tcp"] = true
                        }
                    } catch (_: Exception) {
                    }

                    // domain_strategy
                    pastEntity?.requireBean()?.apply {
                        // don't loopback
                        if (defaultServerDomainStrategy != "" && !serverAddress.isIpAddress()) {
                            domainListDNSDirectForce.add("full:$serverAddress")
                        }
                    }
                    // only the entry hop dials the server itself, inner hops resolve on their detour
                    if (!forTest && defaultServerDomainStrategy != "" && index == profileList.lastIndex) {
                        _hack_config_map["domain_resolver"] = mapOf(
                            "server" to "dns-direct",
                            "strategy" to defaultServerDomainStrategy,
                        )
                    }

                    _hack_config_map["tag"] = tagOut

                    _hack_custom_config = bean.customOutboundJson
                }

                // a raycontrol Yggdrasil profile (niko-ygg) as the entry hop: the VLESS server is the node's mesh
                // address, the link to the mesh goes to the node itself
                val yggPeerAsGiven = bean.yggPeer?.takeIf { it.isNotBlank() && index == profileList.lastIndex && !proxyEntity.needExternal() }
                // the row's node: its peer names the service, not the node, so the row's owner when the name is not a
                // node's host (without it the link went out with no SPA, to a port closed until a knock). The peer is
                // dialled at the node's address with its name as the TLS name: SPA opens that address, and the name
                // is not looked up in the clear
                val yggNode = yggPeerAsGiven?.let { ray.forHost(yggPeerHost(it)) ?: ray.ownerOf(proxyEntity.id)?.first }
                // names-v1: a node with its name keeps the peer's name, which the knock resolves to one of its addresses
                val yggPeer = yggPeerAsGiven?.let { peer ->
                    yggNode?.let { node -> if (node.reachName != null) peer else yggPeerAtNode(peer, node.host) } ?: peer
                }
                // a raycontrol node (imported rcdev1) this hop dials; a DNS tunnel never reaches its address
                // a profile row through a relay in front of the node (relay-v1 §4): knocked at the relay
                // a row through a relay by its address, or by the relay's name (relay-names-v1 §8): by its key then
                val rayRelay = if (DnsTunnel.of(bean).enabled || yggPeer != null || bean.throughCdn()) null
                else ray.forRelayHost(bean.serverAddress) ?: ray.relayOfRow(proxyEntity.id)
                // a row of a node's subscription belongs to it whatever its host: naive dials a name of its own (its
                // SNI, a wildcard name of the node), which is not the node's address, and still needs the node's SPA
                // a row through a CDN (xhttp-b-v1 §8) dials the CDN: no SPA opens it, its name is looked up as any other,
                // and its TLS is the CDN's, which need not offer the post-quantum exchange; VLESS encryption has it
                val rayNode = when {
                    DnsTunnel.of(bean).enabled || bean.throughCdn() -> null
                    yggPeer != null -> yggNode
                    rayRelay != null -> rayRelay.first
                    else -> ray.forHost(bean.serverAddress) ?: ray.ownerOf(proxyEntity.id)?.first
                }

                // per-profile TLS tweaks, merged into the outbound's tls object
                val tlsTweaks = mutableMapOf<String, Any>()
                val outboundType = (currentOutbound as? Outbound)?.type
                if (rayNode != null && !proxyEntity.needExternal()) {
                    tlsTweaks += nodeTlsTweaks(outboundType, currentOutbound.asMap()["tls"] as? Map<*, *>) { fingerprint ->
                        Logs.w("raycontrol node ${rayNode.host}: uTLS fingerprint $fingerprint replaced by chrome (post-quantum key share)")
                    }
                }
                // fragmentation is only meaningful for TCP-based TLS outbounds
                if (!proxyEntity.needExternal() && (bean.tlsFragment ?: 0) > 0 &&
                    outboundType in TLS_FRAGMENT_TYPES
                ) {
                    tlsTweaks[if (bean.tlsFragment == 2) "fragment" else "record_fragment"] = true
                }
                if (!bean.certPins.isNullOrBlank()) {
                    // pins that would be silently ignored fail the start instead
                    val tls = (currentOutbound.asMap()["tls"] as? Map<*, *>)
                    pinRefusal(outboundType, proxyEntity.needExternal(), tls)?.let { reason ->
                        throw Exception("Certificate pinning (${bean.displayName()}): $reason")
                    }
                    tlsTweaks += pinTlsTweaks(outboundType, bean.certPins)
                }
                if (tlsTweaks.isNotEmpty()) {
                    currentOutbound._hack_config_map["tls"] =
                        mergeTls(currentOutbound._hack_config_map["tls"] as? Map<*, *>, tlsTweaks)
                }
                // REALITY straight to the node: one connection opened ahead for the next request, closed after a
                // short idle (nodePrewarm). A test measures a profile's own first connection, so it runs without
                if (!forTest && rayNode != null && !proxyEntity.needExternal()) {
                    nodePrewarm(outboundType, currentOutbound.asMap())?.let { currentOutbound._hack_config_map["prewarm"] = it }
                }

                // Brutal at the rates measured on this network (RayBrutal, setting raycontrolBrutal), each direction
                // apart, within the node's ceilings of the row's service (speed-v1); none measured: BBR. The main
                // config only (a test runs as the profile says), and only the hop that is the running profile and a
                // direct row of the node, the chain's entry (no front proxy before it) and named by no routing rule
                // (RayBrutal.hopKey): the watchdog follows that one to another network; every other Hysteria2 hop (a
                // chain's, a group's, a rule's, a profile not of the subscription) keeps BBR
                val brutalKey = if (!forTest && rayNode != null && bean is HysteriaBean && bean.protocolVersion == 2) {
                    RayBrutal.hopKey(
                        proxyEntity.id, proxy.id, rayNode, ray.ownerOf(proxyEntity.id),
                        entry = index == profileList.lastIndex, ruleNamed = extraRules.any { it.outbound == proxyEntity.id },
                    )
                } else null
                if (brutalKey != null) {
                    val rates = ray.brutalRates(rayNode!!, brutalKey)
                    // what this core declares: the watchdog restarts it when the network wants other rates
                    if (notes) ray.noteBrutal(rayNode, brutalKey, rates)
                    rates?.let {
                        if (it.upKbps > 0) currentOutbound._hack_config_map["up_mbps"] = RayBrutal.mbps(it.upKbps)
                        if (it.downKbps > 0) currentOutbound._hack_config_map["down_mbps"] = RayBrutal.mbps(it.downKbps)
                    }
                }
                // an idle QUIC connection to the node pings every 10 s by default, and the radio never sleeps: 25 s
                // still holds a mobile NAT binding (around 30 s and more) (P1). quic-go pings at most every half of
                // the idle timeout both sides agree on (the smaller one): 60 s here, so the node's own decides until it
                // allows 50 s or more, and a node that pings by itself (sing-quic's servers: every 10 s) wakes the
                // phone anyway (docs/research/keepalive.md)
                if (rayNode != null && bean is HysteriaBean && bean.protocolVersion == 2 && !proxyEntity.needExternal()) {
                    currentOutbound._hack_config_map["keep_alive_period"] = "25s"
                    currentOutbound._hack_config_map["idle_timeout"] = "60s"
                    // the Chrome parrot pins Chrome's idle timeout, 30 s, over the 60 s above, and both sides then
                    // ping every 15 s, 240 wakes an hour. Under salamander every byte of every packet is masked, the
                    // parrot's ClientHello, transport parameters and windows with them, so it hides nothing there
                    // and costs the battery: off for obfs only, a bare QUIC handshake keeps it (owner's choice B,
                    // docs/research/keepalive.md)
                    if (bean.obfuscation.isNotBlank()) currentOutbound._hack_config_map["disable_chrome_parrot"] = true
                }
                // a Hysteria2 probe and the connection log (debug settings, Hy2Probe): over what the profile and the
                // node set above. Fields of the core fork's: not in an export
                if (!forExport && bean is HysteriaBean && bean.protocolVersion == 2 && !proxyEntity.needExternal()) {
                    currentOutbound._hack_config_map.putAll(Hy2Probe.options(settings.hy2Probe, settings.hy2LogConnections))
                }
                // honest connect (experiment, off by default): an app's TCP connection opens only once the node has
                // reached the destination, so a refusal or a dead host fails it at once instead of a connection that
                // ends empty; only where the link says the server answers right after its dial (niko-ack=1). A field
                // of the core fork's: not in an export
                if (!forExport && settings.honestConnect && bean is HysteriaBean && bean.protocolVersion == 2 &&
                    bean.nikoAck == true && !proxyEntity.needExternal()
                ) {
                    currentOutbound._hack_config_map["await_dial"] = true
                    awaitingTags += tagOut
                    // the chain's exit (index 0) dials the destination; an inner hop's wait is for the next hop
                    if (index == 0) chainAwaits = true
                }
                // the same through naive: the core asks the node for its answer after the dial (niko-ack: 1 with the
                // CONNECT) and holds the dial for it
                if (!forExport && settings.honestConnect && bean is NaiveBean && bean.nikoAck == true) {
                    currentOutbound._hack_config_map["await_dial"] = true
                    awaitingTags += tagOut
                    // the chain's exit (index 0) dials the destination; an inner hop's wait is for the next hop
                    if (index == 0) chainAwaits = true
                }
                // UDP as HTTP/3 datagrams on a second, QUIC connection to the node (raycontrol naive-udp-v1, udp=1 in
                // its link), with UDP on: the core keeps UDP over TCP until the app's probe has passed on the network
                // and after a refusal, so it goes only beside udp_over_tcp. A field of the core fork's: not in an
                // export (NAIVE_UDP_DATAGRAMS)
                if (NAIVE_UDP_DATAGRAMS && !forExport && bean is NaiveBean && bean.nikoUdp == true && bean.sUoT == true &&
                    !proxyEntity.needExternal()
                ) {
                    currentOutbound._hack_config_map["udp_datagram"] = true
                    naiveDatagramTags[tagOut] = proxyEntity.id
                }
                // naive's QUIC, its own or the one of its UDP datagrams, under BBR v1 (NAIVE_QUIC_CONGESTION_CONTROL);
                // over HTTP/2 the core has no use for it. A field of sing-box's own (1.13), so in an export too. The
                // profile's own JSON goes over the outbound after this, its quic_congestion_control with it
                if (bean is NaiveBean && !proxyEntity.needExternal() &&
                    (bean.proto == "quic" || currentOutbound._hack_config_map["udp_datagram"] == true)
                ) {
                    currentOutbound._hack_config_map["quic_congestion_control"] = NAIVE_QUIC_CONGESTION_CONTROL
                }
                // naive over QUIC with a root of the phone's (off by default): Chromium wants a root of its own list
                // over QUIC, as Chrome does, and takes the phone's roots over HTTP/2 only. The switch makes QUIC as
                // HTTP/2 there. A field of the core fork's: not in an export
                if (!forExport && bean is NaiveBean &&
                    naiveQuicPhoneRoots(settings.rootStore, settings.naiveQuicPhoneRoots, bean.proto)
                ) {
                    currentOutbound._hack_config_map["quic_locally_trusted_roots"] = true
                }
                // ping and traceroute through the node (experiment, off by default): the core's naive carries the
                // app's echo to the node, which pings for it (raycontrol icmp-v1); only where the link says the
                // node does (icmp=1). A field of the core fork's: not in an export
                if (!forExport && settings.icmpThroughNode && bean is NaiveBean && bean.nikoIcmp == true &&
                    !proxyEntity.needExternal()
                ) {
                    currentOutbound._hack_config_map["icmp"] = true
                }
                // app-attest-v1 (§4.2): the node's subscription has attest, so the outbound proves its connections with the
                // key the app registered (RayAttestRegistration, by the node's ID). The fork takes the binding from the
                // profile's pins (none, or a root's: attest off for it), one connection pool and no HTTP/3 datagrams
                // under it. A field of the core fork's: not in an export. None where the user turned the proof off
                val attestNode = rayNode?.takeIf { it.attestUsed != null }
                val attest = attestNode?.attestUsed
                if (!forExport && bean is NaiveBean && attestNode != null && attest != null && !proxyEntity.needExternal()) {
                    attestTags[tagOut] = attestNode.spa.nodeId
                    currentOutbound._hack_config_map["attest"] = buildMap {
                        put("node_id", attestNode.spa.nodeId)
                        input.enforce?.manifest?.takeIf { it > 0 }?.let { put("lists_version", it) }
                        if (attest.unattestedDeny) put("unattested_deny", true)
                    }
                }
                // naive's receive windows (speed-v1, RayNaiveWindow): Chromium's own are 128 MiB over HTTP/2, where a
                // slow reader keeps tens of MB and UDP over TCP loses its datagrams at the client; a node's measured
                // one on this network, else the default, smaller on a mobile network. The engine's, UDP over TCP in it
                if (!forExport && bean is NaiveBean) {
                    currentOutbound._hack_config_map.putAll(RayNaiveWindow.options(ray.naiveWindow(rayNode), bean.proto == "quic"))
                }

                // UDP desync of QUIC clients (core common/udpdesync). For naive the prelude goes out on the socket
                // before Chromium has it; reordering makes the core relay every datagram of the connection
                if (!proxyEntity.needExternal() &&
                    udpDesyncApplies(outboundType, bean, currentOutbound._hack_config_map["udp_datagram"] == true) &&
                    ((bean.udpPrelude ?: 0) > 0 || bean.udpReorderInitial == true)
                ) {
                    currentOutbound._hack_config_map["udp_desync"] = buildMap {
                        (bean.udpPrelude ?: 0).coerceIn(0, 8).takeIf { it > 0 }?.let { put("prelude", it) }
                        // never a name of the node: its front would pin the flow to that backend
                        bean.udpPreludeSni?.trim()?.takeIf { it.isNotBlank() }?.let { sni ->
                            val nodeName = ray.forHost(bean.serverAddress)?.let { sni.lowercase() in ray.names(it) } == true
                            if (nodeName) Logs.w("UDP desync (${bean.displayName()}): $sni is a name of the node, the fakes are random bytes")
                            else put("prelude_sni", sni)
                        }
                        (bean.udpPreludeTtl ?: 0).coerceIn(0, 255).takeIf { it > 0 }?.let { put("prelude_ttl", it) }
                        // under Hysteria2 obfs the core never sees a QUIC Initial: reordering is moot
                        if (bean.udpReorderInitial == true && !(bean is HysteriaBean && bean.obfuscation.isNotBlank())) {
                            put("reorder_initial", true)
                        }
                    }
                }

                // port knocking: a libcore "knock" outbound dials the server for this hop. A raycontrol node
                // gets SPA v2 instead of the profile's own sequence
                var knockTag: String? = null
                var knockHolder: Outbound? = null
                pastDetourHolder = null
                if (rayNode != null || bean.hasPortKnocking()) {
                    if (proxyEntity.needExternal() && index != profileList.lastIndex) {
                        throw Exception("Port knocking (${bean.displayName()}): plugin profiles support it only as the first hop of a chain")
                    }
                    knockTag = "$tagOut-knock"
                    val knockOutbound = Outbound().apply {
                        type = "knock"
                        tag = knockTag
                    }
                    knockHolder = knockOutbound
                    // an export carries only the key reference: the key never leaves the app
                    knockOutbound._hack_config_map.putAll(
                        rayNode?.let {
                            val relay = rayRelay?.second
                            if (forExport) it.knockOptions(relay) else ray.prepareKnock(it, relay)
                        }
                            ?: bean.buildKnockOutboundOptions()
                    )
                    // the node's UDP service port rotates (spa-v2.md §11): the knock outbound follows it
                    // a relay forwards UDP 443 only (relay-v1 §4): no slot ports through it
                    // the 443 probe (Hy2Probe) keeps the service port
                    rayNode?.takeIf { rayRelay == null && (forExport || !Hy2Probe.keepsServicePort(settings.hy2Probe)) }
                        ?.let { rotatingUdpPorts(ray, it, proxyEntity, bean) }?.let {
                        knockOutbound._hack_config_map["udp_ports"] = it
                    }
                    // only for the node's TCP 443 profiles (REALITY, naive): with Hysteria2 or a DNS tunnel the node's
                    // TCP 443 may be unreachable (raycontrol niko-r3-reply.md §2)
                    // not through a relay: the DoH goes to the node's own address, which the relay's SPA does not open
                    if (buildingProxy && entity.id == proxy.id && index == profileList.lastIndex && rayNode?.doh != null &&
                        rayRelay == null &&
                        (bean is StandardV2RayBean || bean is NaiveBean)
                    ) {
                        nodeDoh = rayNode to knockTag
                    }
                    currentOutbound._hack_config_map.remove("domain_resolver")?.let {
                        knockOutbound._hack_config_map["domain_resolver"] = it
                    }
                    if (!proxyEntity.needExternal()) {
                        currentOutbound._hack_config_map["detour"] = knockTag
                        pastDetourHolder = knockOutbound
                    }
                    outbounds.add(knockOutbound)
                }

                // the Yggdrasil profile's own mesh node: the device's key, the node as its only peer (P-14), the
                // peer link through the node's SPA (TCP 443). The VLESS to the node's mesh address goes through it
                if (yggPeer != null) {
                    val seed = bean.yggKey.orEmpty()
                    // a second mesh node with the device's key would claim its address next to the running one: the
                    // node would send the running connection's packets down either link
                    // The reverse order is not covered: a test already running when the service starts with this key
                    // overlaps it for the test's window (at most 20 s), and the node settles on the remaining link
                    if (forTest && device.yggKeyRunning(seed)) throw YggInUseException(bean.displayName())
                    // one mesh node per key: the same key with another peer would be a second node on that address
                    yggProfileEndpoints[seed]?.let { (_, peer) ->
                        if (peer != yggPeer) throw Exception("${bean.displayName()}: its Yggdrasil key is used with another node in this configuration")
                    }
                    // the node's public peers (niko-ygg-via, R4-18) once the direct peer failed on this network: the
                    // ones the check took there (RayYggPeers), all of them only for a record from before the check.
                    // Peers the subscription has dropped since are not taken; none left: none, and the watchdog
                    // checks the new list (RayChannel.tryYggVia)
                    val allVia = bean.yggVia.orEmpty().lines().map { it.trim() }.filter { it.isNotEmpty() }
                    val viaActive = !forTest && allVia.isNotEmpty() && rayNode != null &&
                        ray.yggViaActive(rayNode.spa.nodeId)
                    val via = if (viaActive && rayNode != null) {
                        ray.yggViaPeers(rayNode.spa.nodeId)?.filter { it in allVia } ?: allVia
                    } else emptyList()
                    val viaOn = via.isNotEmpty()
                    // what this core runs with, per node (any of its mesh nodes): the watchdog adds the peers when
                    // the network wants them
                    if (!forTest && rayNode != null) {
                        val on = yggViaNotes[rayNode.spa.nodeId] == true || viaOn
                        yggViaNotes[rayNode.spa.nodeId] = on
                        if (notes) ray.noteYggVia(rayNode.spa.nodeId, on)
                    }
                    // only the node gets its SPA: the knock outbound knocks at the node's own names (and what they
                    // resolve to) and dials anything else plainly, the public peers among them, by name or address
                    knockHolder?._hack_config_map?.set(
                        "hosts", listOfNotNull(rayNode?.host, yggPeerHost(yggPeer)).map { it.trim('[', ']') }.distinct()
                    )
                    val yggTag = yggProfileEndpoints.getOrPut(seed) {
                        "$tagOut-ygg".also { tag ->
                            endpoints.add(Outbound().apply {
                                type = "yggdrasil"
                                this.tag = tag
                                // the device's key never leaves the app, as the SPA key
                                _hack_config_map["private_key"] = if (forExport) "<the device key stays in the app>" else seed
                                _hack_config_map["peers"] = listOf(yggPeer) + (if (viaOn) via else emptyList())
                                _hack_config_map["node_info_privacy"] = true
                                _hack_config_map["pq"] = "on"
                                knockTag?.let { _hack_config_map["detour"] = it }
                            })
                        } to yggPeer
                    }.first
                    // a key an earlier profile started the mesh node with: this profile's public peers join it
                    if (viaOn) endpoints.filterIsInstance<Outbound>().firstOrNull { it.tag == yggTag }?.let { endpoint ->
                        val peers = (endpoint._hack_config_map["peers"] as? List<*>).orEmpty().map { it.toString() }
                        endpoint._hack_config_map["peers"] = (peers + via).distinct()
                    }
                    currentOutbound._hack_config_map.remove("domain_resolver")
                    currentOutbound._hack_config_map["detour"] = yggTag
                    pastDetourHolder = null
                }

                // an entry hop whose server is a Yggdrasil address dials through the mesh; with
                // port knocking the knocks go through it too
                if (yggdrasil && yggPeer == null && index == profileList.lastIndex &&
                    !DnsTunnel.of(bean).enabled && !proxyEntity.needExternal() &&
                    bean.serverAddress.isYggdrasilAddress()
                ) {
                    // a latency test runs next to the main node: a node of its own, with a
                    // one-time key, so two nodes never claim one address
                    if (forTest) addYggdrasilEndpoint(device.yggdrasilKey())
                    val dialing = pastDetourHolder ?: currentOutbound
                    dialing._hack_config_map.remove("domain_resolver")
                    dialing._hack_config_map["detour"] = TAG_YGGDRASIL
                    if (buildingProxy) proxyThroughYggdrasil = true
                }

                // DNS tunnel (experimental): the entry hop reaches its server through the core's
                // dnstt or masterdnsvpn outbound; a resolver left to the client ("auto") is for dnstt the one picked
                // for this network (dnsprobe-v1), else the default of before; for masterdns the network's own and the
                // country's (RayDnsResolvers)
                // dnszones-v1: one zone at a time (ConfigRay.dnsTunnel)
                val dnsTunnel = DnsTunnel.of(bean).let { t ->
                    if (!t.enabled) t else ray.dnsTunnel(t, ray.ownerOf(proxyEntity.id)?.first, notes)
                }
                if (dnsTunnel.enabled) {
                    val prefix = "DNS tunnel (${bean.displayName()})"
                    dnsTunnel.validate()?.let { throw Exception("${bean.displayName()}: $it") }
                    if (knockTag != null) throw Exception("$prefix: not together with port knocking")
                    if (proxyEntity.needExternal()) throw Exception("$prefix: not supported for plugin profiles")
                    // the tunnels carry TCP only
                    if (bean is HysteriaBean || bean is TuicBean || bean is WireGuardBean ||
                        bean is StandardV2RayBean && bean.type == "quic"
                    ) {
                        throw Exception("$prefix: the tunnel carries TCP, this profile needs UDP")
                    }
                    if (bean is ConfigBean) throw Exception("$prefix: not supported for custom configs")
                    if (index != profileList.lastIndex) throw Exception("$prefix: only on the first hop of a chain")
                    if (buildingProxy) tunnelledHop = true
                    if (dnsTunnel.engine == DnsTunnel.SLIPSTREAM) {
                        if (forExport) throw Exception("$prefix: slipstream runs a client of its own, not in an exported config")
                        // the client's queries leave through the core's own sockets, a mapping port per resolver
                        // (a path each), so they stay out of the VPN as the plugins' traffic does
                        val mapped = dnsTunnel.slipResolvers.mapIndexed { i, (host, port) ->
                            val mappingPort = device.port()
                            val mappingTag = "$tagOut-slipstream-$i"
                            inbounds.add(Inbound_DirectOptions().apply {
                                type = "direct"
                                listen = LOCALHOST
                                listen_port = mappingPort
                                tag = mappingTag
                                network = "udp"
                                override_address = host
                                override_port = port
                            })
                            slipstreamRules += Rule_DefaultOptions().apply {
                                inbound = listOf(mappingTag)
                                outbound = TAG_DIRECT
                            }
                            "$LOCALHOST:$mappingPort"
                        }
                        // the node's values and dnsauth-v2's key of the device for the service (K): the client's
                        // environment
                        val env = dnsTunnel.slipstreamEnv().toMutableMap()
                        var clockOffset = 0L
                        dnsTunnel.authNode?.let { (nodeId, serviceId) ->
                            val node = ray.node(nodeId)
                                ?: throw Exception("$prefix: the raycontrol node of this tunnel is not imported (dnsauth)")
                            env["SLIPSTREAM_DNSAUTH_KEY"] = ray.dnsAuthKeyHex(node, serviceId)
                            clockOffset = node.clockSkew
                        }
                        val localPort = device.port()
                        slipstreamLaunches += ConfigBuildResult.SlipstreamLaunch(
                            dnsTunnel.slipstreamArgs(localPort, mapped, clockOffset), env, localPort,
                        )
                        // the hop dials the client; the server forwards each stream to its one upstream. A TLS hop
                        // that names no server took the server's name, 127.0.0.1 from here: the name goes in
                        (runCatching { currentOutbound.javaClass.getField("tls").get(currentOutbound) }.getOrNull()
                            as? OutboundTLSOptions)
                            ?.takeIf { it.enabled == true && it.server_name.isNullOrBlank() && !bean.serverAddress.isIpAddress() }
                            ?.server_name = bean.serverAddress
                        currentOutbound._hack_config_map.remove("domain_resolver")
                        currentOutbound._hack_config_map["server"] = LOCALHOST
                        currentOutbound._hack_config_map["server_port"] = localPort
                    } else {
                        val tunnelTag = "$tagOut-dnstunnel"
                        // libcore's protect server runs with the main instance; a latency test without
                        // one must not point the tunnel's own sockets at a missing socket
                        val protectPath = "protect_path".takeIf { !forTest || device.protectPathReady() }
                        // dnsauth-v1: the node's device key goes into the core by reference, never into the config; the tag's
                        // epoch is the node's, by the subscription's skew
                        val authNode = dnsTunnel.authNode?.let { (nodeId, _) ->
                            ray.node(nodeId)
                                ?: throw Exception("$prefix: the raycontrol node of this tunnel is not imported (dnsauth)")
                        }
                        if (authNode != null && !forExport) ray.prepareDeviceKey(authNode)
                        outbounds.add(Outbound().apply {
                            tag = tunnelTag
                            _hack_config_map.putAll(
                                dnsTunnel.outboundOptions(protectPath, authNode?.keyRef, authNode?.clockSkew ?: 0)
                            )
                        })
                        // the tunnel server resolves or ignores the hop's server name
                        currentOutbound._hack_config_map.remove("domain_resolver")
                        currentOutbound._hack_config_map["detour"] = tunnelTag
                    }
                }

                // External proxy need a dokodemo-door inbound to forward the traffic
                // For external proxy software, their traffic must goes to v2ray-core to use protected fd.
                bean.finalAddress = bean.serverAddress
                bean.finalPort = bean.serverPort
                // the knock outbound only sees plugin traffic that goes through the mapping inbound,
                // the hysteria plugin always dials serverAddress:serverPorts itself
                if (knockTag != null && proxyEntity.needExternal() && (bean is HysteriaBean || !bean.canMapping())) {
                    throw Exception("Port knocking (${bean.displayName()}): not supported for this plugin profile")
                }
                if (bean.canMapping() && proxyEntity.needExternal()) {
                    // With ss protect, don't use mapping
                    var needExternal = true
                    if (index == profileList.lastIndex) {
                        val pluginId = when (bean) {
                            is HysteriaBean -> if (bean.protocolVersion == 1) "hysteria-plugin" else "hysteria2-plugin"
                            else -> ""
                        }
                        if (device.pluginBundled(pluginId)) {
                            needExternal = false
                        } else if (device.pluginExternal(pluginId)) {
                            throw Exception("You are using an unsupported $pluginId, please download the correct plugin.")
                        }
                    }
                    if (needExternal) {
                        val mappingPort = device.port()
                        bean.finalAddress = LOCALHOST
                        bean.finalPort = mappingPort

                        inbounds.add(Inbound_DirectOptions().apply {
                            type = "direct"
                            listen = LOCALHOST
                            listen_port = mappingPort
                            tag = "$chainTag-mapping-${proxyEntity.id}"

                            override_address = bean.serverAddress
                            override_port = bean.serverPort

                            pastInboundTag = tag

                            // no chain rule and not outbound, so need to set to direct
                            if (index == profileList.lastIndex) {
                                route.rules.add(Rule_DefaultOptions().apply {
                                    inbound = listOf(tag)
                                    outbound = knockTag ?: TAG_DIRECT
                                })
                            }
                        })
                    }
                }

                if (currentOutbound is Endpoint_WireGuardOptions) {
                    endpoints.add(currentOutbound)
                } else {
                    outbounds.add(currentOutbound)
                }
                chainOutbounds.add(currentOutbound)
                pastOutbound = currentOutbound
                pastEntity = proxyEntity
            }

            trafficMap[chainTagOut] = chainTrafficSet.toList()
            return chainTagOut
        }

        // build outbounds
        buildingProxy = true
        if (buildSelector) {
            val list = store.profilesOf(group.id)
            // honest where every profile the group may switch to waits for its dial
            var all = list.isNotEmpty()
            list.forEach {
                tagMap[it.id] = buildChain(it.id, it)
                all = all && chainAwaits
            }
            awaitsDial = all
            outbounds.add(0, Outbound_SelectorOptions().apply {
                type = "selector"
                tag = TAG_PROXY
                default_ = tagMap[proxy.id]
                outbounds = tagMap.values.toList()
            })
            route.final_ = TAG_PROXY
        } else if (buildAuto) {
            val list = store.profilesOf(group!!.id)
            var all = list.isNotEmpty()
            list.forEach {
                tagMap[it.id] = buildChain(it.id, it)
                all = all && chainAwaits
            }
            awaitsDial = all
            outbounds.add(0, Outbound_URLTestOptions().apply {
                type = "urltest"
                tag = TAG_PROXY
                outbounds = tagMap.values.toList()
                url = settings.connectionTestURL
                interval = "3m"
                tolerance = 50
            })
            route.final_ = TAG_PROXY
        } else {
            route.final_ = buildChain(0, proxy)
            awaitsDial = chainAwaits
        }
        // a single profile (not a group, whose members differ) that carries UDP inside a stream: QUIC refused, so
        // browsers go to TCP at once instead of QUIC inside TCP
        val refuseQuic = !forTest && !buildSelector && !buildAuto && settings.refuseQuicOverStreams &&
                udpRidesAStream(proxy.resolveChain())
        buildingProxy = false
        // Yggdrasil peers through the proxy, unless the proxy itself needs the mesh
        if (yggdrasil && !forTest && settings.yggdrasilPeersViaProxy) {
            if (proxyThroughYggdrasil) {
                Logs.w("Yggdrasil: the profile goes through the mesh, peers are dialled directly")
            } else {
                yggdrasilEndpoint?._hack_config_map?.set("detour", TAG_PROXY)
            }
        }
        // build outbounds from route item
        extraProxies.forEach { (key, p) ->
            // built already as one of the group's: a second one of a chain, or of a profile with hops, would have the
            // same tags
            if (key !in tagMap) tagMap[key] = buildChain(key, p)
        }

        // lan-v1: the user's other devices on a node's Yggdrasil, where this device shows itself. The mesh node of the
        // node's Yggdrasil row (lan.svc) runs for it also when another profile is selected; neighbours' addresses go
        // through it, and only theirs come in. Not in a test, not in an export (the devices' names and addresses)
        val lanNow = device.now()
        val lanNodes = if (forTest || forExport) emptyList() else ray.nodes().filter { ray.lanOf(it) != null }
        // endpoint tag → the neighbours' addresses; node id → the endpoint
        val lanEndpoints = LinkedHashMap<String, MutableList<String>>()
        val lanEndpointOf = HashMap<String, String>()
        for (node in lanNodes) {
            val neighbours = ray.lanNeighbours(node, lanNow)
            if (neighbours.isEmpty()) continue
            val row = ray.lanRow(node) ?: continue
            val seed = row.requireBean().yggKey.orEmpty()
            if (seed !in yggProfileEndpoints) try {
                buildChain(row.id, row)
            } catch (e: Exception) {
                Logs.w("LAN of ${node.label}: ${e.message}")
            }
            val tag = yggProfileEndpoints[seed]?.first ?: continue
            lanEndpoints.getOrPut(tag) { mutableListOf() } += neighbours
            lanEndpointOf[node.spa.nodeId] = tag
        }
        // the names over every shown LAN, as the node card and the store see them (a clash of two nodes' labels
        // resolved the same way whether or not a node has neighbours here), kept for the nodes the config carries
        val lanCarried = lanNodes.filter { it.spa.nodeId in lanEndpointOf }.flatMap { ray.lanNeighbours(it, lanNow) }.toSet()
        val lanNames = ray.lanNames(lanNodes, lanNow).filterValues { it in lanCarried }
        // lan-v1 §3: in a trusted Wi-Fi a LAN's endpoint finds the user's devices there by multicast, with the node's
        // password at this second (RayLanDirect); the next password's start rebuilds the config
        val lanDirect = HashMap<String, String>()
        var lanSwitch: Long? = null
        for (node in lanNodes) {
            val tag = lanEndpointOf[node.spa.nodeId] ?: continue
            val password = ray.lanDirectPassword(node, lanNow) ?: continue
            lanDirect.putIfAbsent(tag, password)
            val lan = ray.lanOf(node) ?: continue
            val switch = lan.nextFrom - node.clockSkew
            if (lan.nextPassword != null && switch > lanNow) lanSwitch = minOf(lanSwitch ?: switch, switch)
        }
        if (notes) ray.noteLan(lanEndpoints.isNotEmpty(), lanNodes, lanNow, lanDirect.isNotEmpty(), lanSwitch)
        // the mesh nodes of raycontrol rows: no answers about their peers to the mesh (DebugPrivacy); only the
        // neighbours' flows come in, the rest are dropped before a handshake (none at all without a LAN)
        endpoints.filterIsInstance<Outbound>().filter { endpoint -> yggProfileEndpoints.values.any { it.first == endpoint.tag } }.forEach { endpoint ->
            endpoint._hack_config_map["debug_privacy"] = true
            // a flag of its own: the core's parser drops an empty list, which would let every flow in
            endpoint._hack_config_map["inbound_listed"] = true
            lanEndpoints[endpoint.tag]?.let { neighbours -> endpoint._hack_config_map["inbound_sources"] = neighbours.distinct().map { "$it/128" } }
            lanDirect[endpoint.tag]?.let { password ->
                endpoint._hack_config_map["multicast"] = listOf(mapOf(
                    "interface" to RayLanDirect.INTERFACES, "beacon" to true, "listen" to true, "password" to password,
                ))
            }
        }
        // the apps reach the devices' addresses over IPv6, also with IPv6 off (the VPN takes IPv6, RayLanNet.running)
        if (lanEndpoints.isNotEmpty() && ipv6Mode == IPv6Mode.DISABLE) inbounds.filterIsInstance<Inbound_TunOptions>().forEach { tun ->
            tun.address = (tun.address.orEmpty() + (VpnService.PRIVATE_VLAN6_CLIENT + "/126")).distinct()
        }

        // WireGuard requires a real destination for UDP, including FakeDNS
        // addresses. Let the native resolve action restore it before routing.
        if (!forTest && !settings.resolveDestination && endpoints.any { it is Endpoint_WireGuardOptions }) {
            route.rules.add(Rule_DefaultOptions().apply {
                inbound = if (isVPN) listOf("tun-in", TAG_MIXED) else listOf(TAG_MIXED)
                network = listOf("udp")
                action = "resolve"
                strategy = genDomainStrategy(true)
            })
        }

        // the rules the subscription enforces (rules-v1 §6, enforcedRules): above every rule of the user's, the presets
        // among them, in the plan's order; without a plan, nothing. Here, the last place before the user's rules,
        // they stay below all that the tunnel itself stands on:
        // - what is put ahead of the list after them (sniffing, the DNS hijack, the guard of the apps left out of the
        //   VPN, the mesh's and the LAN's own rules, niko.internal) and what is in it already (the resolve actions,
        //   the mesh's 200::/7, the plugins' and the DNS tunnels' mapping ports, which go by their inbound): a refused
        //   set cannot take the DNS, a hop of the chain or the mesh;
        // - the node's own connection never comes to these rules: an outbound dials its server with the core's own
        //   dialer, past the VPN, and the app's requests to its node (the subscription, the node's API) leave by
        //   protected sockets too. So a reject of a set that names the node's address refuses other apps'
        //   connections there, not the tunnel and not the next subscription, and a direct one makes no loop;
        // - in DNS they go ahead of the user's rules and below the rule that keeps the servers' own names and the
        //   remote DNS's on the direct DNS (domainListDNSDirectForce, always first), the strict Private DNS host's
        //   and niko.internal's: no set gives the node's name an empty answer or sends it into the tunnel it opens.
        //   An outbound's own lookups name their resolver and pass no DNS rule at all.
        // No switch of the user's takes them out or makes them miss (the spec's owner, 2026-12-05): their DNS rules
        // are there with «DNS routing» off, the names of their sets get FakeDNS addresses with FakeDNS off
        // (enforcesByFakeDns below), and every connection is sniffed with sniffing off (needSniff above).
        // None in a test config (as the user's rules: nothing is routed there, and the test's request must reach the
        // node) and none in an export: the sets are this device's checked files, which mean nothing elsewhere, and
        // the plan names no address to fetch them by
        if (!forTest && !forExport) {
            val enforcing = ray.ownerOf(proxy.id)?.first
            val relayTags = mutableMapOf<List<Any>, String?>()
            val entryTags = mutableMapOf<String, String>()
            val relayOutbounds = mutableListOf<Outbound>()
            val enforced = enforcedRules(input.enforce, isVPN, useFakeDns, refuseQuic, needSniff, { id, fallback, use, adaptive ->
                relayTags.getOrPut(listOf(id, fallback, use, adaptive)) {
                    val relay = enforcing?.usableEntry(id, ray.nodes(), use, device.now()) ?: return@getOrPut null
                    val relayTag = entryTags.getOrPut(id) { "relay-entry-${entryTags.size + 1}" }
                    // the two are connections apart: a proof is of a connection, and what needs none waits for none
                    val entryTag = relayTag + if (use == RelayUse.OPEN) "-open" else ""
                    if (relayOutbounds.none { it.tag == entryTag }) {
                        relayOutbounds.add(relayEntryOutbound(
                            entryTag, "$relayTag-knock", enforcing, relay, ray, device.now(), input.enforce?.manifest ?: 0, use,
                        ))
                        if (relayOutbounds.none { it.tag == "$relayTag-knock" }) relayOutbounds.add(Outbound().apply {
                            type = "knock"
                            this.tag = "$relayTag-knock"
                            _hack_config_map.putAll(ray.prepareKnock(enforcing, relay))
                        })
                        if (use == RelayUse.PROVEN) {
                            attestTags[entryTag] = enforcing.spa.nodeId
                            attestRelays[relay.spa.nodeId] = enforcing.spa.nodeId
                        }
                    }
                    val toNode = fallback == EnforcePlan.PROXY
                    (entryTag + if (toNode) "-or-node" else if (adaptive) "-adaptive" else "-only").also { tag ->
                        relayOutbounds.add(Outbound().apply {
                            type = "niko-relay"
                            this.tag = tag
                            _hack_config_map["outbound"] = entryTag
                            if (toNode) _hack_config_map["fallback"] = TAG_PROXY
                            if (adaptive && !toNode) _hack_config_map["adaptive"] = TAG_PROXY
                        })
                    }
                }
            }, genDomainStrategy(true).takeIf { endpoints.any { it is Endpoint_WireGuardOptions } }, device::uid)
                .apply { outbounds = relayOutbounds }
            outbounds.addAll(relayOutbounds)
            route.rule_set.addAll(enforced.ruleSets)
            // the relay looks the names of what goes to it up in its own country: no resolve here ahead of their rule
            if (enforced.relayUids.isNotEmpty() || enforced.relaySets.isNotEmpty()) route.rules.filterIsInstance<Rule_DefaultOptions>()
                .filter { it.action == "resolve" }
                .forEach { exceptRelayed(it, enforced.relayUids, enforced.relaySets) }
            route.rules.addAll(enforced.route)
            enforcedDNSRuleList += enforced.dns
            enforcedKept = enforced
            // a rule the plan gave no usable tag or no file is left out, never silently
            enforced.leftOut.forEach(device::warn)
        }

        // apply user rules
        // an exported config keeps the rules as they are: the rule-sets go by their URLs
        val russiaDirectWaits = !forExport && RoutePresets.russiaDirectWaits(extraRules)
        val dpi = if (forExport) null else DpiDirect.strategy(settings.dpiDirect, settings.dpiDirectPreset, settings.dpiDirectCustom)
        // a stored string that no longer parses (or a preset gone): no cut, said once per build, not silently
        if (!forExport && dpi == null && settings.dpiDirect != DpiDirect.OFF) {
            Logs.w("DPI bypass for direct connections is on, but its strategy does not parse: no tcp_desync")
        }
        val missingInConfig = mutableSetOf<String>()
        // honest connect, variant A: with «DNS routing», the names of the rules that go direct get FakeDNS addresses
        // where the TUN's apps can be honest (gVisor's stack, an outbound that waits for its dial, the names by
        // FakeDNS); their resolve by the direct DNS comes before the rule in the finished config (honestDirectNames)
        // with rules the subscription enforces too: theirs stand above the user's, in the DNS as in the route
        honestDirect = !forTest && !forExport && settings.honestConnect && needSniff && enableDnsRouting &&
            awaitsDial && honestNamesOff == null &&
            settings.tunImplementation == TunImplementation.GVISOR
        honestDirectStrategy = autoDnsDomainStrategy(settings.domainStrategy("dns-direct"))
        for (rule in extraRules) {
            if (russiaDirectWaits && RoutePresets.isRussiaDirect(rule)) {
                Logs.i("routes: ${rule.displayName()} waits for the blocked lists (Russian services go through the proxy meanwhile)")
                continue
            }
            val uidList = rule.packages.map {
                if (!isVPN) device.warn(ConfigWarning.RuleNeedsVpn(rule.displayName()))
                device.uid(it)?.takeIf { uid -> uid >= 1000 }
            }.toHashSet().filterNotNull()
            val ruleSets = mutableListOf<RuleSet>()
            var dropRule = false

            val ruleObj = Rule_DefaultOptions().apply {
                if (uidList.isNotEmpty()) user_id = uidList
                var domainList: List<String>? = null
                // a rule-set the app has not downloaded yet is left out; a rule it leaves without any address is
                // left out whole (its port or app alone would match far more)
                var missingRuleSet = false
                fun downloaded(list: List<String>): List<String> {
                    // an export: those the app would fetch (https), by their URLs; the running config: those here
                    val (kept, missing) = if (forExport) {
                        list.partition { !RuleSetFiles.isItem(it) || RuleSetFiles.fetchable(it) }
                    } else {
                        RuleSetFiles.withoutMissing(list)
                    }
                    if (missing.isNotEmpty()) missingRuleSet = true
                    if (!forExport) {
                        missingInConfig += missing
                        // a remote one the app fetches and has not yet: in the config all the same (the core's own
                        // download), but its DNS rule waits for the file
                        missingInConfig += list.filter {
                            isRemoteRuleSet(it) && RuleSetFiles.isStored(it) && !RuleSetFiles.available(it)
                        }
                    }
                    return kept
                }
                if (rule.domains.isNotBlank()) {
                    domainList = downloaded(rule.domains.listByLineOrComma())
                    makeSingBoxRule(domainList, false)
                }
                if (rule.ip.isNotBlank()) {
                    makeSingBoxRule(downloaded(rule.ip.listByLineOrComma()), true)
                }
                dropRule = missingRuleSet && !hasAddress()

                if (rule_set != null) generateRuleSet(rule_set, ruleSets, settings.ruleSetUpdateHours, forExport = forExport)

                if (rule.port.isNotBlank()) {
                    port = mutableListOf<Int>()
                    port_range = mutableListOf<String>()
                    rule.port.listByLineOrComma().map {
                        if (it.contains(":")) {
                            port_range.add(it)
                        } else {
                            it.toIntOrNull()?.apply { port.add(this) }
                        }
                    }
                }
                if (rule.sourcePort.isNotBlank()) {
                    source_port = mutableListOf<Int>()
                    source_port_range = mutableListOf<String>()
                    rule.sourcePort.listByLineOrComma().map {
                        if (it.contains(":")) {
                            source_port_range.add(it)
                        } else {
                            it.toIntOrNull()?.apply { source_port.add(this) }
                        }
                    }
                }
                if (rule.network.isNotBlank()) {
                    network = listOf(rule.network)
                }
                if (rule.source.isNotBlank()) {
                    source_ip_cidr = rule.source.listByLineOrComma()
                }
                if (rule.protocol.isNotBlank()) {
                    protocol = rule.protocol.listByLineOrComma()
                }

                fun makeDnsRuleObj(): DNSRule_DefaultOptions {
                    return DNSRule_DefaultOptions().apply {
                        if (uidList.isNotEmpty()) user_id = uidList
                        domainList?.let { makeSingBoxRule(it, forExport) }
                    }
                }

                // a rule given domains whose DNS rule is left with none (a rule-set not here yet, an IP-only one) has
                // no DNS rule: with the app alone it would take every name the app looks up. A rule without domains
                // has one only where it is the app alone: an app's rule for some addresses, ports or a network
                // would send every name the app looks up its way (direct: to the network's resolver)
                fun addDnsRule(dnsRule: DNSRule_DefaultOptions) {
                    val follows = if (rule.domains.isBlank()) {
                        dnsFollowsAppRule(rule.ip, rule.port, rule.sourcePort, rule.network, rule.source, rule.protocol)
                    } else {
                        dnsRule.hasDomain()
                    }
                    if (follows) userDNSRuleList += dnsRule
                }

                if (!dropRule) when (rule.outbound) {
                    -1L -> {
                        // only for a rule by names: an app's rule alone has no resolve before it (honestDirectNames
                        // goes by names), and its FakeDNS addresses would get past the rules by address above it
                        if (honestDirect && rule.domains.isNotBlank()) addDnsRule(makeDnsRuleObj().apply {
                            server = "dns-fake"
                            inbound = listOf("tun-in")
                        })
                        addDnsRule(makeDnsRuleObj().apply { server = "dns-direct" })
                    }

                    0L -> {
                        if (useFakeDns) addDnsRule(makeDnsRuleObj().apply {
                            server = "dns-fake"
                            inbound = listOf("tun-in")
                        })
                        addDnsRule(makeDnsRuleObj().apply {
                            server = "dns-remote"
                        })
                    }

                    -2L -> {
                        addDnsRule(makeDnsRuleObj().apply {
                            action = "predefined"
                            rcode = "NOERROR"
                        })
                    }
                }

                outbound = when (val outId = rule.outbound) {
                    0L -> TAG_PROXY
                    -1L -> TAG_BYPASS
                    -2L -> TAG_BLOCK
                    // in Auto mode "proxy" is the urltest: a rule naming a profile means that profile
                    else -> if (outId == proxy.id && !buildAuto) TAG_PROXY else tagMap[outId] ?: ""
                }

                _hack_custom_config = rule.config
            }
            if (dropRule) continue

            if (!ruleObj.checkEmpty()) {
                if (ruleObj.outbound.isNullOrBlank()) {
                    device.warn(ConfigWarning.NoSuchOutbound(rule.displayName()))
                } else {
                    // block 改用新的写法
                    if (ruleObj.outbound == TAG_BLOCK) {
                        ruleObj.outbound = null
                        ruleObj.action = "reject"
                    }
                    // «Обход DPI»: the setting's strategy on the direct rules with the flag; the fork's own, none
                    // in an export
                    if (dpi != null && rule.dpiBypass && ruleObj.outbound == TAG_BYPASS) {
                        ruleObj._hack_config_map["tcp_desync"] = dpi.toConfig()
                    }
                    // its QUIC refused before it takes it into the proxy (refuseQuic): otherwise only what reaches
                    // the final outbound would be, and the user's lists to the proxy are what the setting is for
                    if (refuseQuic && ruleObj.outbound == TAG_PROXY) quicRefusalBefore(ruleObj, needSniff)?.let(route.rules::add)
                    route.rules.add(ruleObj)
                    route.rule_set.addAll(ruleSets)
                }
            }
        }
        // the running config: the service restarts the core once a list it left out is downloaded
        if (notes) RuleSetFiles.missingInConfig = missingInConfig

        // 对 rule_set tag 去重
        if (route.rule_set != null) {
            route.rule_set = route.rule_set.distinctBy { it.tag }
        }

        // remote rule-sets live in the cache file across restarts: without it every start downloads
        // them again, and sing-box refuses to start when that first download fails. FakeDNS's addresses too: the
        // system keeps the ones it was given for the VPN's network, which a restart of the core under the same VPN
        // keeps (a handover in place), the strict Private DNS host's above all; a core that forgot them refuses
        // them ("missing fakeip record") or gives them to other names, and with the strict mode no app resolves.
        // An SPA v2 knock outbound keeps there the carrier that opened its node on the network (knock_carrier): a new
        // core knocks over it first, not over a carrier the network cuts
        val knocksSpa2 = outbounds.any { it is Outbound && it.type == "knock" && it._hack_config_map.containsKey("spa_v2") }
        // the sets of the enforced rules have FakeDNS addresses for their names with the user's FakeDNS off too
        // (enforcedRules): the server is then there for them alone, and its addresses are kept as the user's are
        val enforcesByFakeDns = enforcedDNSRuleList.any { it.server == "dns-fake" }
        if (!forTest && (useFakeDns || enforcesByFakeDns || knocksSpa2 || route.rule_set?.any { it.type == "remote" } == true)) {
            if (experimental == null) experimental = ExperimentalOptions()
            experimental.cache_file = CacheFile().apply {
                enabled = true
                path = "cache.db" // relative to the core's no_backup working directory
                if (useFakeDns || enforcesByFakeDns) store_fakeip = true
            }
        }

        for (freedom in arrayOf(TAG_DIRECT, TAG_BYPASS)) outbounds.add(Outbound().apply {
            tag = freedom
            type = "direct"
        })

        // Bypass Lookup for the first profile
        bypassDNSBeans.forEach {
            var serverAddr = it.serverAddress

            if (it is ConfigBean) {
                var config = mutableMapOf<String, Any>()
                config = gson.fromJson(it.config, config.javaClass)
                config["server"]?.apply {
                    serverAddr = toString()
                }
            }

            if (!serverAddr.isIpAddress()) {
                domainListDNSDirectForce.add("full:${serverAddr}")
            }
        }

        remoteDns.forEach {
            var address = it
            if (address.contains("://")) {
                address = address.substringAfter("://")
            }
            "https://$address".toHttpUrlOrNull()?.apply {
                if (!host.isIpAddress()) {
                    domainListDNSDirectForce.add("full:$host")
                }
            }
        }

        dns.servers.add(DNSServerOptions.fromAddress("local", "dns-local", null, null))
        dns.servers.add(DNSServerOptions.fromAddress(
            directDNS.firstOrNull() ?: throw Exception("No direct DNS, check your settings!"),
            "dns-direct", null, "dns-local"
        ))
        val dohOfNode = nodeDoh
        if (!forTest && dohOfNode != null) dns.servers.add(nodeDohServer(dohOfNode.first, dohOfNode.second))
        else if (!forTest) {
            if (remoteDns.isEmpty()) throw Exception("No remote DNS, check your settings!")
            fun remoteServer(address: String, tag: String) = DNSServerOptions.fromAddress(
                address, tag, TAG_PROXY, "dns-direct"
            ).apply {
                // the same resolver over a TCP transport: UDP, DoQ and DoH3 cannot pass a DNS tunnel
                if (tunnelledHop) when (type) {
                    "udp" -> type = "tcp"
                    // a DoQ or DoH3 port is not the DoT or DoH port: back to the default
                    "quic" -> {
                        type = "tls"
                        server_port = null
                    }

                    "h3" -> {
                        type = "https"
                        server_port = null
                    }
                }
            }
            // a line each: one is dns-remote itself; more are dns-remote-1..N, asked in order by dns-remote, a
            // fallback server of the core fork's that moves on when one fails or keeps silent. Not in an export: a
            // core of sing-box's own has no fallback, an export keeps the first line. A line after the first is a
            // server only where the proxy carries it: local or dhcp:// is the system's resolver, which goes around
            // the proxy whatever its detour (the names would leave outside the tunnel), and a line the build cannot
            // read is left out too, said in the log: the build took the first line alone before, the rest never
            // fails it
            val remoteLines = if (forExport) remoteDns.take(1) else remoteDns
            val members = mutableListOf(remoteServer(remoteLines[0], "dns-remote"))
            for (address in remoteLines.drop(1)) {
                val server = try {
                    remoteServer(address, "dns-remote")
                } catch (e: Exception) {
                    Logs.w("remote DNS: $address left out: ${e.message}")
                    continue
                }
                if (server.type == "local") {
                    Logs.w("remote DNS: $address left out: the system's resolver does not go through the proxy")
                    continue
                }
                members += server
            }
            if (members.size == 1) dns.servers.add(members[0])
            else {
                members.forEachIndexed { i, member -> member.tag = "dns-remote-${i + 1}" }
                dns.servers.add(DNSServerOptions().apply {
                    type = "fallback"
                    tag = "dns-remote"
                    _hack_config_map["servers"] = members.map { it.tag }
                    // a DNS tunnel's first query (the name, the dial, TLS, all through the tunnel) takes longer
                    // than the core's 4 s: cut short, the connection half made would be thrown away
                    if (tunnelledHop) _hack_config_map["timeout"] = "8s"
                })
                dns.servers.addAll(members)
            }
        }

        // server address lookups go straight to a transport, so they need the direct strategy
        autoDnsDomainStrategy(settings.domainStrategy("dns-direct"))?.let { strategy ->
            dns.servers.forEach {
                val resolver = it.domain_resolver ?: return@forEach
                it.domain_resolver = null
                it._hack_config_map["domain_resolver"] = mapOf("server" to resolver, "strategy" to strategy)
            }
            route.default_domain_resolver = null
            route._hack_config_map["default_domain_resolver"] =
                mapOf("server" to "dns-direct", "strategy" to strategy)
        }

        // an echo no outbound carries is refused instead of answered by the TUN in the destination's name (an option,
        // off by default): a ping through the proxy then shows no answer, not the phone's own few milliseconds.
        // What rules send to direct (the LAN, bypasses) and a naive with icmp carry it as before. A field of the
        // core fork's: not in an export
        if (!forTest && !forExport && settings.icmpNoLocalReply) route._hack_config_map["icmp_no_local_reply"] = true

        dns.final_ = if (forTest) "dns-direct" else "dns-remote"

        // the enforced rules' DNS rules, whatever «DNS routing» says, then the user's own
        dns.rules.addAll(enforcedDNSRuleList)
        // dns object user rules
        if (enableDnsRouting) {
            userDNSRuleList.forEach {
                if (!it.checkEmpty()) dns.rules.add(it)
            }
        }

        // the mesh arrives at 127.0.0.1: never at this app's own listeners (the local proxy, the Clash API, the plugins'
        // SOCKS and forwarding ports, the slipstream clients'), whatever their password (S7)
        fun ownListenPorts() = (inbounds.mapNotNull {
            (it as? Inbound_MixedOptions)?.listen_port ?: (it as? Inbound_DirectOptions)?.listen_port
        } + externalIndexMap.flatMap { it.chain.keys } + slipstreamLaunches.map { it.localPort } +
                listOfNotNull(9090.takeIf { experimental?.clash_api != null })).distinct()

        // lan-v1 §5: the devices' names answered here, from the list; nothing under niko.internal ever goes out, with a
        // LAN or without one (an unknown name: NXDOMAIN). AAAA also with IPv6 off: these addresses go through the
        // mesh, not the network
        if (lanNames.isNotEmpty()) {
            dns.servers.add(DNSServerOptions().apply {
                type = "hosts"
                tag = TAG_DNS_LAN
                _hack_config_map["predefined"] = lanNames.mapValues { listOf(it.value) }
            })
            dns.rules.add(0, DNSRule_DefaultOptions().apply {
                domain_suffix = listOf(RayLanNet.ZONE)
                server = TAG_DNS_LAN
            })
        } else if (!forTest) dns.rules.add(0, DNSRule_DefaultOptions().apply {
            domain_suffix = listOf(RayLanNet.ZONE)
            action = "predefined"
            rcode = "NXDOMAIN"
        })

        if (forTest) {
            dns.rules = listOf()
        } else {
            // per-app proxy: an app left out of the VPN, bound to tun0, refused (below the DNS hijack)
            if (isVPN && settings.proxyApps && !settings.allowTethering) route.rules.add(0, outsideVpnGuard())
            // built-in DNS rules
            route.rules.add(0, Rule_DefaultOptions().apply {
                protocol = listOf("dns")
                action = "hijack-dns"
            })
            route.rules.add(0, Rule_DefaultOptions().apply {
                port = listOf(53)
                action = "hijack-dns"
            })
            // sniff must run before protocol matching
            if (needSniff) route.rules.add(0, Rule_DefaultOptions().apply {
                inbound = sniffInbounds(isVPN)
                action = "sniff"
            })
            yggdrasilInboundRule?.let { rule ->
                val meshRules = mutableListOf<Rule_DefaultOptions>()
                if (rule.outbound == TAG_DIRECT) {
                    val own = ownListenPorts()
                    if (own.isNotEmpty()) meshRules += Rule_DefaultOptions().apply {
                        inbound = listOf(TAG_YGGDRASIL)
                        port = own
                        action = "reject"
                    }
                    // the ports the user opened, or every other one
                    val open = MeshPorts.parse(settings.yggdrasilInboundPorts)
                    if (open != null) {
                        meshRules += Rule_DefaultOptions().apply {
                            inbound = listOf(TAG_YGGDRASIL)
                            if (open.ports.isNotEmpty()) port = open.ports
                            if (open.ranges.isNotEmpty()) port_range = open.ranges
                            outbound = TAG_DIRECT
                        }
                        meshRules += Rule_DefaultOptions().apply {
                            inbound = listOf(TAG_YGGDRASIL)
                            action = "reject"
                        }
                    } else meshRules += rule
                } else meshRules += rule
                route.rules.addAll(0, meshRules)
            }
            // the app's rule-set downloads (Libcore.throughCore) to a LAN address: directly where the VPN's routes leave
            // the LAN out, above every rule, as an app's connection to it goes around the VPN; not by the final, the
            // proxy, which can not reach it
            if (isVPN && settings.bypassLan && !forExport) route.rules.add(0, Rule_DefaultOptions().apply {
                inbound = listOf(TAG_RULE_SETS_IN)
                ip_is_private = true
                outbound = TAG_BYPASS
            })
            if (settings.bypassLanInCore) {
                route.rules.add(Rule_DefaultOptions().apply {
                    outbound = TAG_BYPASS
                    ip_is_private = true
                })
            }
            // block mcast
            route.rules.add(Rule_DefaultOptions().apply {
                ip_cidr = listOf("224.0.0.0/3", "ff00::/8")
                source_ip_cidr = listOf("224.0.0.0/3", "ff00::/8")
                action = "reject"
            })
            // QUIC that would reach the final outbound, the proxy, refused with an ICMP unreachable (the user's rules
            // to the proxy got a copy of their own above them; what they send elsewhere keeps it): by the sniffed
            // protocol, else UDP 443 (a WireGuard on 443 then goes too)
            if (refuseQuic) route.rules.add(quicRefusal(needSniff))
            // FakeDNS obj
            if (useFakeDns || enforcesByFakeDns) {
                dns.servers.add(DNSServerOptions().apply {
                    type = "fakeip"
                    tag = "dns-fake"
                    inet4_range = "198.18.0.0/15"
                    inet6_range = "fc00::/18"
                })
                // every other name of the VPN's apps: only with the user's FakeDNS
                if (useFakeDns) dns.rules.add(DNSRule_DefaultOptions().apply {
                    inbound = listOf("tun-in")
                    server = "dns-fake"
                    disable_cache = true
                })
                // the host of strict Private DNS resolved for real, above every rule that would give it a fake
                // address: the system keeps what it got for the VPN's network and sends every app's DNS there, and a
                // fake address holds only while the core that gave it remembers it. Not in an exported config: the
                // host may name this install's account (a NextDNS profile's ID); sing-box matches the rule's domain
                // as written against the lower-case name asked
                if (!forExport) device.strictPrivateDnsHost()?.lowercase()?.trimEnd('.')?.takeIf { it.isNotEmpty() }?.let { host ->
                    dns.rules.add(0, DNSRule_DefaultOptions().apply {
                        domain = listOf(host)
                        server = "dns-remote"
                    })
                }
            }
            // force bypass (always top DNS rule)
            if (domainListDNSDirectForce.isNotEmpty()) {
                dns.rules.add(0, DNSRule_DefaultOptions().apply {
                    makeSingBoxRule(domainListDNSDirectForce.toHashSet().toList())
                    server = "dns-direct"
                })
            }
        }
        // lan-v1: to the user's other devices through the node's mesh node, by address and by name (a proxy client's
        // domain; the mesh node looks it up in the names below). Any other name under niko.internal goes nowhere,
        // with a LAN or without one, never to the proxy
        if (!forTest) {
            val byNode = lanNodes.filter { it.spa.nodeId in lanEndpointOf }
            val lanRules = lanEndpoints.map { (tag, neighbours) ->
                Rule_DefaultOptions().apply {
                    ip_cidr = neighbours.distinct().map { "$it/128" }
                    outbound = tag
                }
            } + byNode.mapNotNull { node ->
                val suffixes = RayLanNet.suffixes(lanNames.filterValues { it in ray.lanNeighbours(node, lanNow) })
                if (suffixes.isEmpty()) null else Rule_DefaultOptions().apply {
                    domain_suffix = suffixes
                    outbound = lanEndpointOf.getValue(node.spa.nodeId)
                }
            } + Rule_DefaultOptions().apply {
                domain_suffix = listOf(RayLanNet.ZONE)
                action = "reject"
            }
            // IPv6 off: the VPN takes all of IPv6 for the devices' addresses (else Android would let the rest of the
            // family past the VPN, VpnService): what is not a device's goes nowhere, as before. The experimental
            // mesh node keeps 200::/7
            val ipv6Closed = if (isVPN && lanEndpoints.isNotEmpty() && ipv6Mode == IPv6Mode.DISABLE) listOfNotNull(
                Rule_DefaultOptions().apply {
                    ip_cidr = listOf(YGGDRASIL_PREFIX)
                    outbound = TAG_YGGDRASIL
                }.takeIf { yggdrasilEndpoint != null },
                Rule_DefaultOptions().apply {
                    inbound = listOf("tun-in")
                    ip_version = 6
                    action = "reject"
                },
            ) else emptyList()
            route.rules.addAll(0, lanRules + ipv6Closed)
        }
        // nothing reaches the device through the mesh node of a raycontrol Yggdrasil profile: the node and the mesh
        // behind it would get the device's resolver, its local listeners or the proxy. Above every other rule. On a
        // LAN the user's other devices (the only ones the mesh node lets in) reach the ports the user opened, on
        // 127.0.0.1, never this app's own listeners
        if (yggProfileEndpoints.isNotEmpty()) {
            val lanTags = lanEndpoints.keys
            val open = MeshPorts.parse(settings.lanInboundPorts)
            val meshRules = mutableListOf<Rule_DefaultOptions>()
            if (lanTags.isNotEmpty() && open != null) {
                val own = ownListenPorts()
                if (own.isNotEmpty()) meshRules += Rule_DefaultOptions().apply {
                    inbound = lanTags.toList()
                    port = own
                    action = "reject"
                }
                meshRules += Rule_DefaultOptions().apply {
                    inbound = lanTags.toList()
                    if (open.ports.isNotEmpty()) port = open.ports
                    if (open.ranges.isNotEmpty()) port_range = open.ranges
                    outbound = TAG_DIRECT
                }
            }
            meshRules += Rule_DefaultOptions().apply {
                inbound = yggProfileEndpoints.values.map { it.first }
                action = "reject"
            }
            route.rules.addAll(0, meshRules)
        }
        // slipstream's queries from its mapping ports go out as they are, above the DNS hijack (port 53)
        route.rules.addAll(0, slipstreamRules)

        // the running config: a newer version of a set in its DNS rules that they can not take waits for a restart;
        // the stored ones, `srs:` and `rule-set:` alike (a file of the same URL serves both)
        if (notes) RuleSetFiles.dnsInConfig = dns.rules.filterIsInstance<DNSRule_DefaultOptions>()
            .flatMap { it.rule_set.orEmpty() }.filter(RuleSetFiles::isStored).toSet()

        dns.strategy = autoDnsDomainStrategy(settings.domainStrategy(dns.final_))
        dns.rules.filterIsInstance<DNSRule_DefaultOptions>().forEach { rule ->
            rule.strategy = when (rule.server) {
                "dns-direct", "dns-remote" -> autoDnsDomainStrategy(settings.domainStrategy(rule.server))
                "dns-fake" -> "ipv4_only"
                TAG_DNS_LAN -> "ipv6_only"
                else -> null
            }
        }

        if (!forTest) _hack_custom_config = settings.globalCustomConfig
    }.let {
        val configMap = it.asMap()
        Util.mergeJSON(configMap, proxy.requireBean().customConfigJson)
        // the user's JSON cannot drop or get round the rules the subscription enforces: where it replaced the lists they
        // stood in or put a rule above them, they are put back on top, below what the build put ahead of them (no plan: nothing)
        enforcedKept?.let { kept ->
            // the build's own rules ahead of the first enforced one may stay above them
            val routeRules = it.route.rules
            val dnsRules = it.dns.rules
            reinsertEnforced(
                configMap, kept, it.dns.servers.map { server -> server.asMap() },
                routeRules.takeWhile { r -> kept.route.none { e -> e === r } }.map { r -> r.asMap() },
                dnsRules.takeWhile { r -> kept.dns.none { e -> e === r } }.map { r -> r.asMap() },
            )
        }
        // honest connect: TCP is sniffed on ports 80 and 443 alone, where the app's connection waits for the dial
        // and no rule of the finished config needs more (narrowSniff). A field of the core fork's makes it honest
        // (await_dial), so not in an export
        val honestOff = if (needSniff && !forTest && !forExport && settings.honestConnect) narrowSniff(
            configMap,
            SniffNarrowing(
                inbounds = sniffInbounds(isVPN),
                deferring = listOfNotNull(
                    "tun-in".takeIf { isVPN && settings.tunImplementation == TunImplementation.GVISOR }, TAG_MIXED,
                ),
                isVPN = isVPN,
                awaitsDial = awaitsDial,
                namesOff = honestNamesOff,
                enforcedNamesOff = enforcedNamesOff(
                    isVPN, device.strictPrivateDnsHost() != null,
                    replacesFakeDns(settings.globalCustomConfig) || replacesFakeDns(proxy.requireBean().customConfigJson),
                ),
            ),
        ) else if (!forTest && !forExport && settings.honestConnect) {
            // nothing sniffed: every connection waits for its dial where an outbound waits and the stack lets it
            when {
                !awaitsDial -> HonestOff.NODE
                isVPN && settings.tunImplementation != TunImplementation.GVISOR -> HonestOff.STACK
                else -> null
            }
        } else null
        // variant A once honest connect holds; where the finished config keeps it off (a rule by protocol, the
        // user's JSON), the direct rules' names are the direct DNS's again
        if (honestDirect) {
            if (honestOff == null) honestDirectNames(configMap, honestDirectStrategy) else dropHonestDirectNames(configMap)
        }
        ConfigBuildResult(
            // access from the LAN: the finished rules keep other devices off this device itself
            gson.toJson(configMap.also { if (bind != LOCALHOST && localProxyWanted(isVPN, settings)) guardLanDirect(it) }),
            externalIndexMap,
            proxy.id,
            trafficMap,
            tagMap,
            if (buildSelector) group.id else -1L,
            yggProfileEndpoints.keys.toSet(),
            slipstreamLaunches.toList(),
            naiveDatagramTags.toMap(),
            pluginPasswords.toMap(),
            honestOff,
            enforcedKept?.appSets.orEmpty(),
            attestTags.toMap(),
            attestRelays.toMap(),
            enforcedKept?.outbounds.orEmpty().filter { o -> o.type == "niko-relay" }.map { o -> o.tag },
        )
    }

}

/** Whether a `relay` rule on a relay of the node leads to its entry from this device, or why not ([relayWay]). */
enum class RelayWay {
    /** the set's apps, by this phone's proof ([RelayUse.PROVEN]) */
    ENTRY,

    /** by the sets and the relay's country alone, without a proof ([RelayUse.OPEN]) */
    OPEN,

    /** the set's apps by the proof, the rest of the set without one */
    BOTH,

    /** the relay is not the node's, has no entry this client reads, or is not used by its address or its id */
    NO_ENTRY,

    /** the entry lets in proven phones, and the node asks for no proof */
    NODE_WITHOUT_ATTEST,

    /** the same, and the proof is switched off on this device */
    ATTEST_OFF,

    /** the entry is for apps, and in proxy mode a connection names none (RayRules.relayWay) */
    PROXY_MODE;

    /** the rule leads to the relay */
    val dialled get() = this == ENTRY || this == OPEN || this == BOTH
}

/**
 * The way of the node's relay [id] (relay-entry-v1 §14). By its address: a name would go into the TLS, which the entry
 * takes without one (§4.2). A relay with the node_id of an imported node ([nodes]) is not taken: the phone's proofs to
 * that node would be made with this one's key. An entry that takes a phone without a proof gets none from a phone that has
 * nothing to prove with at [now] ([RayNode.attestProves]): its apps would be refused where the entry lets them in.
 */
internal fun RayNode.relayWay(id: String, nodes: List<RayNode>, now: Long): RelayWay {
    val relay = relays.firstOrNull { it.id == id }
    return when {
        relay?.entry == null || RayNames.addrs(listOf(relay.host)).isEmpty() -> RelayWay.NO_ENTRY
        (nodes + this).any { it.spa.nodeId.equals(relay.spa.nodeId, ignoreCase = true) } -> RelayWay.NO_ENTRY
        relay.entry.unattestedAllowed -> if (attestProves(now)) RelayWay.BOTH else RelayWay.OPEN
        attestUsed != null -> RelayWay.ENTRY
        attest == null -> RelayWay.NODE_WITHOUT_ATTEST
        else -> RelayWay.ATTEST_OFF
    }
}

/** The node's relay [id] where a rule leads to its entry by [use] ([relayWay]), null elsewhere: the rule's fallback then. */
internal fun RayNode.usableEntry(id: String, nodes: List<RayNode>, use: RelayUse, now: Long): RayRelay? {
    val way = relayWay(id, nodes, now)
    val leads = way == RelayWay.BOTH || way == if (use == RelayUse.PROVEN) RelayWay.ENTRY else RelayWay.OPEN
    return if (leads) relays.first { it.id == id } else null
}

/** The [resolve] rule for every connection but those of [uids] and those the [sets] name. */
private fun exceptRelayed(resolve: Rule_DefaultOptions, uids: List<Int>, sets: List<String>) {
    val matches = mapOf("inbound" to resolve.inbound, "network" to resolve.network).filterValues { it != null }
    resolve.inbound = null
    resolve.network = null
    resolve._hack_config_map.putAll(mapOf(
        "type" to "logical", "mode" to "and",
        "rules" to listOfNotNull(
            matches,
            uids.takeIf { it.isNotEmpty() }?.let { mapOf("user_id" to it, "invert" to true) },
            sets.takeIf { it.isNotEmpty() }?.let { mapOf("rule_set" to it, "invert" to true) },
        ),
    ))
}

/** The naive outbound [tag] to the relay's entry, dialled through the [knock] at the relay. */
internal fun relayEntryOutbound(
    tag: String, knock: String, node: RayNode, relay: RayRelay, ray: ConfigRay, now: Long, listsVersion: Long, use: RelayUse,
): Outbound {
    val entry = relay.entry!!
    return Outbound().apply {
        type = "naive"
        this.tag = tag
        _hack_config_map.putAll(buildMap {
            put("server", relay.host.trim('[', ']'))
            put("server_port", entry.port)
            put("username", entry.user)
            // the moment of the next password is the node's time
            put("password", entry.passwordAt(now + node.clockSkew))
            put("tls", mapOf("enabled" to true))
            // Go's []byte: the standard alphabet
            put("exact_certificates", entry.certs.map {
                java.util.Base64.getEncoder().encodeToString(java.util.Base64.getUrlDecoder().decode(it))
            })
            // the destination's refusal comes as the dial's error, apart from the entry's own
            put("await_dial", true)
            // the entry takes UDP as HTTP/3 datagrams alone (§7.5); without it the core refuses the apps' UDP
            if (entry.udp) put("udp_datagram", true)
            if (use == RelayUse.PROVEN) put("attest", buildMap {
                put("node_id", relay.spa.nodeId)
                if (listsVersion > 0) put("lists_version", listsVersion)
                if (!entry.unattestedAllowed) put("unattested_deny", true)
            })
            putAll(RayNaiveWindow.options(ray.naiveWindow(null), false))
            put("detour", knock)
        })
    }
}

/** a literal address in 200::/7 */
fun String.isYggdrasilAddress(): Boolean {
    val host = trim().removePrefix("[").removeSuffix("]")
    if (!host.contains(':')) return false
    val first = host.substringBefore(':').ifEmpty { return false }
    val value = first.toIntOrNull(16) ?: return false
    // 200::/7: the first 16 bits are 0x0200-0x03ff
    return value in 0x200..0x3ff && host.isIpAddress()
}

/**
 * The rotating port of a raycontrol UDP service (spa-v2.md §11) for a Hysteria2 row of the node's subscription:
 * the row's key names the service. Null for other profiles, or when the profile hops ports itself.
 */
/**
 * What a raycontrol node needs on an outbound's TLS: post-quantum key exchange only, no fallback to classical groups.
 * TLS offers X25519MLKEM768 alone (Go TLS: Hysteria2, TUIC, XHTTP over HTTP/3; uTLS takes the Chrome fingerprint and
 * drops its other groups); REALITY requires the hybrid share. naive (Chromium, cronet) offers it by default and takes
 * none of these settings.
 */
internal fun nodeTlsTweaks(outboundType: String?, tls: Map<*, *>?, replacedFingerprint: (Any?) -> Unit = {}): Map<String, Any> {
    if (outboundType == "naive" || tls?.get("enabled") != true) return emptyMap()
    val tweaks = mutableMapOf<String, Any>()
    // only the Chrome fingerprint of our uTLS carries an X25519MLKEM768 share: any other (firefox, safari, random, ...)
    // would fail every handshake to the node
    val utls = tls["utls"] as? Map<*, *>
    if (utls?.get("enabled") == true && utls["fingerprint"] != "chrome") {
        replacedFingerprint(utls["fingerprint"])
        tweaks["utls"] = mapOf("fingerprint" to "chrome")
    }
    if ((tls["reality"] as? Map<*, *>)?.get("enabled") == true) {
        tweaks["reality"] = mapOf("key_share" to "hybrid")
    } else {
        tweaks["curve_preferences"] = listOf("X25519MLKEM768")
    }
    return tweaks
}

/** How long the spare connection to a node stays open unused (the owner's decision of 2026-11-19: 10-15 s). */
internal const val NODE_PREWARM_IDLE = "12s"

/**
 * The core's prewarm for an outbound to a raycontrol node: VLESS with REALITY straight over TCP, where the next
 * request then goes out on a connection already through TCP and the REALITY handshake (protocol/vless/prewarm.go of
 * the core). The node's Xray waits 60 s for the request after the handshake. Null for anything else: a transport
 * (XHTTP, ...) keeps connections of its own, and other servers' patience is not known.
 */
internal fun nodePrewarm(outboundType: String?, outbound: Map<*, *>): String? {
    if (outboundType != "vless" || outbound["transport"] != null) return null
    val tls = outbound["tls"] as? Map<*, *> ?: return null
    if (tls["enabled"] != true || (tls["reality"] as? Map<*, *>)?.get("enabled") != true) return null
    return NODE_PREWARM_IDLE
}

/**
 * Whether a naive outbound over QUIC is to take the phone's roots as it does over HTTP/2: only where the setting of
 * trusted roots is the system's store (under the lists naive gets none of the phone's roots, and the option would
 * mean nothing), the switch is on and the profile is QUIC.
 */
internal fun naiveQuicPhoneRoots(rootStore: String?, switchOn: Boolean, proto: String?): Boolean =
    switchOn && rootStore == "system" && proto == "quic"

/**
 * Whether a route rule without domains takes the DNS of its apps along: only a rule that is its apps alone. One that
 * also names addresses, ports, a network, sources or protocols matches some of the apps' connections, not their
 * names (ThroneForAndroid aaef218 found it in NekoBox's code).
 */
internal fun dnsFollowsAppRule(
    ip: String, port: String, sourcePort: String, network: String, source: String, protocol: String,
): Boolean = listOf(ip, port, sourcePort, network, source, protocol).all { it.isBlank() }

/** Why an outbound cannot be held to key pins, null when it can. */
internal fun pinRefusal(outboundType: String?, external: Boolean, tls: Map<*, *>?): String? = when {
    external || outboundType !in TLS_PIN_TYPES -> "not supported for this profile type"
    tls?.get("enabled") != true -> "the profile does not use TLS"
    (tls["reality"] as? Map<*, *>)?.get("enabled") == true -> "not supported with REALITY"
    // Chromium pins a key to a name, never to an address
    outboundType == "naive" && (tls["server_name"] as? String).isNullOrBlank() -> "naive needs a server name (SNI)"
    else -> null
}

/**
 * The TLS options that hold an outbound to the key [pins] of its server (the profile's own, or a raycontrol row's
 * `niko-pin`, cert-pin-v1). Go TLS takes the pin in place of CA verification, and sing-box rejects it next to a custom
 * CA: that one goes. naive (Chromium) checks the pin besides the chain, against the profile's own roots too.
 */
internal fun pinTlsTweaks(outboundType: String?, pins: String): Map<String, Any> = buildMap {
    put("certificate_public_key_sha256", parseCertificatePins(pins))
    if (outboundType != "naive") put("certificate", emptyList<String>())
}

/**
 * The TLS of a node's DoH: its name, post-quantum key exchange only and, when its row carries them (cert-pin-v1), the
 * site's key pins, which Go TLS takes in place of the chain.
 */
internal fun nodeDohTls(name: String, pins: String?): Map<String, Any> = buildMap {
    put("enabled", true)
    put("server_name", name)
    put("curve_preferences", listOf("X25519MLKEM768"))
    if (!pins.isNullOrBlank()) put("certificate_public_key_sha256", parseCertificatePins(pins))
}

/**
 * The tweaks over an outbound's own TLS map, when it keeps one among its raw options (naive): a tweak never drops
 * what the outbound set. A typed outbound has none there, and its TLS object takes the tweaks when it is written out.
 */
internal fun mergeTls(own: Map<*, *>?, tweaks: Map<String, Any>): Map<String, Any?> {
    if (own == null) return tweaks
    return own.entries.associate { it.key.toString() to it.value } + tweaks
}

private fun rotatingUdpPorts(ray: ConfigRay, node: RayNode, entity: ProxyEntity, bean: AbstractBean): List<Map<String, Any>>? {
    if (bean !is HysteriaBean || bean.serverPorts.contains(',') || bean.serverPorts.contains('-')) return null
    val (owner, key) = ray.ownerOf(entity.id) ?: return null
    if (owner.spa.nodeId != node.spa.nodeId) return null
    // a service that looks like a site's HTTP/3 stays on its port (spa-v2.md §11): the row's own link says so
    if (owner.links[key]?.activeLink?.let(RayRows::fixedPort) == true) return null
    val svc = key.substringBefore('#').toIntOrNull() ?: return null
    val ports = node.services.firstOrNull { it.id == svc }?.ports ?: return null
    val port = bean.serverPorts.trim().toIntOrNull() ?: return null
    return listOf(mapOf("port" to port, "port_key" to ports.portKey, "port_base" to ports.portBase, "port_range" to ports.portRange))
}

/**
 * The node's DoH as the remote DNS (raycontrol niko-r3-note.md §2 p. 2): RFC 8484 over h2 to the node, through the
 * knock that opens it, with the DoH name as SNI and post-quantum key exchange only. A node with a name (names-v1) is
 * dialled by it as its rows are: the knock resolves the name once per attempt and takes only the node's addresses
 * (node_addresses), its own as the fallback; none of the system's resolving before it ([nodeDohDial]).
 */
private fun nodeDohServer(node: RayNode, knockTag: String): DNSServerOptions {
    val url = node.doh!!.toHttpUrlOrNull() ?: throw Exception("raycontrol node ${node.host}: bad DoH URL")
    val (host, resolver) = nodeDohDial(node.host, node.reachName)
    return DNSServerOptions().apply {
        type = "https"
        tag = "dns-remote"
        server = host
        server_port = url.port
        path = url.encodedPath + (url.encodedQuery?.let { "?$it" } ?: "")
        detour = knockTag
        resolver?.let { domain_resolver = it }
        _hack_config_map["tls"] = nodeDohTls(url.host, node.dohPins)
    }
}

/**
 * Where the node's DoH dials and who resolves it: the node's name for the knock to resolve (names-v1, its addresses
 * known), else its host, a name of which only the direct DNS can resolve (a node before names-v1), an address none.
 */
internal fun nodeDohDial(host: String, reachName: String?): Pair<String, String?> = when {
    reachName != null -> reachName to null
    host.isIpAddress() -> host to null
    else -> host to "dns-direct"
}
