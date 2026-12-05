package io.niko.fmt

import com.google.gson.JsonArray
import com.google.gson.JsonObject
import com.google.gson.JsonParser
import io.niko.RuleSetFiles
import io.niko.SingBoxOptions.DNSRule_DefaultOptions
import io.niko.SingBoxOptions.RuleSet
import io.niko.SingBoxOptions.Rule_DefaultOptions
import io.niko.ktx.Logs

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
 * Of the plan's JSON the build reads `do`, `tag`, `path`, `kinds` and `packages` of each rule, in the array's order;
 * the rest (`set`, `action`, `state`, `reason`, …) is for the screens. libcore/nikoconf's config_enforce.go reads the
 * same and gives the same rules: shared/golden/config/rules-enforce-* hold the two together.
 */
class EnforcePlan(val rules: List<Rule>) {

    /**
     * A rule of the plan: [tag] names its rule-set in the config, [path] is the set's checked file (a binary `.srs`),
     * [kinds] what it holds (RuleSetFiles.HAS_DOMAIN, HAS_IP) and [packages] the apps of the set's entries that
     * passed their check on this phone (installed, and signed with the entries' certificate): the build trusts them as
     * given.
     */
    class Rule(val action: String, val tag: String, val path: String, val kinds: Int, val packages: List<String>)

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
                Rule(
                    action = rule.text("do").ifEmpty { NONE },
                    tag = rule.text("tag"),
                    path = rule.text("path"),
                    kinds = rule.get("kinds")?.takeIf { it.isJsonPrimitive }?.asInt ?: 0,
                    packages = (rule.get("packages") as? JsonArray)?.map { it.asString }.orEmpty(),
                )
            })
        }
    }
}

/** What the plan gives the config: its rule-sets, its route rules and their DNS rules, each in the plan's order. */
internal class EnforcedRules(
    val ruleSets: List<RuleSet>,
    val route: List<Rule_DefaultOptions>,
    val dns: List<DNSRule_DefaultOptions>,
)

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
 * DNS follows the same path (routing-apps.md §5), as the user's rules have it: the names of a refused set get an
 * empty answer, those of a set through the proxy FakeDNS (with [useFakeDns]) and the remote DNS, those of a direct
 * set the direct DNS; the apps' rule the same for every name its apps ask. A set takes part only where it holds
 * names ([RuleSetFiles.HAS_DOMAIN] of its kinds): one of addresses alone would take every name in a DNS rule.
 *
 * A rule the config cannot name (no tag or no file in the plan) is left out and said in the log: libcore/nikorules
 * gives both for every rule that does something.
 */
internal fun enforcedRules(
    plan: EnforcePlan?,
    isVPN: Boolean,
    useFakeDns: Boolean,
    refuseQuic: Boolean,
    sniffed: Boolean,
    uid: (String) -> Int?,
): EnforcedRules {
    val ruleSets = mutableListOf<RuleSet>()
    val route = mutableListOf<Rule_DefaultOptions>()
    val dns = mutableListOf<DNSRule_DefaultOptions>()
    for (rule in plan?.rules.orEmpty()) {
        val action = rule.action
        // none, or what a later libcore may say and this build does not know
        if (action != EnforcePlan.REJECT && action != EnforcePlan.PROXY && action != EnforcePlan.DIRECT) continue
        if (rule.tag.isBlank() || rule.path.isBlank()) {
            Logs.w("rules: an enforced rule ($action) without its ${if (rule.tag.isBlank()) "tag" else "file"} is left out")
            continue
        }

        fun addRoute(match: Rule_DefaultOptions.() -> Unit) {
            val routeRule = Rule_DefaultOptions().apply {
                match()
                when (action) {
                    EnforcePlan.REJECT -> this.action = "reject"
                    EnforcePlan.PROXY -> outbound = TAG_PROXY
                    else -> outbound = TAG_BYPASS
                }
            }
            if (refuseQuic && action == EnforcePlan.PROXY) quicRefusalBefore(routeRule, sniffed)?.let(route::add)
            route += routeRule
        }

        fun addDns(match: DNSRule_DefaultOptions.() -> Unit) {
            when (action) {
                EnforcePlan.REJECT -> dns += DNSRule_DefaultOptions().apply {
                    match()
                    this.action = "predefined"
                    rcode = "NOERROR"
                }

                EnforcePlan.PROXY -> {
                    if (useFakeDns) dns += DNSRule_DefaultOptions().apply {
                        match()
                        server = "dns-fake"
                        inbound = listOf("tun-in")
                    }
                    dns += DNSRule_DefaultOptions().apply {
                        match()
                        server = "dns-remote"
                    }
                }

                else -> dns += DNSRule_DefaultOptions().apply {
                    match()
                    server = "dns-direct"
                }
            }
        }

        ruleSets += RuleSet().apply {
            type = "local"
            tag = rule.tag
            format = "binary"
            path = rule.path
        }
        val uids = if (isVPN) rule.packages.mapNotNull { uid(it)?.takeIf { id -> id >= 1000 } }.distinct().sorted() else emptyList()
        if (uids.isNotEmpty()) {
            addRoute { user_id = uids }
            addDns { user_id = uids }
        }
        addRoute { rule_set = listOf(rule.tag) }
        if (rule.kinds and RuleSetFiles.HAS_DOMAIN != 0) addDns { rule_set = listOf(rule.tag) }
    }
    return EnforcedRules(ruleSets, route, dns)
}
