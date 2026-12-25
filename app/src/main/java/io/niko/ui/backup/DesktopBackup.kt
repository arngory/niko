package io.niko.ui.backup

import com.google.gson.JsonArray
import com.google.gson.JsonObject
import io.niko.GroupType
import io.niko.Key
import io.niko.database.ProxyEntity
import io.niko.database.ProxyGroup
import io.niko.database.RuleEntity
import io.niko.database.SagerDatabase
import io.niko.database.preference.KeyValuePair
import io.niko.database.preference.PublicDatabase
import io.niko.fmt.AbstractBean
import io.niko.fmt.TypeMap
import io.niko.fmt.internal.ChainBean
import io.niko.raycontrol.RayNodes
import io.niko.ui.settings.SettingKeys
import io.niko.utils.JavaUtil
import java.time.Instant

/**
 * The backup a computer's Niko reads (niko-desktop's lib/platform/config_backup.dart, `niko-desktop-backup` 1): the
 * user's groups with their profiles, subscriptions by their addresses, the rules and the settings both have. Its import
 * adds to what the computer has and replaces nothing. What means nothing there, or another thing, is left out and
 * counted ([Written]): a raycontrol node's group (a computer takes an invite of its own), plugins' profiles, a rule of
 * chosen apps, a rule to a profile that is not in the file; a chain, or a group with a front or a landing proxy, whose hop
 * is not in the file: its profiles would connect without a word past the hop that hides the address.
 *
 * A chain's `hops` and a group's `frontProfileIndex` and `landingProfileIndex` are places in the file's profiles. A
 * computer before 1.73.0 knows nothing of the latter two and would do just that: a file with them is of version 2, which
 * it refuses with a word of its update.
 */
object DesktopBackup {

    const val FORMAT = "niko-desktop-backup"
    private const val VERSION = 1
    private const val VERSION_HOPS = 2

    /** The most a computer reads (niko-desktop's backupMaxBytes). */
    const val MAX_BYTES = 4 * 1024 * 1024

    /** The file, and what was left out of it: raycontrol [nodes], and [other] profiles, groups and rules. */
    class Written(val text: String, val nodes: Int, val other: Int)

    private enum class Kind { FLAG, NUMBER, TEXT }

    // the settings a computer has under the same meaning, by its names: not the phone's TUN, its MTU nor the log
    private val settings = mapOf(
        Key.IPV6_MODE to ("ipv6Mode" to Kind.NUMBER),
        Key.REMOTE_DNS to ("remoteDns" to Kind.TEXT),
        Key.DIRECT_DNS to ("directDns" to Kind.TEXT),
        Key.ENABLE_FAKEDNS to ("enableFakeDns" to Kind.FLAG),
        SettingKeys.STRATEGY_REMOTE to ("domainStrategyForRemote" to Kind.TEXT),
        SettingKeys.STRATEGY_DIRECT to ("domainStrategyForDirect" to Kind.TEXT),
        SettingKeys.STRATEGY_SERVER to ("domainStrategyForServer" to Kind.TEXT),
        Key.DNS_OPTIMISTIC_CACHE to ("dnsOptimisticCache" to Kind.FLAG),
        Key.ENABLE_DNS_ROUTING to ("enableDnsRouting" to Kind.FLAG),
        Key.BYPASS_LAN_IN_CORE to ("bypassLanInCore" to Kind.FLAG),
        Key.TRAFFIC_SNIFFING to ("trafficSniffing" to Kind.NUMBER),
        Key.RESOLVE_DESTINATION to ("resolveDestination" to Kind.FLAG),
        Key.REFUSE_QUIC_OVER_STREAMS to ("refuseQuicOverStreams" to Kind.FLAG),
        Key.ICMP_NO_LOCAL_REPLY to ("icmpNoLocalReply" to Kind.FLAG),
        Key.RULE_SET_UPDATE_HOURS to ("ruleSetUpdateHours" to Kind.NUMBER),
        Key.DPI_DIRECT to ("dpiDirect" to Kind.NUMBER),
        Key.DPI_DIRECT_PRESET to ("dpiDirectPreset" to Kind.TEXT),
        Key.DPI_DIRECT_CUSTOM to ("dpiDirectCustom" to Kind.TEXT),
        Key.CONNECTION_TEST_URL to ("connectionTestURL" to Kind.TEXT),
        Key.HONEST_CONNECT to ("honestConnect" to Kind.FLAG),
        Key.RAYCONTROL_DNSTT_RESOLVER to ("raycontrolDnsttResolver" to Kind.TEXT),
        Key.RAYCONTROL_MASTERDNS_RESOLVERS to ("raycontrolMasterDnsResolvers" to Kind.TEXT),
        Key.RAYCONTROL_AUTO_SWITCH to ("raycontrolAutoSwitch" to Kind.FLAG),
    )

