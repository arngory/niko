package io.niko.fmt

import com.google.gson.JsonArray
import com.google.gson.JsonObject
import com.google.gson.JsonParser
import io.niko.RuleSetFiles
import io.niko.SingBoxOptions.DNSRule_DefaultOptions
import io.niko.SingBoxOptions.Outbound
import io.niko.SingBoxOptions.RuleSet
import io.niko.SingBoxOptions.Rule_DefaultOptions

/**
 * The rules a subscription enforces (raycontrol's rules-v1 §6, docs/research/routing-apps.md §5): the node's
 * administrator sets them, they stand above the user's own rules, in their order. libcore/nikorules checks the lists,
 * finds each rule's set and decides what the rule does now; the plan is its answer for the node of the running
 * profile, and the build only writes it down. What a rule does ([Rule.action], the plan's `do`):
 * - [REJECT]: `block`, and a `relay` whose entry does not answer and whose fallback is none;
 * - [PROXY]: `node`, and a `relay` falling back to the node: through the profile's proxy outbound;
 * - [DIRECT]: `direct`, past the tunnel;
 * - [NONE]: nothing for now (its set not found or not here yet, the rule dropped, a `direct` waiting for the sets of
 *   the rules above it): no rule, and its neighbours stay.
 *
 * Of the plan's JSON the build reads `do`, `tag`, `path`, `kinds` and `packages` of each rule, in the array's order,
 * and what leads to a relay (`action`, `state`, `relay`, `adaptive`, `inside`); the rest (`set`, `reason`, …) is for the
 * screens. libcore/nikoconf's config_enforce.go reads the
 * same and gives the same rules: shared/golden/config/rules-enforce-* hold the two together.
 */
class EnforcePlan(
    val rules: List<Rule>,
    // the version of the lists manifest the sets come from, 0 with none: naive's attest sends it beside a flow's set
    // (Niko-Lists-Version, app-attest-v1 §5)
    val manifest: Long = 0,
) {

    /**
     * A rule of the plan: [tag] is its set's tag, which names its rule-set in the config ([enforcedTag]), [path] is
     * the set's checked file (a binary `.srs`),
     * [kinds] what it holds (RuleSetFiles.HAS_DOMAIN, HAS_IP) and [packages] the apps of the set's entries that
     * passed their check on this phone (installed, and signed with the entries' certificate): the build trusts them as
     * given.
     */
    class Rule(
        val action: String, val tag: String, val path: String, val kinds: Int, val packages: List<String>,
        // the relay's id of a `relay` rule in force; [action] is then its fallback, REJECT or PROXY
        val relay: String? = null,
        // of such a rule: the administrator's adaptive mode (rules-v1 §6.2)
        val adaptive: Boolean = false,
        // the lists have the set as inside-only, as a relay's always is
        val inside: Boolean = relay != null,
    )

    companion object {
        const val REJECT = "reject"
        const val PROXY = "proxy"
        const val DIRECT = "direct"
        const val NONE = "none"

        /**
         * The plan of its JSON (libcore's RulesPlan), null for a blank one. A rule without its `do` does nothing; a
         * text that is not a plan throws: no plan read is not «no rules».
         */
        fun parse(json: String?): EnforcePlan? {
            if (json.isNullOrBlank()) return null
            return of(JsonParser.parseString(json).asJsonObject)
        }

        fun of(plan: JsonObject): EnforcePlan {
            fun JsonObject.text(name: String) = get(name)?.takeIf { it.isJsonPrimitive }?.asString.orEmpty()
            val rules = (plan.get("rules") as? JsonArray)?.map { it.asJsonObject }.orEmpty()
            return EnforcePlan(rules.map { rule ->
                val relay = rule.text("relay").takeIf { it.isNotEmpty() && rule.text("action") == "relay" && rule.text("state") == "ok" }
                Rule(
                    action = rule.text("do").ifEmpty { NONE },
                    tag = rule.text("tag"),
                    path = rule.text("path"),
                    kinds = rule.get("kinds")?.takeIf { it.isJsonPrimitive }?.asInt ?: 0,
                    packages = (rule.get("packages") as? JsonArray)?.map { it.asString }.orEmpty(),
                    relay = relay,
                    adaptive = relay != null && rule.text("adaptive") == "true",
                    inside = relay != null || rule.text("inside") == "true",
                )
            }, manifest = runCatching { plan.get("manifest")?.asLong }.getOrNull()?.takeIf { it > 0 } ?: 0)
        }
    }
}

