package io.niko.ui.profile

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.ScrollState
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.heading
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.dp
import io.niko.R
import io.niko.fmt.DnsTunnel
import io.niko.ktx.applyDefaultValues
import io.niko.ui.about.TonalButton
import io.niko.ui.compose.Niko
import io.niko.ui.compose.NikoSpace
import io.niko.ui.compose.NikoType
import io.niko.ui.home.ListGroup
import io.niko.ui.home.ListRow
import io.niko.ui.home.Sheet
import io.niko.ui.home.Text
import io.niko.ui.route.PrimaryButton
import io.niko.ui.settings.IconButton

/** A new profile's check through it, as typed (P-ManualForm «Проверить»): running, its time, or why it failed. */
sealed interface ManualTest {
    data object Running : ManualTest
    data class Answered(val ms: Int) : ManualTest
    data class Failed(val message: String) : ManualTest
}

/**
 * A new profile by parameters (P-ManualForm, P-ManualAdd): of each type what it cannot connect without, first and
 * checked as it is typed; the rest at its defaults, each added on purpose from a sheet that says what holds without
 * it. The fields are the type's own editor's ([ProfileSpec]); only which of them shows where is decided here.
 */
internal object Manual {

    /** The V2Ray family's protection as one choice: none, TLS, or REALITY (TLS with REALITY's key). */
    const val SECURITY = "manualSecurity"
    const val NONE = "none"
    const val TLS = "tls"
    const val REALITY = "reality"

    val securityItem = ChoiceItem(
        SECURITY, Txt(R.string.manual_security),
        listOf(NONE to Txt(R.string.manual_no_tls), TLS to Txt("TLS"), REALITY to Txt("REALITY")),
        sheet = false,
    )

    private const val SERVER = "serverAddress"
    private const val PORT = "serverPort"

    /** What a type shows first ([shown], by item key, each with when) and what must be typed for a save ([must]). */
    private class Need(val shown: List<Pair<String, (ProfileForm) -> Boolean>>, val must: (ProfileForm) -> List<String>)

    private val always: (ProfileForm) -> Boolean = { true }
    private fun shown(vararg keys: String) = keys.map { it to always }
    private fun reality(f: ProfileForm) = f.text(SECURITY) == REALITY

    private val v2ray = Need(
        shown(SERVER, "uuid", SECURITY) + listOf(
            "sni" to { f: ProfileForm -> f.text(SECURITY) != NONE },
            "realityPubKey" to ::reality,
        ),
        { f -> listOf(SERVER, PORT, "uuid") + if (reality(f)) listOf("sni", "realityPubKey") else emptyList() },
    )

    private val needs: Map<String, Need> = mapOf(
        "VLESS" to v2ray,
        "VMess" to v2ray,
        "Trojan" to v2ray,
        "HTTP" to Need(shown(SERVER, "username", "password")) { listOf(SERVER, PORT) },
        "SOCKS" to Need(shown(SERVER, "username", "password")) { listOf(SERVER, PORT) },
        "Shadowsocks" to Need(shown(SERVER, "method", "password")) { f ->
            listOf(SERVER, PORT) + if (f.text("method") == "none") emptyList() else listOf("password")
        },
        "naive" to Need(shown(SERVER, "username", "password")) { listOf(SERVER, PORT, "username", "password") },
        // Hysteria 2's password always; Hysteria 1's auth when a kind of it is chosen
        "Hysteria" to Need(shown("protocolVersion", SERVER, "authPayloadType", "authPayload", "sni")) { f ->
            val v1 = (f.text("protocolVersion").toIntOrNull() ?: 1) != 2
            listOf(SERVER, "serverPorts") + if (!v1 || (f.text("authPayloadType").toIntOrNull() ?: 0) != 0) listOf("authPayload") else emptyList()
        },
        "TUIC" to Need(shown(SERVER, "uuid", "token", "sni")) { listOf(SERVER, PORT, "uuid", "token") },
        "AnyTLS" to Need(shown(SERVER, "password", "sni")) { listOf(SERVER, PORT, "password") },
        "ShadowTLS" to Need(shown(SERVER, "version", "password", "sni")) { listOf(SERVER, PORT, "password", "sni") },
        "Trojan-Go" to Need(shown(SERVER, "password", "sni")) { listOf(SERVER, PORT, "password") },
        "Mieru" to Need(shown(SERVER, "username", "password")) { listOf(SERVER, PORT, "username", "password") },
        "SSH" to Need(shown(SERVER, "username", "authType", "password", "privateKey")) { f ->
            listOf(SERVER, PORT, "username") + when (f.text("authType")) {
                "1" -> listOf("password")
                "2" -> listOf("privateKey")
                else -> emptyList()
            }
        },
        "WireGuard" to Need(shown(SERVER, "localAddress", "privateKey", "peerPublicKey")) {
            listOf(SERVER, PORT, "localAddress", "privateKey", "peerPublicKey")
        },
    )

