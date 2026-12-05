package io.niko

import io.niko.database.DataStore
import io.niko.database.SagerDatabase
import io.niko.ktx.Logs
import io.niko.ktx.readableMessage
import io.niko.utils.Util
import io.niko.utils.listByLineOrComma
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import libcore.BoxInstance
import libcore.Libcore
import java.io.File
import java.security.MessageDigest
import java.util.UUID

/**
 * Rule-sets the app downloads and the core reads from a file: `srs:https://…/geosite-x.srs` in a rule's lists, and
 * the remote ones, `rule-set:https://…`, the same way (the core used to fetch those itself).
 *
 * The core downloads a remote rule-set of its config as it starts, and sing-box does not start when that first
 * download fails: through a DNS tunnel a list of 500 KB can take a minute. An `srs:` one is left out of the config
 * until its file is here (a rule it leaves without any address is left out whole), and the core reloads a file when
 * the app replaces it. A `rule-set:` one not here yet (the first start after the update, a failed download) stays
 * the core's own remote one, as it was, but in no DNS rule: the app has not read it, and a set whose IP CIDRs stand
 * in a rule of their own would take every name there ([usableInDns]). The app fetches both through the running
 * service alone ([update]): those older than the rule-set update interval after each start, and then every interval
 * while the service runs; a file of the same URL serves an item of either kind.
 */
object RuleSetFiles {

    const val PREFIX = "srs:"

    /** what a rule-set file may weigh at most */
    private const val MAX_SIZE = 32L shl 20

    /** the files' directory; tests set their own */
    @Volatile
    var dir: () -> File = { File(SagerNet.application.filesDir, "rule-sets") }

    /** an `srs:` item: left out of the config until its file is here */
    fun isItem(item: String) = item.startsWith(PREFIX)

    /**
     * an item whose list the app downloads, checks and keeps here: `srs:` (one over http is never fetched, and is
     * left out), and a remote one over https (`rule-set:`; one over http stays the core's own download, as it was)
     */
    fun isStored(item: String) = isItem(item) || isRemoteRuleSet(item) && fetchable(item)

    /** the address of an `srs:` or a `rule-set:` item */
    fun url(item: String) =
        (if (isRemoteRuleSet(item)) item.removePrefix(REMOTE_RULE_SET_PREFIX) else item.removePrefix(PREFIX)).trim()

    /** "source" for a JSON rule-set, "binary" (.srs) otherwise, as a remote one */
    fun format(item: String) = if (url(item).substringBefore('?').endsWith(".json")) "source" else "binary"

    /** the rule-set's file: named by its URL's SHA-256, so the same URL keeps its file */
    fun file(item: String): File {
        val digest = MessageDigest.getInstance("SHA-256").digest(url(item).toByteArray())
        val name = digest.take(16).joinToString("") { "%02x".format(it) }
        return File(dir(), name + if (format(item) == "source") ".json" else ".srs")
    }

    /** only https: a list fetched in the clear could be any list, one sending all traffic around the proxy */
    fun fetchable(item: String) = url(item).startsWith("https://", ignoreCase = true)

    fun available(item: String) = fetchable(item) && file(item).let { it.isFile && it.length() > 0 }

    /** what a rule-set holds, as libcore's CheckRuleSet says (RuleSetHasDomain, RuleSetHasIP) */
    const val HAS_DOMAIN = 1
    const val HAS_IP = 2

    /**
     * A DNS rule can not take the rule-set, with domains or without (libcore's RuleSetNotForDNS): it has a rule of IP
     * CIDRs with no domain in it, which the core's DNS takes for every name asked (each query goes to the DNS rule's
     * server first, the direct resolver for a rule that goes direct, and a block's DNS rule answers every name), or a
     * rule by query type, with which the core does not start.
     */
    const val NOT_FOR_DNS = 4