/** How a config goes to a relay's entry: with this phone's proof, or without one, which the entry has to allow. */
internal enum class RelayUse { PROVEN, OPEN }

/**
 * What the plan gives the config: its rule-sets, its route rules and their DNS rules, each in the plan's order, and
 * the rules that do something and were left out ([leftOut]), for the build to tell.
 */
internal class EnforcedRules(
    val ruleSets: List<RuleSet>,
    val route: List<Rule_DefaultOptions>,
    val dns: List<DNSRule_DefaultOptions>,
    val leftOut: List<ConfigWarning.EnforcedRuleLeftOut> = emptyList(),
    // app-attest-v1 §5: the sets on rules of their checked apps through the proxy, and those apps' uids, for libcore
    // (Libcore.setAttestAppSets), which leaves a set on no other rule of the config
    val appSets: Map<String, List<Int>> = emptyMap(),
    // the apps, and the sets' tags, that go to a relay's entry
    val relayUids: List<Int> = emptyList(),
    val relaySets: List<String> = emptyList(),
) {
    /** the outbounds the rules name and the build made for them (the relay's entry): not the profile's */
    var outbounds: List<Outbound> = emptyList()
}

/** What every rule-set of the plan is named by in the config, and nothing of the user's is. */
const val ENFORCED_TAG_PREFIX = "rules:"

/** a set's name: the lists' (an app's own set has a dot in it, `ru.signal`) and `own:` ones; libcore reads 128 bytes */
private val ENFORCED_TAG = Regex("[a-z0-9:-]+(\\.[a-z0-9:-]+)*")
private const val ENFORCED_TAG_MAX = 128

/**
 * The rule-set's tag in the config for a plan's [tag], null for one the build does not take. Always under
 * [ENFORCED_TAG_PREFIX], which the plan's tag may carry already (`rules:ru-inside-only`) or not (`own:acme` gives
 * `rules:own:acme`): whatever the plan says, the name cannot be one of the user's sets (`srs:`, `rule-set:`,
 * `geosite:`, `geoip:`), whose rule the first of two sets with one tag would otherwise take over. A tag of other
 * characters (a path, upper case, spaces), a dot but between two of them, or longer is not a set's name at all.
 */
internal fun enforcedTag(tag: String): String? {
    val name = tag.removePrefix(ENFORCED_TAG_PREFIX)
    return if (name.length <= ENFORCED_TAG_MAX && ENFORCED_TAG.matches(name)) ENFORCED_TAG_PREFIX + name else null
}