    /** The port a new profile of the type starts on, its usual one; none: it is typed. */
    private val ports = mapOf(
        "VLESS" to "443", "VMess" to "443", "Trojan" to "443", "naive" to "443", "TUIC" to "443", "AnyTLS" to "443",
        "ShadowTLS" to "443", "Trojan-Go" to "443", "HTTP" to "8080", "SOCKS" to "1080", "SSH" to "22", "WireGuard" to "51820",
    )

    private fun ProfileSpec.name() = title.raw.orEmpty()

    /** The type has a form by parameters (a JSON config and a chain have only their editor). */
    fun applies(spec: ProfileSpec) = spec.name() in needs

    private fun v2rayFamily(spec: ProfileSpec) = needs[spec.name()] === v2ray

    /**
     * A new profile's form as it starts: no server (a new bean's 127.0.0.1 is no one's), the type's usual port, and
     * the V2Ray family's protection as one choice: VLESS on REALITY, the most made by hand; the others as the bean has it.
     */
    fun start(spec: ProfileSpec, form: ProfileForm): ProfileForm {
        var f = form.withText(SERVER, "")
        f = if (spec.name() == "Hysteria") f.withText("serverPorts", "443") else f.withText(PORT, ports[spec.name()].orEmpty())
        if (v2rayFamily(spec)) {
            val security = if (spec.name() == "VLESS") REALITY else securityOf(f)
            f = withSecurity(f, security)
        }
        return f
    }

    /** A link's fields as the form by parameters holds them: the V2Ray family's protection as its one choice. */
    fun fromLink(spec: ProfileSpec, read: ProfileForm): ProfileForm =
        if (v2rayFamily(spec)) withSecurity(read, securityOf(read)) else read

    /** The V2Ray family's protection as the one choice shows it, from the form as read (a pasted link too). */
    fun securityOf(f: ProfileForm) = when {
        "tls" !in f.text("security") -> NONE
        f.text("realityPubKey").isNotBlank() -> REALITY
        else -> TLS
    }

    /** The one choice into the fields it stands for: REALITY is TLS with REALITY's key; out of REALITY its key goes. */
    fun withSecurity(f: ProfileForm, security: String): ProfileForm {
        var out = f.withText(SECURITY, security).withText("security", if (security == NONE) "none" else "tls")
        if (security != REALITY) out = out.withText("realityPubKey", "").withText("realityShortId", "")
        return out
    }

    // one token each: a space around it, pasted with it, would go into the config as typed
    private val TOKENS = listOf(
        SERVER, PORT, "serverPorts", "uuid", "sni", "realityPubKey", "realityShortId", "privateKey", "peerPublicKey", "peerPreSharedKey",
    )

    /** A change from the screen: the one-token fields without spaces around, the one choice of protection carried into its fields. */
    fun changed(before: ProfileForm, after: ProfileForm, spec: ProfileSpec? = null): ProfileForm {
        var f = after
        // a field of lines is not one token: SSH's PEM key has the key privateKey too, and a line typed is a line
        val lines = spec?.sections?.flatMap { it.items }?.flatMap { if (it is PairItem) listOf(it.first, it.second) else listOf(it) }
            ?.filter { it is TextItem && it.lines }?.map { it.key }?.toSet().orEmpty()
        for (key in TOKENS) if (key !in lines && key in f.text && f.text(key) != f.text(key).trim()) f = f.withText(key, f.text(key).trim())
        return if (f.text(SECURITY) != before.text(SECURITY) && f.text(SECURITY).isNotEmpty()) withSecurity(f, f.text(SECURITY)) else f
    }