    /**
     * What a check that tells [NOT_FOR_DNS] found (libcore's RuleSetDNSChecked): every result of this version's. A
     * kinds file an earlier version kept has no such bit.
     */
    const val DNS_CHECKED = 8

    /** what CheckRuleSet found in a downloaded file, kept beside it; older than the file is not about it */
    private fun kindsFile(file: File) = File(file.parentFile, file.name + ".kinds")

    /**
     * What the downloaded rule-set holds: kept from its check at the download, or, with [check], checked now for a
     * file without one (downloaded before the check, or the app stopped between the two) or with one an earlier
     * version kept (no [DNS_CHECKED]); null when it can not be told. Without [check] the file is not read: an export
     * builds its config on the UI thread. What an earlier version kept is taken only where the file is not read now
     * ([keptBefore]).
     */
    fun kinds(item: String, check: Boolean = true): Int? {
        val file = file(item)
        val kindsFile = kindsFile(file)
        val kept = if (kindsFile.isFile && kindsFile.lastModified() >= file.lastModified()) {
            kindsFile.readText().trim().toIntOrNull()
        } else {
            null
        }
        if (kept != null && kept and DNS_CHECKED != 0) return kept
        if (check && available(item)) try {
            return Libcore.checkRuleSet(file.canonicalPath, format(item)).also { kindsFile.writeText(it.toString()) }
        } catch (e: Throwable) {
            // not loadable (the next round replaces it), or no core here (tests)
        }
        return kept?.let(::keptBefore)
    }

    /**
     * What a result without [DNS_CHECKED] (kept by an earlier version) is taken for where the file is not read anew:
     * a set with domains and IP CIDRs is not for DNS, since nothing says its IP CIDRs stand beside domains; one of
     * domains alone or of IP CIDRs alone stays as it was.
     */
    internal fun keptBefore(kinds: Int) =
        if (kinds and HAS_DOMAIN != 0 && kinds and HAS_IP != 0) kinds or NOT_FOR_DNS else kinds

    /**
     * Whether a DNS rule can use the rule-set: one with domains and nothing that takes a DNS rule further than those
     * ([NOT_FOR_DNS]). An IP-only one, or one that keeps its IP CIDRs in a rule of their own, would take every name
     * in the DNS rule (an address filter in sing-box 1.14's legacy DNS). By what the file holds alone: one whose file
     * was not read (an export of one not downloaded here) stays out of the DNS rule, since its name does not say how
     * it is laid out; its route rule has it all the same.
     */
    fun usableInDns(item: String, forExport: Boolean = false): Boolean {
        if (!fetchable(item) || !forExport && !available(item)) return false
        val kinds = kinds(item, check = !forExport) ?: return false
        return kinds and HAS_DOMAIN != 0 && kinds and NOT_FOR_DNS == 0
    }

    /** whether a file begins as a rule-set of its format: the magic "SRS" of a binary one, a JSON object */
    fun looksValid(head: ByteArray, format: String): Boolean = if (format == "binary") {
        head.size >= 4 && head[0] == 'S'.code.toByte() && head[1] == 'R'.code.toByte() && head[2] == 'S'.code.toByte()
    } else {
        head.firstOrNull { !it.toInt().toChar().isWhitespace() } == '{'.code.toByte()
    }

    /** The list without the `srs:` rule-sets not downloaded yet, and those it left out. */
    fun withoutMissing(list: List<String>): Pair<List<String>, List<String>> = list.partition { !isItem(it) || available(it) }

    /**
     * The rule-sets the running config has not from their files, not downloaded when the core started (ConfigBuilder
     * sets them): an `srs:` one left out, a remote one the core fetched itself and no DNS rule took. When a service
     * round gets one, the core restarts once to take it in.
     */
    @Volatile
    var missingInConfig: Set<String> = emptySet()

    /** the rule-sets the app downloads in a rule's lists, `srs:` and `rule-set:` */
    fun itemsOf(lists: List<String>) = lists.flatMap { it.listByLineOrComma() }.filter(::isStored).distinct()