/**
 * The plan as the core's rules. For each rule that does something, in the plan's order:
 * - its rule-set, a local binary one by the plan's file. The plan says what is on the disk: the build reads no file;
 * - with packages in VPN mode, a rule of those apps alone, by `user_id` as the user's own per-app rules are (the
 *   uid the phone gives each, [uid]; system uids below 1000 left out as there): the app goes one way whole, whatever
 *   it reaches (rules-v1 §6.1). The packages are trusted as the plan gives them: they passed their check before they
 *   came into it, and the build adds none. In proxy mode the local proxy names no app, so the apps are left out and
 *   the rule matches by its set alone;
 * - the rule of the set: what the set names goes the rule's way for every other app.
 *
 * A [EnforcePlan.REJECT] is shaped as the user's block rule (`action: reject`), [EnforcePlan.PROXY] goes to
 * [TAG_PROXY] (the profile, or its group's selector), [EnforcePlan.DIRECT] to [TAG_BYPASS]. With [refuseQuic] a rule
 * to the proxy gets the refusal of its QUIC ahead of it, as the user's rules to the proxy do ([quicRefusalBefore]).
 *
 * A `relay` rule whose relay has an entry this device may use ([relayOutbound] gives its outbound, null for none;
 * relay-entry-v1 §14) leads the set's checked apps there whole, TCP and UDP with the set's name; the outbound goes over to
 * the rule's fallback itself, UDP only together with TCP: with one here and one through the node the services would see
 * two countries at once. A ping names no app in the core: it goes as any other, by the rules below. The set's own rule
 * stays the fallback: any app may come there, and the entry lets in the checked ones.
 *
 * An entry that takes a device without a proof ([RelayUse.OPEN], relay-entry-v1 §7.1, class 2) lets out what the set
 * names and its country's addresses, whoever asks: there the set's own rule leads to it as well, on a phone that proves
 * itself too, in a connection of its own. The apps of a phone that does not prove itself go there with their TCP, and the
 * entry refuses what is neither; their UDP goes there by the set alone, as the entry drops the rest of it without a word,
 * and the rest is refused.
 *
 * In the administrator's adaptive mode ([EnforcePlan.Rule.adaptive]) what the entry's policy refuses the apps goes
 * through the node, unless an inside-only set of the plan names it; so does the UDP it would drop.
 *
 * DNS follows the same path (routing-apps.md §5). A set takes part only where it holds names
 * ([RuleSetFiles.HAS_DOMAIN] of its kinds): one of addresses alone would take every name in a DNS rule. So would a
 * set of names and addresses whose file kept the addresses in a rule of their own: the lists' format has one rule of
 * both (niko-routes FORMAT.md), and the store must give no other (the build reads no file and cannot tell).
 * - the names of a refused set get an empty answer: no address to connect to;
 * - those of a set through the proxy or direct get, in VPN mode, a FakeDNS address ([isVPN], whatever the user's
 *   FakeDNS switch says: a fake address is the one thing that names a connection on every port and in every protocol,
 *   and it is given to these names alone). The connection then comes with its name, the rule of the set takes it, and
 *   the outbound does the lookup: the proxy's on the node, the direct one's with the direct resolver, so the address
 *   fits the path the traffic takes. The rule is of the VPN's apps, and each has the rule of its real resolver below
 *   it (the remote one, the direct one): for a resolve action (the core gives a lookup of its own no fake address)
 *   and for proxy mode, where the local proxy's request carries the name;
 * - the apps' rule needs no name (the route goes by the app): every name its apps ask is answered where the app
 *   goes, by the direct DNS, or as everything else through the proxy is (FakeDNS with [useFakeDns], the remote DNS).
 *
 * None of this waits on a switch of the user's (the spec's owner, 2026-12-05): the DNS rules are in the config with
 * «DNS routing» off too (that switch is for the user's own rules), the FakeDNS of the sets with FakeDNS off, and a
 * plan with a rule on a set of names has every connection sniffed with sniffing off ([enforcedByName]).
 *
 * The build trusts the plan no further than it must. A rule's set is named under [ENFORCED_TAG_PREFIX] whatever the
 * plan calls it ([enforcedTag]), and a rule the config cannot name (no tag, a tag that is not a set's name, no file)
 * is left out and told ([EnforcedRules.leftOut], the build's warnings): libcore/nikorules gives a tag and a file for
 * every rule that does something, so one without is a fault there, and the config still starts without it rather
 * than not at all.
 */