    /** What shows under «Обязательно», in its order: the type's items by key (the server with its port), as they are now. */
    fun required(spec: ProfileSpec, form: ProfileForm): List<Item> {
        val need = needs[spec.name()] ?: return emptyList()
        val top = spec.sections.flatMap { it.items }
        return need.shown.mapNotNull { (key, show) ->
            if (!show(form)) return@mapNotNull null
            if (key == SECURITY) return@mapNotNull securityItem
            // REALITY's key and short ID side by side, as the editor has them
            top.firstOrNull { it.key == key }?.takeIf { it.visible(form) || key == "realityPubKey" }
        }
    }

    /** The keys of what [required] shows, its pairs' second fields too, and the keys the one choice stands for. */
    fun requiredKeys(spec: ProfileSpec): Set<String> {
        val need = needs[spec.name()] ?: return emptySet()
        val keys = need.shown.map { it.first }.toMutableSet()
        spec.sections.flatMap { it.items }.filterIsInstance<PairItem>().filter { it.key in keys }.forEach { keys += it.second.key }
        if (v2rayFamily(spec)) keys += "security"
        return keys
    }

    /** The fields a save waits for: empty, or a port of none. */
    fun missing(spec: ProfileSpec, form: ProfileForm): List<String> {
        val need = needs[spec.name()] ?: return emptyList()
        return need.must(form).filter { key ->
            val value = form.text(key).trim()
            value.isEmpty() || (key == PORT && value.toIntOrNull() == 0)
        }
    }

    private val base64url = Regex("^[A-Za-z0-9_-]+$")
    private val wgKey = Regex("^[A-Za-z0-9+/]{43}=$")
    private val shortId = Regex("^([0-9a-fA-F]{2}){0,8}$")
    private val uuid = Regex("^[0-9a-fA-F]{8}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{4}-?[0-9a-fA-F]{12}$")

    /** A UUID as the core reads it (gofrs/uuid FromString): with or without hyphens, in braces, or as urn:uuid:. */
    fun isUuid(text: String): Boolean {
        var s = text.removePrefix("urn:uuid:")
        if (s.startsWith("{") && s.endsWith("}")) s = s.substring(1, s.length - 1)
        return (s.length == 36 || s.length == 32) && uuid.matches(s)
    }

    /**
     * What is typed and cannot be so, field by field, judged offline: a server with a scheme, a path or spaces, a port
     * out of range, REALITY's key and short ID, WireGuard's keys, TUIC's UUID (the core takes no other; VLESS and
     * VMess make one of any text). An empty field is no error here: [missing] counts it.
     */
    fun invalid(spec: ProfileSpec, form: ProfileForm): Map<String, FieldError> {
        val out = mutableMapOf<String, FieldError>()
        fun check(key: String, ok: (String) -> Boolean, res: Int) {
            val value = form.text(key).trim()
            if (value.isNotEmpty() && !ok(value)) out[key] = FieldError(key, res)
        }
        check(SERVER, { "://" !in it && it.none(Char::isWhitespace) && '/' !in it }, R.string.manual_bad_server)
        check(PORT, { (it.toIntOrNull() ?: 0) in 1..65535 }, R.string.manual_bad_port)
        // Hysteria's ports: a list of ports and ranges, "443,5000-6000"
        // a range as the links write it (5000-6000) or as sing-box does (5000:6000), as the config builder takes both
        check("serverPorts", { ports ->
            ports.split(',').all { part ->
                val ends = part.trim().split('-', ':').map { it.trim().toIntOrNull() ?: 0 }
                ends.size in 1..2 && ends.all { it in 1..65535 } && ends.first() <= ends.last()
            }
        }, R.string.manual_bad_ports)
        if (reality(form)) {
            val key = form.text("realityPubKey").trim()
            if (key.isNotEmpty()) when {
                !base64url.matches(key) -> out["realityPubKey"] = FieldError("realityPubKey", R.string.manual_reality_key)
                key.length < 43 -> out["realityPubKey"] = FieldError("realityPubKey", R.string.manual_reality_key_short)
                key.length > 43 -> out["realityPubKey"] = FieldError("realityPubKey", R.string.manual_reality_key)
            }
            check("realityShortId", shortId::matches, R.string.manual_short_id)
        }
        when (spec.name()) {
            "WireGuard" -> listOf("privateKey", "peerPublicKey", "peerPreSharedKey").forEach { check(it, wgKey::matches, R.string.manual_wg_key) }
            "TUIC" -> check("uuid", ::isUuid, R.string.manual_uuid)
        }
        return out
    }