    /**
     * Downloads the rule-sets of items whose files are missing or older than maxAgeMillis; how many it got. A
     * cancelled caller stops it between files. Only through the running core, [core] (the service's, connected:
     * libcore's ThroughCore), by its route rules, never from the device's own address around it: the ISP would see a
     * list's host and its SNI, and a list of what is blocked, on a host of lists, is what a user of the Russian preset
     * hides. With no core (the service off or still connecting, a round as it stops) the rest wait for the service's
     * round after its start ([updateSoon]); the daemon's lists wait for a connection alike (libcore/nikoservice's
     * rules.go). The service's process alone has the core: the UI asks it (ISagerNetService.updateRuleSets).
     */
    suspend fun update(items: Collection<String>, maxAgeMillis: Long, core: () -> BoxInstance?): Int =
        update(items, maxAgeMillis, core, ::download)

    /** [update] with the core's and the download's of a test */
    internal suspend fun <C : Any> update(
        items: Collection<String>,
        maxAgeMillis: Long,
        core: () -> C?,
        fetch: (String, File, C) -> Unit,
    ): Int = withContext(Dispatchers.IO) {
        var got = 0
        for (item in items.filter(::isStored).distinct()) {
            ensureActive()
            // asked for each list: a core that stopped since takes no more
            val through = core() ?: break
            if (!fetchable(item)) {
                Logs.w("rule-set ${listName(url(item))}: only https lists are fetched")
                continue
            }
            val file = file(item)
            if (file.isFile && System.currentTimeMillis() - file.lastModified() < maxAgeMillis) continue
            try {
                fetch(item, file, through)
                got++
            } catch (e: Exception) {
                Logs.w(failure(item, e))
            }
        }
        got
    }

    /**
     * A list's address as a log line names it: its scheme, host and file (the path's last segment, "…" for the rest),
     * without the user and password, the rest of the path, the query or the fragment, where a private list's URL
     * carries its token (`/sub/<token>/x.srs`, `?token=`; the logs go into bug reports). The daemon's lines name a list
     * by its host and file alike (libcore/nikoservice's listName).
     */
    internal fun listName(url: String): String {
        val scheme = url.substringBefore("://", "")
        val rest = if (scheme.isEmpty()) url else url.substring(scheme.length + 3)
        val address = rest.substringBefore('?').substringBefore('#')
        val authority = address.substringBefore('/')
        val host = authority.substringAfterLast('@')
        // the path as path.Clean has it
        val segments = ArrayDeque<String>()
        for (segment in address.substring(authority.length).split('/')) {
            when (segment) {
                "", "." -> {}
                ".." -> segments.removeLastOrNull()
                else -> segments.addLast(segment)
            }
        }
        val file = when (segments.size) {
            0 -> if (address.length > authority.length) "/" else ""
            1 -> "/" + segments.last()
            else -> "/…/" + segments.last()
        }
        return (if (scheme.isEmpty()) "" else "$scheme://") + host + file
    }

    /** an address in a text: libcore's client names the URL it failed on, the query in it, a server may echo it */
    private val ADDRESS = Regex("""[A-Za-z][A-Za-z0-9+.-]*://[^\s"'<>`]+""")

    /** A download's failure as the log has it: the list and the error by [listName], no token of the URL in them. */
    internal fun failure(item: String, e: Throwable): String {
        val url = url(item)
        val text = e.readableMessage.replace(url, listName(url)).replace(ADDRESS) { listName(it.value) }
        return "rule-set ${listName(url)}: $text"
    }