internal fun enforcedRules(
    plan: EnforcePlan?,
    isVPN: Boolean,
    useFakeDns: Boolean,
    refuseQuic: Boolean,
    sniffed: Boolean,
    relayOutbound: (relay: String, fallback: String, use: RelayUse, adaptive: Boolean) -> String? = { _, _, _, _ -> null },
    // the strategy to look a name up by where the proxy may be a WireGuard, which takes UDP to an address alone
    resolveUdp: String? = null,
    uid: (String) -> Int?,
): EnforcedRules {
    val ruleSets = mutableListOf<RuleSet>()
    val route = mutableListOf<Rule_DefaultOptions>()
    val dns = mutableListOf<DNSRule_DefaultOptions>()
    val leftOut = mutableListOf<ConfigWarning.EnforcedRuleLeftOut>()
    val appSets = mutableMapOf<String, List<Int>>()
    val relayUids = sortedSetOf<Int>()
    val relaySets = mutableListOf<String>()
    // what a relay's refusal never sends abroad, whatever the mode (relay-entry-v1 §14). A set of those that is not in the
    // config, its file still to come, cannot be told from the rest: no adaptive mode until it is
    val inside = plan?.rules.orEmpty().filter { it.inside }
    val insideSets = inside.filter { it.action in RULES_THAT_DO && it.path.isNotBlank() }.mapNotNull { enforcedTag(it.tag) }.distinct()
    val insideAway = inside.any { enforcedTag(it.tag) !in insideSets }
    plan?.rules.orEmpty().forEachIndexed { index, rule ->
        val action = rule.action
        // none, or what a later libcore may say and this build does not know
        if (action !in RULES_THAT_DO) return@forEachIndexed
        val tag = enforcedTag(rule.tag)
        if (tag == null || rule.path.isBlank()) {
            val why = when {
                rule.tag.isBlank() -> "no tag"
                tag == null -> "bad tag"
                else -> "no file"
            }
            leftOut += ConfigWarning.EnforcedRuleLeftOut(index + 1, action, why)
            return@forEachIndexed
        }

        fun addRoute(appSet: String? = null, match: Rule_DefaultOptions.() -> Unit) {
            val routeRule = Rule_DefaultOptions().apply {
                match()
                when (action) {
                    EnforcePlan.REJECT -> this.action = "reject"
                    EnforcePlan.PROXY -> outbound = TAG_PROXY
                    else -> outbound = TAG_BYPASS
                }
                appSet?.let { _hack_config_map["niko_app_set"] = it }
            }
            if (refuseQuic && action == EnforcePlan.PROXY) quicRefusalBefore(routeRule, sniffed)?.let(route::add)
            route += routeRule
        }

        // fake: the names get a FakeDNS address through the VPN, the rule of the real resolver below it
        fun addDns(fake: Boolean, match: DNSRule_DefaultOptions.() -> Unit) {
            if (action == EnforcePlan.REJECT) {
                dns += DNSRule_DefaultOptions().apply {
                    match()
                    this.action = "predefined"
                    rcode = "NOERROR"
                }
                return
            }
            // no query_type on it, though FakeDNS answers A and AAAA alone and fails another query of the name (as the
            // FakeDNS of every name does): a DNS rule by query type takes the core out of the DNS mode the rules'
            // strategy needs, and it then refuses the config whole (libcore's TestRouteTestEnforcedRules starts it)
            if (fake) dns += DNSRule_DefaultOptions().apply {
                match()
                server = "dns-fake"
                inbound = listOf("tun-in")
            }
            dns += DNSRule_DefaultOptions().apply {
                match()
                server = if (action == EnforcePlan.PROXY) "dns-remote" else "dns-direct"
            }
        }

        ruleSets += RuleSet().apply {
            type = "local"
            this.tag = tag
            format = "binary"
            path = rule.path
        }
        val uids = if (isVPN) rule.packages.mapNotNull { uid(it)?.takeIf { id -> id >= 1000 } }.distinct().sorted() else emptyList()
        val relay = rule.relay?.takeIf { action != EnforcePlan.DIRECT }
        val proven = relay?.takeIf { uids.isNotEmpty() }?.let { relayOutbound(it, action, RelayUse.PROVEN, false) }
        val open = relay?.let { relayOutbound(it, action, RelayUse.OPEN, false) }
        val openSet = Rule_DefaultOptions().apply {
            rule_set = listOf(tag)
            network = listOf("tcp", "udp")
            outbound = open
        }
        if (open != null) relaySets += tag
        // a phone that does not prove itself: what the set names first, UDP too
        if (open != null && proven == null) route += openSet
        val appsTag = proven ?: open?.takeIf { uids.isNotEmpty() }
        if (appsTag != null) {
            relayUids += uids
            val appSet = tag.removePrefix(ENFORCED_TAG_PREFIX).takeIf { proven != null }
            appSet?.let { appSets[it] = (appSets[it].orEmpty() + uids).distinct().sorted() }
            // discovery of the local network (mDNS, SSDP) and broadcasts: the entry drops them, and each would keep a
            // connection to it
            route += Rule_DefaultOptions().apply {
                user_id = uids
                ip_cidr = listOf("224.0.0.0/3", "ff00::/8")
                this.action = "reject"
            }
            // no refusal of QUIC (refuseQuic): it does not ride a stream at the entry. With the entry away it may at the
            // node, slower and no worse than that
            fun toEntry(to: String, sets: List<String>?) {
                route += Rule_DefaultOptions().apply {
                    user_id = uids
                    sets?.let { rule_set = it }
                    // without a proof the entry takes UDP to what the sets name alone
                    network = if (proven != null || sets != null) listOf("tcp", "udp") else listOf("tcp")
                    outbound = to
                    appSet?.let { _hack_config_map["niko_app_set"] = it }
                }
            }
            // with the node for its fallback, what the entry refuses goes there without the mode: only the UDP it does not
            // take is the mode's
            val adapts = rule.adaptive && !insideAway
            val adaptive = if (adapts && action == EnforcePlan.REJECT)
                relayOutbound(relay!!, action, if (proven != null) RelayUse.PROVEN else RelayUse.OPEN, true) else null
            if (adaptive != null || proven == null && adapts) toEntry(appsTag, (listOf(tag) + insideSets).distinct())
            toEntry(adaptive ?: appsTag, null)
            if (proven == null && adapts) {
                // the resolve above the rules leaves these apps out, as the relay looks their names up itself; this is not
                // the relay's any more
                resolveUdp?.let {
                    route += Rule_DefaultOptions().apply {
                        user_id = uids
                        network = listOf("udp")
                        this.action = "resolve"
                        strategy = it
                    }
                }
                val udp = Rule_DefaultOptions().apply {
                    user_id = uids
                    network = listOf("udp")
                    outbound = TAG_PROXY
                }
                if (refuseQuic) quicRefusalBefore(udp, sniffed)?.let(route::add)
                route += udp
            }
            route += Rule_DefaultOptions().apply {
                user_id = uids
                this.action = "reject"
            }
            // by name whatever the FakeDNS switch says: the relay resolves it in its own country
            dns += DNSRule_DefaultOptions().apply {
                user_id = uids
                server = "dns-fake"
                inbound = listOf("tun-in")
            }
            dns += DNSRule_DefaultOptions().apply {
                user_id = uids
                server = "dns-remote"
            }
        } else if (uids.isNotEmpty()) {
            // app-attest-v1 §5: the set's name on a flow of its checked apps through the proxy, which naive sends in a
            // proven connection (the fork's route option niko_app_set). Never on the rule of the set's names and
            // addresses: any app may go there, and a tag of inside-only lets it in
            val appSet = tag.removePrefix(ENFORCED_TAG_PREFIX).takeIf { action == EnforcePlan.PROXY }
            appSet?.let { appSets[it] = (appSets[it].orEmpty() + uids).distinct().sorted() }
            addRoute(appSet = appSet) { user_id = uids }
            addDns(fake = useFakeDns && action == EnforcePlan.PROXY) { user_id = uids }
        }
        if (open != null && proven != null) route += openSet
        addRoute { rule_set = listOf(tag) }
        if (rule.kinds and RuleSetFiles.HAS_DOMAIN != 0) {
            // a refused set's names get no answer, but not where its apps go to the relay: a query Android does not say
            // the app of comes to this rule, and the bank would have no address. Another app is refused by the route,
            // or goes to the relay by the name
            if ((appsTag != null || open != null && isVPN) && action == EnforcePlan.REJECT) dns += DNSRule_DefaultOptions().apply {
                rule_set = listOf(tag)
                server = "dns-fake"
                inbound = listOf("tun-in")
            }
            addDns(fake = isVPN) { rule_set = listOf(tag) }
        }
    }
    return EnforcedRules(ruleSets, route, dns, leftOut, appSets, relayUids.toList(), relaySets)
}