    // where an added parameter goes in «Добавить параметр», by its first key; the rest under «Сервер»
    private val MASK = setOf("utlsFingerprint", "alpn", "enableECH", "obfuscation", "disableSNI")
    private val CONNECTION = setOf(
        "type", "enableMux", "mux", "packetEncoding", "sUoT", "uploadMbps", "streamReceiveWindow", "hopInterval",
        "udpRelayMode", "congestionController", "reduceRTT", "mtu", "persistentKeepalive", "multiplexing", "protocol",
    )

    /** The parameter «Цепочка»: through another profile first. */
    const val VIA = "via"

    enum class Group(val title: Int) { MASK(R.string.manual_group_mask), CONNECTION(R.string.manual_group_connection), SERVER(R.string.manual_group_server) }

    /**
     * One parameter «Добавить параметр» offers: [items] of the type's editor, edited in a sheet, or a page of the
     * editor ([page]); [value] what is in force now; [set] it differs from a new profile's (a pasted link's, say),
     * shown without being added; [reset] back to a new profile's.
     */
    class Entry(
        val id: String,
        val group: Group,
        val title: @Composable () -> String,
        val sub: (@Composable () -> String)? = null,
        val items: List<Item> = emptyList(),
        val page: String? = null,
        val value: @Composable (ProfileForm) -> String,
        val set: (ProfileForm) -> Boolean,
        val reset: (ProfileForm) -> ProfileForm,
        /** offered at all: its section shown and a field of it, as the editor would show them */
        val visible: (ProfileForm) -> Boolean = { true },
    )

    private fun groupOf(key: String) = when (key) {
        in MASK -> Group.MASK
        in CONNECTION -> Group.CONNECTION
        else -> Group.SERVER
    }

    private fun keysOf(items: List<Item>): List<String> = items.flatMap { if (it is PairItem) listOf(it.key, it.second.key) else listOf(it.key) }

    private fun differs(keys: List<String>, form: ProfileForm, defaults: ProfileForm) =
        keys.any { form.text(it) != defaults.text(it) || form.flag(it) != defaults.flag(it) }

    private fun resetKeys(keys: List<String>, form: ProfileForm, defaults: ProfileForm) = form.copy(
        text = form.text + keys.filter { it in defaults.text || it in form.text }.associateWith { defaults.text(it) },
        flags = form.flags + keys.filter { it in defaults.flags || it in form.flags }.associateWith { defaults.flag(it) },
    )

    /** An item's value as a row shows it: a choice by its name, a switch on or off, a secret as dots, none as «нет». */
    @Composable
    private fun valueOf(item: Item, form: ProfileForm): String? = when (item) {
        is ChoiceItem -> form.text(item.key).let { v -> item.options.firstOrNull { it.first == v }?.second?.text() ?: v }.ifEmpty { null }
        is SwitchItem -> stringResource(if (form.flag(item.key)) R.string.pe_on else R.string.pe_off)
        is PairItem -> listOfNotNull(valueOf(item.first, form), valueOf(item.second, form)).joinToString(" · ").ifEmpty { null }
        is TextItem -> form.text(item.key).trim().ifEmpty { null }?.let { if (item.input == Input.SECRET) "••••" else it.lineSequence().first() }
        is JsonItem -> lines(form.text(item.key))
        else -> null
    }