    /**
     * A download through [core], the running one: its router takes each connection as one coming in, and the route
     * rules decide it as an app's to the same host (a host no rule names: the proxy), in proxy mode and in VPN mode
     * alike. Never by the local proxy's port (closed in VPN mode unless the user opened it, another app's then) nor by
     * a plain dial, which goes around the core while the VPN is not up: a core that stopped fails it.
     */
    private fun download(item: String, file: File, core: BoxInstance) {
        val client = Libcore.newHttpClient().apply {
            modernTLS()
            keepAlive()
            // a server that answers and then goes quiet would hold the update loop for good: bounded overall and
            // between reads
            setTimeout(120_000)
            setIdleTimeout(30_000)
        }
        Libcore.throughCore(client, core)
        try {
            val response = client.newRequest().apply { setURL(url(item)) }.execute()
            // refused before a byte is saved when the server says it is larger (libcore bounds any body anyway)
            val length = Util.getStringBox(response.getHeader("Content-Length")).toLongOrNull()
            check(length == null || length <= MAX_SIZE) { "rule-set of $length bytes" }
            file.parentFile?.mkdirs()
            // the UI's process and the service's may fetch the same file at once: each writes its own
            val tmp = File(file.parentFile, "${file.name}.${UUID.randomUUID()}.tmp")
            try {
                response.writeTo(tmp.canonicalPath)
                val head = ByteArray(16)
                val read = tmp.inputStream().use { it.read(head) }
                check(tmp.length() in 5..MAX_SIZE && looksValid(head.copyOf(maxOf(read, 0)), format(item))) {
                    "not a rule-set (${tmp.length()} bytes)"
                }
                // read as the core reads it: a file it can not load (a newer format, say) would fail every start
                val kinds = Libcore.checkRuleSet(tmp.canonicalPath, format(item))
                check(tmp.renameTo(file)) { "can not replace ${file.name}" }
                // after the file: a kinds file older than it is not taken
                kindsFile(file).writeText(kinds.toString())
            } finally {
                tmp.delete()
            }
        } finally {
            client.close()
        }
    }

    /** the rule-sets of the enabled rules */
    fun enabledItems() = SagerDatabase.rulesDao.enabledRules().flatMap { itemsOf(listOf(it.domains, it.ip)) }.distinct()

    /** Removes the files no rule names any more (a rule turned off keeps its), and downloads left half done. */
    fun removeUnused() {
        val used = SagerDatabase.rulesDao.allRules().flatMap { itemsOf(listOf(it.domains, it.ip)) }.map { file(it).name }.toSet()
        val hourAgo = System.currentTimeMillis() - 3_600_000L
        dir().listFiles()?.forEach {
            val unused = when {
                it.name.endsWith(".tmp") -> it.lastModified() < hourAgo
                else -> it.name.removeSuffix(".kinds") !in used
            }
            if (unused) it.delete()
        }
    }

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private var job: Job? = null

    /**
     * While the core runs: the enabled rules' rule-sets that are missing or stale, once the proxy has settled after
     * the start and then every rule-set update interval (the core reloads a file the app replaces), each through
     * [core], the service's running one while it is connected. stop() ends it.
     */
    fun updateSoon(core: () -> BoxInstance?) {
        job?.cancel()
        job = scope.launch {
            delay(20_000)
            while (true) {
                removeUnused()
                val interval = DataStore.ruleSetUpdateHours.coerceIn(1, 24 * 30) * 3_600_000L
                val items = enabledItems()
                // stale by the next round: what this one fetched is older than the interval by then, less a margin
                val got = if (items.isEmpty()) 0 else update(items, interval - 600_000L, core)
                if (got > 0) Logs.i("rule-sets: $got updated, the core reloads them")
                // a list the running config left out is here: one restart takes it in (and lets the preset's direct
                // rule in once its blocked lists are here); the next build sets what is still missing
                val arrived = missingInConfig.filter(::available)
                if (arrived.isNotEmpty() && DataStore.serviceState.started) {
                    missingInConfig = emptySet()
                    Logs.i("rule-sets: ${arrived.size} the core started without are here, restarting it")
                    SagerNet.reloadService(force = true)
                    return@launch
                }
                delay(interval)
            }
        }
    }

    /** The service stops: no more updates until the next start. */
    fun stop() {
        job?.cancel()
        job = null
    }
}