/**
 * The plan has a rule that does something on a set of names: one the config takes ([enforcedRules] leaves out the
 * same). The build then sniffs every connection whatever the user's sniffing switch says: an app that has the address
 * from elsewhere (its own DoH, strict Private DNS, a lookup from before the plan) connects by it, and the name in its
 * TLS, HTTP or QUIC is all that tells the rule it is the set's. Without the sniff that switch would be a way round a
 * refused set for every browser with a resolver of its own.
 */
internal fun enforcedByName(plan: EnforcePlan?): Boolean = plan?.rules.orEmpty().any { rule ->
    rule.action in RULES_THAT_DO &&
        enforcedTag(rule.tag) != null && rule.path.isNotBlank() && rule.kinds and RuleSetFiles.HAS_DOMAIN != 0
}

/** What a rule does where it does something; `none`, and what a later libcore may say, is nothing. */
private val RULES_THAT_DO = setOf(EnforcePlan.REJECT, EnforcePlan.PROXY, EnforcePlan.DIRECT)

/** Route actions that decide nothing about where a connection goes: they may stand above the enforced rules. */
private val ROUTE_ACTIONS_ABOVE = setOf("sniff", "resolve", "hijack-dns", "route-options")

/**
 * Puts the rules a subscription enforces back into the finished config ([config]: the settings' and the profile's
 * custom JSON merged in) where the user's JSON took them out or put a rule of its own above them: a `route.rules` or
 * `dns.rules` of its own replaces the build's list whole (Util.mergeMap), and a rule of the user's ahead of them
 * would win (the spec's owner, 2026-12-05: they are inserted again on top, the JSON cannot get round them). Their
 * rule-sets, and the DNS servers their DNS rules name ([built]: the servers the build wrote), come back too where
 * the JSON left them out.
 *
 * A rule may stand above the enforced ones if the build put it there ([routePrefix], [dnsPrefix]: the build's rules
 * before the first enforced one, as the build wrote them: sniff, the DNS hijack, the rejects of the LAN zone...) or it
 * is a rule that routes nothing: a sniff, a resolve, a hijack of DNS, route-options (for DNS rules, route-options).
 * The list is left as it is where all the enforced rules are there, in the plan's order, with nothing but such rules
 * and enforced ones before the last of them: so a config without JSON is never touched. Otherwise the list is the
 * rules that may stand above, in their order, up to the first that may not; then all the enforced rules, in the
 * plan's order; then the rest, in its order, without copies of the enforced ones. No plan, no rules: no change.
 * libcore/nikoconf's reinsertEnforced is the same, but for the outbounds to a relay's entry ([EnforcedRules.outbounds]),
 * which it has none of: an `outbounds` of the JSON's own replaces the list whole too, and the core does not start with a
 * rule to an outbound that is not there.
 */