    /** The parameters of a type beyond [required]: its editor's items and pages, the connection tweaks, the name. */
    fun entries(spec: ProfileSpec, defaults: ProfileForm): List<Entry> {
        val taken = requiredKeys(spec)
        val out = mutableListOf<Entry>()
        for (section in spec.sections) {
            val items = section.items.filter { it.key !in taken && it.key != "name" && it !is ChainItem }
            if (items.isEmpty()) continue
            val title = section.title
            val keys = keysOf(items)
            when {
                section.page != null -> out += Entry(
                    "page:" + section.page, groupOf(keys.first()), { title?.text().orEmpty() }, page = section.page,
                    value = { f -> section.summary?.invoke(f)?.text() ?: stringResource(R.string.manual_default) },
                    set = { differs(keys, it, defaults) }, reset = { resetKeys(keys, it, defaults) },
                    visible = { f -> section.visible(f) && items.any { it.visible(f) } },
                )
                // the top's and TLS's each on its own: a fingerprint, ALPN, a flow are added one by one
                title == null || title.raw == "TLS" -> items.forEach { item ->
                    val itemKeys = keysOf(listOf(item))
                    val name = when (item) {
                        is TextItem -> item.label
                        is SwitchItem -> item.title
                        is ChoiceItem -> item.title
                        is PairItem -> item.first.label
                        is JsonItem -> item.title
                        else -> null
                    }
                    out += Entry(
                        "item:" + item.key, groupOf(item.key), { name?.text().orEmpty() }, items = listOf(item),
                        value = { f ->
                            // REALITY without a fingerprint of its own goes as chrome (V2RayFmt): what is in force
                            if (item.key == "utlsFingerprint" && f.text(item.key).isBlank() && reality(f)) "chrome"
                            else valueOf(item, f) ?: stringResource(R.string.pe_none_lower)
                        },
                        set = { differs(itemKeys, it, defaults) }, reset = { resetKeys(itemKeys, it, defaults) },
                        visible = { f -> section.visible(f) && item.visible(f) },
                    )
                }
                else -> out += Entry(
                    "section:" + keys.first(), groupOf(keys.first()), { title.text() }, items = items,
                    value = { f ->
                        items.filter { it.visible(f) }.mapNotNull { valueOf(it, f) }.take(2).joinToString(" · ")
                            .ifEmpty { stringResource(R.string.manual_default) }
                    },
                    set = { differs(keys, it, defaults) }, reset = { resetKeys(keys, it, defaults) },
                    visible = { f -> section.visible(f) && items.any { it.visible(f) } },
                )
            }
        }
        if (spec.tweaks) out += tweaks()
        // «Цепочка»: a profile of its own has no way through another; the chain is a profile of its type, made with
        // this one on its save ([via] holds the profile picked, as a chain's first link, in the form's chain)
        out += Entry(
            VIA, Group.CONNECTION, { stringResource(R.string.manual_via) }, { stringResource(R.string.manual_via_sub) },
            value = { stringResource(R.string.pe_none_lower) },
            set = { it.chain.isNotEmpty() }, reset = { it.copy(chain = emptyList()) },
        )
        val name = spec.items.firstOrNull { it.key == "name" }
        if (name != null) out += Entry(
            "item:name", Group.SERVER, { stringResource(R.string.pe_name) }, items = listOf(name),
            value = { f -> f.text("name").trim().ifEmpty { f.text(SERVER).trim() }.ifEmpty { "—" } },
            set = { it.text("name").isNotBlank() }, reset = { it.withText("name", "") },
        )
        return out.sortedBy { it.group.ordinal }
    }