    /** [parts] of what the app has. Reads the database: not on the main thread. */
    fun write(parts: Set<BackupPart>): Written {
        val profiles = BackupPart.PROFILES in parts
        return build(
            if (profiles) SagerDatabase.groupDao.allGroups() else emptyList(),
            if (profiles) SagerDatabase.proxyDao.getAll() else emptyList(),
            if (BackupPart.RULES in parts) SagerDatabase.rulesDao.allRules() else emptyList(),
            if (BackupPart.SETTINGS in parts) PublicDatabase.kvPairDao.all() else emptyList(),
            RayNodes::ownsGroup,
            Instant.now(),
        )
    }

    fun build(
        groups: List<ProxyGroup>,
        profiles: List<ProxyEntity>,
        rules: List<RuleEntity>,
        settings: List<KeyValuePair>,
        nodeGroup: (Long) -> Boolean,
        now: Instant,
    ): Written {
        var other = 0
        // a node's profiles come to the computer by an invite
        val (ofNodes, own) = groups.partition { nodeGroup(it.id) }
        val ids = profiles.mapTo(HashSet()) { it.id }
        // resolveChain's: a proxy that is deleted adds nothing
        fun hops(group: ProxyGroup) = listOf(group.frontProxy, group.landingProxy).filter { it in ids }

        // what goes into the file: one left out for want of its hops takes along those that go through it
        val written = own.filterTo(LinkedHashSet()) { it.type != GroupType.SUBSCRIPTION || address(it) != null }
        val beans = HashMap<Long, AbstractBean>()
        val fetched = own.filter { it.type == GroupType.SUBSCRIPTION }.mapTo(HashSet()) { it.id }
        val basic = own.mapTo(HashSet()) { it.id } - fetched
        for (profile in profiles) {
            if (profile.groupId !in basic || typeOf(profile) == null) continue
            runCatching { profile.requireBean() }.getOrNull()?.let { beans[profile.id] = it }
        }
        val groupOf = profiles.associate { it.id to it.groupId }
        do {
            val lost = written.filter { group -> hops(group).any { it !in beans } }
            written -= lost.toSet()
            val there = written.mapTo(HashSet()) { it.id }
            val gone = beans.filter { (id, bean) -> groupOf[id] !in there || bean is ChainBean && bean.proxies.any { it !in beans } }.keys
            beans -= gone.toSet()
        } while (lost.isNotEmpty() || gone.isNotEmpty())
        val inFile = profiles.sortedBy { it.userOrder }.filter { it.id in beans }
        val profileIndex = inFile.withIndex().associate { (i, profile) -> profile.id to i }

        val elsewhere = fetched + ofNodes.map { it.id }
        other += own.count { it.type == GroupType.SUBSCRIPTION && it !in written }
        other += profiles.count { it.groupId !in elsewhere && it.id !in beans }

        val groupsJson = JsonArray()
        val groupIndex = HashMap<Long, Int>()
        for (group in written) {
            val json = JsonObject()
            json.addProperty("name", group.name.orEmpty())
            if (group.autoSelect) json.addProperty("autoSelect", true)
            profileIndex[group.frontProxy]?.let { json.addProperty("frontProfileIndex", it) }
            profileIndex[group.landingProxy]?.let { json.addProperty("landingProfileIndex", it) }
            if (group.type == GroupType.SUBSCRIPTION) {
                val sub = group.subscription
                json.addProperty("subscription", true)
                json.add("info", JsonObject().apply {
                    addProperty("link", address(group))
                    addProperty("autoUpdate", sub?.autoUpdate ?: false)
                    addProperty("autoUpdateDelay", sub?.autoUpdateDelay ?: 0)
                    addProperty("deduplication", sub?.deduplication ?: false)
                    addProperty("forceResolve", sub?.forceResolve ?: false)
                    addProperty("updateWhenConnectedOnly", sub?.updateWhenConnectedOnly ?: false)
                    addProperty("customUserAgent", sub?.customUserAgent.orEmpty())
                })
            } else {
                json.addProperty("ungrouped", group.ungrouped)
                groupIndex[group.id] = groupsJson.size()
            }
            groupsJson.add(json)
        }

        val profilesJson = JsonArray()
        for (profile in inFile) {
            val bean = beans.getValue(profile.id)
            // as shared/golden/links holds the beans, and the computer's service reads them
            val beanJson = JavaUtil.gson.toJsonTree(bean).asJsonObject
            profilesJson.add(JsonObject().apply {
                addProperty("groupIndex", groupIndex[profile.groupId])
                addProperty("type", typeOf(profile))
                if (bean is ChainBean) {
                    beanJson.remove("proxies")
                    add("hops", JsonArray().apply { bean.proxies.forEach { add(profileIndex[it]) } })
                }
                // in one line: gson's own are indented, and each of their breaks is escaped here
                addProperty("beanJson", beanJson.toString())
            })
        }

        val rulesJson = JsonArray()
        for (rule in rules) {
            val target = profileIndex[rule.outbound]
            // without its apps a rule would take all of the traffic
            if (rule.packages.isNotEmpty() || rule.outbound > 0 && target == null) {
                other++
                continue
            }
            rulesJson.add(JsonObject().apply {
                addProperty("name", rule.name)
                addProperty("enabled", rule.enabled)
                addProperty("domains", rule.domains)
                addProperty("ip", rule.ip)
                addProperty("port", rule.port)
                addProperty("sourcePort", rule.sourcePort)
                addProperty("network", rule.network)
                addProperty("source", rule.source)
                addProperty("protocol", rule.protocol)
                addProperty("dpiBypass", rule.dpiBypass)
                addProperty(
                    "outbound",
                    when {
                        target != null -> "profile"
                        rule.outbound == -1L -> "direct"
                        rule.outbound == -2L -> "block"
                        else -> "proxy"
                    },
                )
                if (target != null) addProperty("outboundProfileIndex", target)
                addProperty("config", rule.config)
            })
        }

        val settingsJson = JsonObject()
        for (pair in settings) {
            val (name, kind) = this.settings[pair.key] ?: continue
            // what the user changed alone: a default written by the settings' screen is no choice
            when (kind) {
                Kind.FLAG -> pair.boolean?.takeIf { it != (SettingKeys.defaults[pair.key] ?: false) }
                    ?.let { settingsJson.addProperty(name, it) }
                Kind.NUMBER -> pair.string?.takeIf { it != SettingKeys.defaults[pair.key] }?.toIntOrNull()
                    ?.let { settingsJson.addProperty(name, it) }
                Kind.TEXT -> pair.string?.takeIf { it != (SettingKeys.defaults[pair.key] ?: "") }
                    ?.let { settingsJson.addProperty(name, it) }
            }
        }

        val file = JsonObject().apply {
            addProperty("format", FORMAT)
            addProperty("version", if (written.any { hops(it).isNotEmpty() }) VERSION_HOPS else VERSION)
            addProperty("exportedAt", now.toString())
            add("groups", groupsJson)
            add("profiles", profilesJson)
            add("rules", rulesJson)
            add("settings", settingsJson)
        }
        return Written(JavaUtil.gson.toJson(file), ofNodes.size, other)
    }

    // a file of the phone's (content://) is no address elsewhere
    private fun address(group: ProxyGroup): String? = group.subscription?.link
        ?.takeIf { it.startsWith("https://", true) || it.startsWith("http://", true) }

    // the type's name in the computer's store (libcore/nikofmt/types.go); null for a plugin's, which it has not
    private fun typeOf(profile: ProxyEntity): String? = when (profile.type) {
        ProxyEntity.TYPE_NEKO -> null
        ProxyEntity.TYPE_SHADOWTLS -> "shadowtls"
        ProxyEntity.TYPE_CHAIN -> "chain"
        else -> TypeMap.reversed[profile.type]
    }
}
