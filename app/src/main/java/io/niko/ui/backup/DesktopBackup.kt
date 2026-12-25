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
import io.niko.fmt.TypeMap
import io.niko.raycontrol.RayNodes
import io.niko.ui.settings.SettingKeys
import io.niko.utils.JavaUtil
import java.time.Instant

/**
 * The backup a computer's Niko reads (niko-desktop's lib/platform/config_backup.dart, `niko-desktop-backup` 1): the
 * user's groups with their profiles, subscriptions by their addresses, the rules and the settings both have. Its import
 * adds to what the computer has and replaces nothing. What means nothing there, or another thing, is left out and
 * counted ([Written]): a raycontrol node's group (a computer takes an invite of its own), chains, ShadowTLS and plugins'
 * profiles, a rule of chosen apps, a rule to a profile that is not in the file; a group with a front or a landing proxy,
 * which a computer's group has not: its profiles would connect without a word past the hop that hides the address.
 */
object DesktopBackup {

    const val FORMAT = "niko-desktop-backup"
    const val VERSION = 1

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
        var nodes = 0
        var other = 0
        val groupsJson = JsonArray()
        val groupIndex = HashMap<Long, Int>()
        // the profiles of these come to the computer another way: a subscription's with its update, a node's by an invite
        val elsewhere = HashSet<Long>()
        val ids = profiles.mapTo(HashSet()) { it.id }
        for (group in groups) {
            val json = JsonObject()
            json.addProperty("name", group.name.orEmpty())
            if (group.autoSelect) json.addProperty("autoSelect", true)
            if (nodeGroup(group.id)) {
                nodes++
                elsewhere += group.id
                continue
            }
            // resolveChain's: a proxy that is deleted adds nothing
            val hops = group.frontProxy in ids || group.landingProxy in ids
            // its profiles are counted below, as those of no group in the file
            if (hops && group.type != GroupType.SUBSCRIPTION) continue
            if (group.type == GroupType.SUBSCRIPTION) {
                elsewhere += group.id
                if (hops) {
                    other++
                    continue
                }
                val sub = group.subscription
                val link = sub?.link.orEmpty()
                // a file of the phone's (content://) is no address elsewhere
                if (!link.startsWith("https://", true) && !link.startsWith("http://", true)) {
                    other++
                    continue
                }
                json.addProperty("subscription", true)
                json.add("info", JsonObject().apply {
                    addProperty("link", link)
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
        val profileIndex = HashMap<Long, Int>()
        for (profile in profiles.sortedBy { it.userOrder }) {
            if (profile.groupId in elsewhere) continue
            val group = groupIndex[profile.groupId]
            // what the computer has a form for (libcore/nikofmt/types.go): no chain, no ShadowTLS, no plugin's
            val type = TypeMap.reversed[profile.type]?.takeIf { profile.type != ProxyEntity.TYPE_NEKO }
            val bean = if (group == null || type == null) null else runCatching { profile.requireBean() }.getOrNull()
            if (bean == null) {
                other++
                continue
            }
            profileIndex[profile.id] = profilesJson.size()
            profilesJson.add(JsonObject().apply {
                addProperty("groupIndex", group)
                addProperty("type", type)
                // as shared/golden/links holds the beans, and the computer's service reads them
                // in one line: gson's own are indented, and each of their breaks is escaped here
                addProperty("beanJson", JavaUtil.gson.toJsonTree(bean).toString())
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
            addProperty("version", VERSION)
            addProperty("exportedAt", now.toString())
            add("groups", groupsJson)
            add("profiles", profilesJson)
            add("rules", rulesJson)
            add("settings", settingsJson)
        }
        return Written(JavaUtil.gson.toJson(file), nodes, other)
    }
}