    /** The connection tweaks (D-PROFILE-03), each its own parameter on its page of the editor. */
    private fun tweaks(): List<Entry> {
        val none = Tweaks()
        fun Entry(id: String, group: Group, title: Int, page: String, value: @Composable (Tweaks) -> String?, set: (Tweaks) -> Boolean,
                  reset: (Tweaks) -> Tweaks, sub: Int? = null) = Entry(
            "tweak:$id", group, { stringResource(title) }, sub?.let { s -> { stringResource(s) } }, page = page,
            value = { f -> value(f.tweaks) ?: stringResource(R.string.pe_none_lower) },
            set = { set(it.tweaks) }, reset = { it.copy(tweaks = reset(it.tweaks)) },
        )
        return listOf(
            Entry("fragment", Group.MASK, R.string.tls_fragment, ProfilePage.TWEAKS,
                { t -> when (t.tlsFragment) { 1 -> stringResource(R.string.pe_fragment_records); 2 -> "TCP"; else -> null } },
                { it.tlsFragment in 1..2 }, { it.copy(tlsFragment = 0) }),
            Entry("quic", Group.MASK, R.string.udp_desync, ProfilePage.QUIC,
                { t -> if ((t.udpPrelude.toIntOrNull() ?: 0) > 0 || t.udpReorderInitial) stringResource(R.string.pe_on) else null },
                { (it.udpPrelude.toIntOrNull() ?: 0) > 0 || it.udpReorderInitial },
                { it.copy(udpPrelude = none.udpPrelude, udpPreludeSni = none.udpPreludeSni, udpPreludeTtl = none.udpPreludeTtl, udpReorderInitial = none.udpReorderInitial) }),
            Entry("tunnel", Group.CONNECTION, R.string.pe_dns_tunnel, ProfilePage.TUNNEL,
                { t -> if (t.dnsDomain.isNotBlank()) (if (t.dnsEngine == DnsTunnel.MASTERDNSVPN) "MasterDnsVPN" else t.dnsEngine.ifEmpty { "dnstt" }) else null },
                { it.dnsDomain.isNotBlank() },
                { it.copy(dnsEngine = none.dnsEngine, dnsResolver = none.dnsResolver, dnsDomain = none.dnsDomain, dnsKey = none.dnsKey, dnsMethod = none.dnsMethod, dnsFixedUpstream = none.dnsFixedUpstream) },
                sub = R.string.manual_tunnel_sub),
            Entry("knock", Group.CONNECTION, R.string.port_knocking, ProfilePage.TWEAKS,
                { t -> t.knockSequence.trim().ifEmpty { null } },
                { it.knockSequence.isNotBlank() },
                { it.copy(knockSequence = none.knockSequence, knockInterval = none.knockInterval, knockTtl = none.knockTtl, knockSilence = none.knockSilence) }),
            Entry("pins", Group.SERVER, R.string.cert_pins, ProfilePage.PINS,
                { t -> t.certPins.lines().count { it.isNotBlank() }.takeIf { it > 0 }?.toString() },
                { it.certPins.isNotBlank() }, { it.copy(certPins = "") }),
        )
    }
}

/** The sheet «Добавить параметр» open (P-ManualAdd), as [ManualMain]'s first state: its snapshot. */
internal const val MANUAL_ADD = "\u0000add"

/**
 * Профиль по параметрам (P-ManualForm): «Обязательно», what the type cannot connect without, checked as typed;
 * «Дополнительно», the parameters added (or set by a pasted link), each with its value and ×; «+» opens
 * «Добавить параметр» (P-ManualAdd). The top bar says how many fields a save waits for; «Проверить» tries the
 * server through the profile as typed, «Сохранить» saves it once nothing is missing or wrong.
 */