internal fun reinsertEnforced(
    config: MutableMap<String, Any?>,
    enforced: EnforcedRules,
    built: List<Map<String, Any?>>,
    routePrefix: List<Map<String, Any?>> = emptyList(),
    dnsPrefix: List<Map<String, Any?>> = emptyList(),
) {
    val sets = enforced.ruleSets.map { it.asMap() }
    val route = enforced.route.map { it.asMap() }
    val dns = enforced.dns.map { it.asMap() }
    if (sets.isEmpty() && route.isEmpty() && dns.isEmpty()) return

    fun section(name: String): MutableMap<String, Any?> {
        @Suppress("UNCHECKED_CAST")
        return (config[name] as? MutableMap<String, Any?>) ?: mutableMapOf<String, Any?>().also { config[name] = it }
    }

    fun put(into: MutableMap<String, Any?>, key: String, want: List<Map<String, Any?>>, prefix: List<Map<String, Any?>>, actions: Set<String>) {
        if (want.isEmpty()) return
        val list = (into[key] as? List<*>).orEmpty()
        fun may(e: Any?) = e in prefix || (e as? Map<*, *>)?.get("action") in actions
        // all of want, in order, and nothing before the last of them but them and what may stand above
        var at = 0
        var last = -1
        for (w in want) {
            val i = list.drop(at).indexOf(w)
            if (i < 0) { last = -1; break }
            at += i + 1
            last = at - 1
        }
        if (last >= 0 && list.take(last).all { it in want || may(it) }) return
        val head = list.takeWhile { may(it) && it !in want }
        into[key] = head + want + list.drop(head.size).filter { it !in want }
    }

    if (enforced.outbounds.isNotEmpty()) {
        val ours = enforced.outbounds.map { it.asMap() }
        val tags = ours.map { it["tag"] }.toSet()
        val list = (config["outbounds"] as? List<*>).orEmpty()
        if (!list.containsAll(ours) || list.count { (it as? Map<*, *>)?.get("tag") in tags } != ours.size) {
            config["outbounds"] = list.filter { (it as? Map<*, *>)?.get("tag") !in tags } + ours
        }
    }
    val routeSection = section("route")
    if (sets.isNotEmpty()) {
        val list = ((routeSection["rule_set"] as? List<*>).orEmpty()).toMutableList()
        for (set in sets) {
            val at = list.indexOfFirst { (it as? Map<*, *>)?.get("tag") == set["tag"] }
            if (at < 0) list += set else if (list[at] != set) list[at] = set
        }
        routeSection["rule_set"] = list
    }
    put(routeSection, "rules", route, routePrefix, ROUTE_ACTIONS_ABOVE)
    if (dns.isEmpty()) return
    val dnsSection = section("dns")
    put(dnsSection, "rules", dns, dnsPrefix, setOf("route-options"))
    val servers = ((dnsSection["servers"] as? List<*>).orEmpty()).toMutableList()
    for (rule in dns) {
        val tag = rule["server"] as? String ?: continue
        if (servers.any { (it as? Map<*, *>)?.get("tag") == tag }) continue
        built.firstOrNull { it["tag"] == tag }?.let(servers::add)
    }
    dnsSection["servers"] = servers
}
