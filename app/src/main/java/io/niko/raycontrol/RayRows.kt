package io.niko.raycontrol

import io.niko.fmt.AbstractBean
import io.niko.fmt.parseCertificatePins
import io.niko.fmt.hysteria.HysteriaBean
import io.niko.fmt.hysteria.parseHysteria2
import io.niko.fmt.naive.NaiveBean
import io.niko.fmt.naive.parseNaive
import io.niko.fmt.v2ray.VMessBean
import io.niko.fmt.v2ray.cdnProblem
import io.niko.fmt.v2ray.parseDuckSoft
import io.niko.fmt.v2ray.throughCdn
import io.niko.ktx.isIpAddress
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull

/**
 * The profile rows of a raycontrol subscription (subscription-v1.md §4). They are parsed here, not by the general
 * importer: a node (or an attacker's node behind an `rcinv1:` link opened from a web page) may only send the
 * profiles the spec has, never a full config, custom JSON or an insecure TLS setting.
 */
object RayRows {

    private val SCHEMES = listOf("vless://", "hysteria2://", "hy2://", "naive+https://", "naive+quic://")

    /** The row's profile, or an exception that names what the link breaks. */
    fun parse(link: String): AbstractBean {
        val scheme = SCHEMES.firstOrNull { link.startsWith(it) }
            ?: throw IllegalArgumentException("not a raycontrol profile scheme: ${link.substringBefore("://")}")
        val bean: AbstractBean = when (scheme) {
            "vless://" -> {
                // the standard form only, never the VMess formats the general importer also tries
                val url = ("https://" + link.substringAfter("://")).toHttpUrl()
                require(url.password.isEmpty()) { "vless: not the standard link form" }
                val b = VMessBean().apply { alterId = -1 }
                b.parseDuckSoft(url)
                // every VLESS profile of a node carries the ML-KEM-768 second layer (R1, R2, R4)
                require(!b.vlessEncryption.isNullOrBlank() && b.vlessEncryption != "none") { "vless: no encryption" }
                // the bean keeps REALITY as security=tls with a public key
                if (url.queryParameter("security") == "reality" || !b.realityPubKey.isNullOrBlank()) {
                    // without pqv the profile is not post-quantum and the client must not take it (§4 R2)
                    require(!b.realityMldsa65Verify.isNullOrBlank()) { "reality: no pqv" }
                }
                // the node's entry for a CDN (xhttp-b-v1 §8): TLS to the CDN, whose name and certificate they are
                // the extra may say it as well as the parameter
                if (url.queryParameter("niko-cdn") == "1" || b.throughCdn()) {
                    require(b.throughCdn() && b.security == "tls" && b.realityPubKey.isNullOrBlank() && b.certPins.isNullOrBlank()) {
                        "vless: niko-cdn without XHTTP over TLS"
                    }
                    b.cdnProblem()?.let { throw IllegalArgumentException("vless: niko-cdn with $it") }
                }
                require(b.allowInsecure != true) { "vless: insecure TLS" }
                b.certificates = ""
                b
            }

            "hysteria2://", "hy2://" -> {
                val b = parseHysteria2(link)
                require(b.protocolVersion == 2) { "hysteria2: version ${b.protocolVersion}" }
                // hy2-obfs is self-signed but pinned by niko-pin; insecure is never sent (§4 R3)
                require(b.allowInsecure != true) { "hysteria2: insecure TLS" }
                b.caText = ""
                b.protocol = HysteriaBean.PROTOCOL_UDP
                b
            }

            else -> {
                val b = parseNaive(link)
                b.certificates = ""
                b.extraHeaders = ""
                // Chromium pins a key to a name, never to an address (cert-pin-v1: the node's rows carry sni)
                require(b.certPins.isNullOrBlank() || !b.sni.isNullOrBlank() || !b.serverAddress.isIpAddress()) {
                    "naive: a pin without a server name"
                }
                b
            }
        }
        // a pin list that does not read would fail the start of the profile, and must not be dropped: no row
        if (!bean.certPins.isNullOrBlank()) {
            require(parseCertificatePins(bean.certPins).isNotEmpty()) { "niko-pin: no pin" }
        }
        // nothing outside the link's own fields: no config merged over the whole config, no raw outbound
        bean.customConfigJson = ""
        bean.customOutboundJson = ""
        bean.knockSequence = ""
        return bean
    }

    /** `niko-port=fixed` (subscription-v1.md §4, raycontrol v0.38.0): always the link's port, never a slot's. */
    fun fixedPort(link: String): Boolean =
        ("https://" + link.substringAfter("://")).toHttpUrlOrNull()?.queryParameter("niko-port") == "fixed"

    /**
     * The names that give a node away in the log: its address, the names its profile links dial or present (the
     * server, the TLS names, its own Yggdrasil peer) and its DoH host. A REALITY name is a public site's (cover,
     * github.com) unless it is under one of the node's own names (self-steal). A node known only by its address
     * has no names to tell them apart: its REALITY names count as its own, a cover among them goes too.
     * The public peers (niko-ygg-via) are not the user's and stay readable.
     */
    fun nodeHosts(host: String, doh: String?, links: List<String>): List<String> {
        val own = mutableListOf(host)
        doh?.toHttpUrlOrNull()?.host?.let(own::add)
        val realityNames = mutableListOf<String>()
        for (link in links) {
            val url = ("https://" + link.substringAfter("://")).toHttpUrlOrNull() ?: continue
            own += url.host
            url.queryParameter("niko-ygg")?.substringBefore(';')
                ?.let { ("https://" + it.substringAfter("://")).toHttpUrlOrNull()?.host }?.let(own::add)
            for (name in listOfNotNull(url.queryParameter("sni"), url.queryParameter("tlsServerName"))) {
                if (url.queryParameter("security") == "reality") realityNames += name else own += name
            }
        }
        val domains = own.filter { it.any(Char::isLetter) && '.' in it && it != "inner" }
            .flatMap { listOf(it, it.substringAfter('.')) }.filter { '.' in it }
        own += if (domains.isEmpty()) realityNames else realityNames.filter { name ->
            domains.any { name == it || name.endsWith(".$it") }
        }
        return own.map { it.trim('[', ']') }.filter { it.isNotBlank() && it != "inner" }.distinct()
    }

    /** Path words of subscription links that are not secrets: they stay readable in the log. */
    private val PLAIN_SEGMENTS = setOf(
        "subscribe", "subscription", "subscriptions", "download", "downloads", "client", "clients", "config",
        "configs", "profile", "profiles", "singbox", "sing-box", "clashmeta", "clash-meta", "v2rayng", "nekobox",
        "v2ray-json", "sing-box-json", "outline-json",
    )

    /** Known file names (config.yaml); a token with an extension (/qwhzkrtmbvplxnae.txt) is still a token. */
    private val PLAIN_FILE = Regex(
        "(config|configs|sub|subscribe|subscription|clash|mihomo|nodes|proxies|proxy|singbox|sing-box|v2ray|list)" +
                "\\.(txt|yaml|yml|json|conf|list)", RegexOption.IGNORE_CASE
    )

    /**
     * The secrets of a subscription link's path, as they stand in the log (encoded): every segment of 8 chars or
     * more but known plain words (subscribe, client) and file names (config.yaml). Wider than the rule libcore
     * applies to any URL (16+ mixed, 24+ unbroken): a panel's token may be short or have no digits
     * (/sub/ab12cd34ef, /sub/qwhzkrtmbvplxnae). A token in the query is redacted by its name already.
     */
    fun subscriptionSecrets(link: String): List<String> =
        link.toHttpUrlOrNull()?.encodedPathSegments.orEmpty().filter { segment ->
            segment.length >= 8 && segment.lowercase() !in PLAIN_SEGMENTS && !PLAIN_FILE.matches(segment)
        }
}