@Composable
internal fun ManualMain(
    spec: ProfileSpec,
    form: ProfileForm,
    info: ProfileInfo,
    scroll: ScrollState,
    addedState: androidx.compose.runtime.MutableState<List<String>>,
    onPage: (String) -> Unit,
    onForm: (ProfileForm) -> Unit,
    actions: ProfileActions,
    onSheet: (String) -> Unit,
    initialOpen: String? = null,
) {
    val c = Niko.colors
    val defaults = remember(spec) { Manual.start(spec, spec.load(spec.create().applyDefaultValues())) }
    val entries = remember(spec) { Manual.entries(spec, defaults) }
    var added by addedState
    // the sheet over the form: «Добавить параметр» (ADD), or an added parameter's own by its id
    var open by rememberSaveable { mutableStateOf(initialOpen) }
    val change = { f: ProfileForm -> onForm(Manual.changed(form, f, spec)) }
    val missing = Manual.missing(spec, form).size
    val invalid = Manual.invalid(spec, form)
    val shownInfo = ProfileInfo(info.existing, info.groups, info.links, info.error, invalid, info.test)
    val shown = entries.filter { it.set(form) || (it.id in added && it.visible(form)) }
    fun openEntry(entry: Manual.Entry) {
        if (entry.id == Manual.VIA) {
            open = null
            actions.pickLink(0)
        } else if (entry.page != null) {
            open = null
            onPage(entry.page)
        } else {
            open = entry.id
        }
    }
    BackHandler(onBack = actions::back)
    Box(Modifier.fillMaxSize()) {
        Column(Modifier.fillMaxSize().background(c.surface0).statusBarsPadding()) {
            TopBar(
                spec.title.text(), actions::back,
                sub = if (missing == 0) stringResource(R.string.manual_new)
                else stringResource(R.string.manual_new) + " · " + pluralStringResource(R.plurals.manual_missing, missing, missing),
            ) {
                IconButton(R.drawable.ic_l_clipboard, stringResource(R.string.manual_paste), onClick = actions::paste)
            }
            Column(
                Modifier.weight(1f).verticalScroll(scroll)
                    .padding(start = NikoSpace.s5, end = NikoSpace.s5, top = NikoSpace.s2, bottom = NikoSpace.s8),
                verticalArrangement = Arrangement.spacedBy(NikoSpace.s6),
            ) {
                Column(verticalArrangement = Arrangement.spacedBy(NikoSpace.s3)) {
                    Overline(stringResource(R.string.manual_required))
                    Items(Manual.required(spec, form), form, shownInfo, change, actions, onSheet)
                }
                Column(verticalArrangement = Arrangement.spacedBy(NikoSpace.s3)) {
                    Row(verticalAlignment = Alignment.CenterVertically) {
                        Box(Modifier.weight(1f).semantics { heading() }) { Overline(stringResource(R.string.manual_optional), inset = true) }
                        IconButton(R.drawable.ic_l_plus, stringResource(R.string.manual_add), small = true) { open = MANUAL_ADD }
                    }
                    if (shown.isNotEmpty()) ListGroup {
                        shown.forEachIndexed { i, entry ->
                            val title = entry.title()
                            ListRow(
                                title,
                                divider = i > 0,
                                titleLines = 2,
                                sub = { Text(valueShown(entry, form, info), NikoType.code, c.ink2, maxLines = 1) },
                                trail = {
                                    IconButton(R.drawable.ic_l_x, stringResource(R.string.manual_remove, title), muted = true, small = true) {
                                        added = added - entry.id
                                        onForm(entry.reset(form))
                                    }
                                },
                                onClick = { openEntry(entry) },
                            )
                        }
                    }
                    val server = form.text("serverAddress").trim()
                    Text(
                        if (server.isEmpty()) stringResource(R.string.manual_rest_only) else stringResource(R.string.manual_rest, server),
                        NikoType.caption, c.ink2, Modifier.padding(horizontal = NikoSpace.s4),
                    )
                }
            }
            Column(
                Modifier.fillMaxWidth().navigationBarsPadding()
                    .padding(start = NikoSpace.s5, end = NikoSpace.s5, top = NikoSpace.s3, bottom = NikoSpace.s6),
                verticalArrangement = Arrangement.spacedBy(NikoSpace.s3),
            ) {
                info.test?.let { test ->
                    val (text, danger) = when (test) {
                        ManualTest.Running -> stringResource(R.string.manual_testing) to false
                        // the chain is made on the save: the check goes to the server alone, and says so
                        is ManualTest.Answered -> stringResource(
                            if (form.chain.isEmpty()) R.string.manual_test_ok else R.string.manual_test_ok_alone, test.ms,
                        ) to false
                        is ManualTest.Failed -> stringResource(R.string.manual_test_failed, test.message) to true
                    }
                    Text(text, NikoType.bodySm, if (danger) c.danger else c.ink2, maxLines = 3)
                }
                val ready = missing == 0 && invalid.isEmpty()
                Row(horizontalArrangement = Arrangement.spacedBy(NikoSpace.s3), verticalAlignment = Alignment.CenterVertically) {
                    TonalButton(stringResource(R.string.manual_test), enabled = ready && info.test != ManualTest.Running, onClick = actions::test)
                    PrimaryButton(stringResource(R.string.pe_save), actions::save, Modifier.weight(1f), enabled = ready)
                }
            }
        }
        when (val id = open) {
            null -> {}
            MANUAL_ADD -> AddSheet(entries.filter { it !in shown && it.visible(form) }, form, shownInfo, { open = null }) { entry ->
                added = added + entry.id
                openEntry(entry)
            }
            else -> entries.firstOrNull { it.id == id }?.let { entry ->
                EntrySheet(entry, form, shownInfo, change, actions, onSheet) { open = null }
            }
        }
    }
}

/** An entry's value as shown: «Цепочка» by the name of the profile picked. */
@Composable
private fun valueShown(entry: Manual.Entry, form: ProfileForm, info: ProfileInfo): String =
    if (entry.id == Manual.VIA) form.chain.firstOrNull()?.let { info.links[it]?.name } ?: entry.value(form)
    else entry.value(form)

/** A sheet over the scrim: a press outside or back closes it; over the keyboard. */
@Composable
private fun Over(onDismiss: () -> Unit, content: @Composable () -> Unit) {
    BackHandler(onBack = onDismiss)
    Box(
        Modifier.fillMaxSize().background(Niko.colors.scrim)
            .clickable(remember { MutableInteractionSource() }, indication = null, onClick = onDismiss),
        contentAlignment = Alignment.BottomCenter,
    ) {
        val max = (LocalConfiguration.current.screenHeightDp * 0.85f).dp
        Sheet(
            Modifier.heightIn(max = max).clickable(remember { MutableInteractionSource() }, indication = null) { }
                .navigationBarsPadding().imePadding(),
        ) { content() }
    }
}

/** «Добавить параметр» (P-ManualAdd): the parameters not added yet by group, what holds without each at its end. */
@Composable
private fun AddSheet(entries: List<Manual.Entry>, form: ProfileForm, info: ProfileInfo, onDismiss: () -> Unit, onPick: (Manual.Entry) -> Unit) {
    val c = Niko.colors
    Over(onDismiss) {
        Column(Modifier.verticalScroll(rememberScrollState())) {
            Column(Modifier.padding(start = NikoSpace.s5, end = NikoSpace.s5, bottom = NikoSpace.s2)) {
                Text(stringResource(R.string.manual_add), NikoType.headline, c.ink, Modifier.semantics { heading() })
                Text(stringResource(R.string.manual_add_sub), NikoType.bodySm, c.ink2)
            }
            Manual.Group.entries.forEach { group ->
                val of = entries.filter { it.group == group }
                if (of.isEmpty()) return@forEach
                Box(Modifier.padding(start = NikoSpace.s5, end = NikoSpace.s5, top = NikoSpace.s3, bottom = NikoSpace.s1)) {
                    Overline(stringResource(group.title))
                }
                ListGroup(flush = true) {
                    of.forEachIndexed { i, entry ->
                        ListRow(
                            entry.title(),
                            divider = i > 0,
                            side = NikoSpace.s5,
                            titleLines = 2,
                            sub = entry.sub?.let { s -> { Text(s(), NikoType.bodySm, c.ink2, maxLines = 2) } },
                            trail = { Text(valueShown(entry, form, info), NikoType.code, c.ink2, Modifier.widthIn(max = 160.dp), maxLines = 1) },
                            onClick = { onPick(entry) },
                        )
                    }
                }
            }
            Box(Modifier.padding(bottom = NikoSpace.s6))
        }
    }
}

/** An added parameter's own sheet: its fields as the editor has them. */
@Composable
private fun EntrySheet(
    entry: Manual.Entry,
    form: ProfileForm,
    info: ProfileInfo,
    onForm: (ProfileForm) -> Unit,
    actions: ProfileActions,
    onSheet: (String) -> Unit,
    onDismiss: () -> Unit,
) {
    Over(onDismiss) {
        Column(
            Modifier.verticalScroll(rememberScrollState())
                .padding(start = NikoSpace.s5, end = NikoSpace.s5, bottom = NikoSpace.s6),
            verticalArrangement = Arrangement.spacedBy(NikoSpace.s4),
        ) {
            Text(entry.title(), NikoType.headline, Niko.colors.ink, Modifier.semantics { heading() })
            Items(entry.items, form, info, onForm, actions, onSheet)
        }
    }
}
