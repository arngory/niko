package io.niko

import io.niko.database.DataStore
import io.niko.database.SagerDatabase
import io.niko.fmt.LOCAL_PROXY_USER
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
import libcore.Libcore
import java.io.File
import java.security.MessageDigest
import java.util.UUID

/**
 * Rule-sets the app downloads and the core reads from a file: `srs:https://…/geosite-x.srs` in a rule's lists.
 *
 * A remote rule-set (`rule-set:`) is downloaded by the core as it starts, and sing-box does not start when that first
 * download fails: through a DNS tunnel a list of 500 KB can take a minute. One of these is left out of the config
 * until its file is here (a rule it leaves without any address is left out whole), and the core reloads a file when
 * the app replaces it. The app fetches them through the proxy when it runs (as the route assets): those older than
 * the rule-set update interval after each start, and then every interval while the service runs.
 *
 * A download a DNS rule can not take ([NOT_FOR_DNS], or no domains) does not replace a file one can ([keep]): the
 * running config may have that set in a DNS rule, and the core reads the file again while its DNS rules stay as they
 * were built (sing-box's legacy DNS mode, which the build's rules are in, does not look at a set again) — every name
 * asked would go to that rule's server, the direct resolver for a rule that goes direct. The download waits beside
 * the file as its pending version, "<file>.pending" and its kinds: a build takes the set by the pending version's
 * kinds (out of the DNS rule), the service restarts once for a set the running config has in a DNS rule, and the
 * pending version replaces the file where the running config has the set in none ([promote]). libcore/ruleset's
 * Files do the same on the desktop.
 */
object RuleSetFiles {

    const val PREFIX = "srs:"

    /** what a rule-set file may weigh at most */
    private const val MAX_SIZE = 32L shl 20

    /** the files' directory; tests set their own */
    @Volatile
    var dir: () -> File = { File(SagerNet.application.filesDir, "rule-sets") }

    fun isItem(item: String) = item.startsWith(PREFIX)

    fun url(item: String) = item.removePrefix(PREFIX).trim()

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

    /** a newer version of the file that a DNS rule can not take, waiting beside it (see the object's notes) */
    private fun pendingFile(file: File) = File(file.parentFile, file.name + ".pending")

    /** whether a DNS rule can take a set of these kinds: domains, and nothing that takes it further ([NOT_FOR_DNS]) */
    private fun fitForDns(kinds: Int) = kinds and HAS_DOMAIN != 0 && kinds and NOT_FOR_DNS == 0

    /** the kinds of the item's pending version, where there is one (with its check's kinds, not older than it) */
    private fun pendingKinds(item: String): Int? {
        val pending = pendingFile(file(item))
        if (!fetchable(item) || !pending.isFile || pending.length() == 0L) return null
        val kindsFile = kindsFile(pending)
        if (!kindsFile.isFile || kindsFile.lastModified() < pending.lastModified()) return null
        return kindsFile.readText().trim().toIntOrNull()?.takeIf { it and DNS_CHECKED != 0 }
    }

    /** whether a newer version of the item waits beside its file */
    internal fun hasPending(item: String) = pendingKinds(item) != null

    /**
     * What the downloaded rule-set holds: kept from its check at the download, or, with [check], checked now for a
     * file without one (downloaded before the check, or the app stopped between the two) or with one an earlier
     * version kept (no [DNS_CHECKED]); null when it can not be told. Without [check] the file is not read: an export
     * builds its config on the UI thread. What an earlier version kept is taken only where the file is not read now
     * ([keptBefore]). A pending version's where there is one: the next build's (it is one a DNS rule can not take).
     */
    fun kinds(item: String, check: Boolean = true): Int? = pendingKinds(item) ?: liveKinds(item, check)

    /** [kinds] of the file in use, whatever is pending */
    private fun liveKinds(item: String, check: Boolean): Int? {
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
        return fitForDns(kinds)
    }

    /** whether a file begins as a rule-set of its format: the magic "SRS" of a binary one, a JSON object */
    fun looksValid(head: ByteArray, format: String): Boolean = if (format == "binary") {
        head.size >= 4 && head[0] == 'S'.code.toByte() && head[1] == 'R'.code.toByte() && head[2] == 'S'.code.toByte()
    } else {
        head.firstOrNull { !it.toInt().toChar().isWhitespace() } == '{'.code.toByte()
    }

    /** The list without the rule-sets not downloaded yet, and those it left out. */
    fun withoutMissing(list: List<String>): Pair<List<String>, List<String>> = list.partition { !isItem(it) || available(it) }

    /**
     * The rule-sets the running config left out, not downloaded when the core started (ConfigBuilder sets them): when
     * a service round gets one, the core restarts once to take it in.
     */
    @Volatile
    var missingInConfig: Set<String> = emptySet()

    /**
     * The rule-sets the running config has in its DNS rules (ConfigBuilder sets them; null while a build runs, or
     * where it did not say): a pending version of one of them waits for a restart, of any other replaces its file
     * ([promote]).
     */
    @Volatile
    var dnsInConfig: Set<String>? = null

    /** the rule-sets in a rule's lists */
    fun itemsOf(lists: List<String>) = lists.flatMap { it.listByLineOrComma() }.filter(::isItem).distinct()

    /**
     * Downloads the rule-sets of items whose files are missing or older than maxAgeMillis; how many it got. A
     * cancelled caller stops it between files. serviceRound: the service's own, which stops as the service does and
     * goes as the service's mode says (see download).
     */
    suspend fun update(items: Collection<String>, maxAgeMillis: Long, serviceRound: Boolean = false): Int =
        withContext(Dispatchers.IO) {
            var got = 0
            for (item in items.filter(::isItem).distinct()) {
                ensureActive()
                if (serviceRound && !DataStore.serviceState.started) break
                if (!fetchable(item)) {
                    Logs.w("rule-set ${url(item)}: only https lists are fetched")
                    continue
                }
                if (fresh(item, maxAgeMillis, System.currentTimeMillis())) continue
                try {
                    download(item, file(item), serviceRound)
                    got++
                } catch (e: Exception) {
                    Logs.w("rule-set ${url(item)}: ${e.readableMessage}")
                }
            }
            got
        }

    /** whether the item was fetched within maxAgeMillis: its file, or a pending version (the newest fetched) */
    internal fun fresh(item: String, maxAgeMillis: Long, now: Long): Boolean {
        val file = file(item)
        val pending = pendingFile(file)
        val fetched = maxOf(
            if (file.isFile) file.lastModified() else 0L,
            if (pendingKinds(item) != null) pending.lastModified() else 0L,
        )
        return fetched > 0L && now - fetched < maxAgeMillis
    }

    /**
     * Whether a download must go through the local proxy's port: in proxy mode while the service runs (never around
     * it: the device's own address), and the service's own round by its mode alone, so one starting as the service
     * stops does not go around either. In VPN mode the app's own requests go through the TUN, and the port is closed
     * unless the user set it up for other apps.
     */
    fun mustUseLocalProxy(serviceRound: Boolean, serviceMode: String, started: Boolean) =
        serviceMode != Key.MODE_VPN && (serviceRound || started)

    private fun download(item: String, file: File, serviceRound: Boolean) {
        val client = Libcore.newHttpClient().apply {
            modernTLS()
            keepAlive()
            trySocks5(DataStore.mixedPort, LOCAL_PROXY_USER, DataStore.localProxyPassword)
            if (mustUseLocalProxy(serviceRound, DataStore.serviceMode, DataStore.serviceState.started)) requireSocks5()
            // a server that answers and then goes quiet would hold the update loop for good: bounded overall and
            // between reads
            setTimeout(120_000)
            setIdleTimeout(30_000)
        }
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
                keep(item, tmp, kinds)
            } finally {
                tmp.delete()
            }
        } finally {
            client.close()
        }
    }

    /**
     * Puts a checked download in place: as the item's file, its kinds after it, and no pending version left (this one
     * is newer); but where the file in use is one a DNS rule can take and the download is not, beside it as its
     * pending version (see the object's notes).
     */
    @Synchronized
    internal fun keep(item: String, download: File, kinds: Int) {
        val file = file(item)
        val target = if (!fitForDns(kinds) && available(item) && liveKinds(item, true)?.let(::fitForDns) == true) {
            pendingFile(file)
        } else {
            file
        }
        check(download.renameTo(target)) { "can not replace ${file.name}" }
        // after the file: a kinds file older than it is not taken
        kindsFile(target).writeText(kinds.toString())
        if (target == file) {
            pendingFile(file).delete()
            kindsFile(pendingFile(file)).delete()
        }
    }

    /**
     * Puts the pending version of each of the items the running config has in no DNS rule ([dnsInConfig]) in place
     * of its file, its kinds after it: the core reads the file again, and a pending version is one a DNS rule can not
     * take. The config that just started took the pending versions there were so. Those put in place.
     */
    @Synchronized
    fun promote(items: Collection<String>): List<String> = items.filter { item ->
        val inDns = dnsInConfig ?: return@filter false
        if (item in inDns || pendingKinds(item) == null) return@filter false
        val file = file(item)
        pendingFile(file).renameTo(file).also { if (it) kindsFile(pendingFile(file)).renameTo(kindsFile(file)) }
    }

    /** the items whose pending version waits for the service to restart: the running config has them in a DNS rule */
    fun waitingForRestart(items: Collection<String>): List<String> {
        val inDns = dnsInConfig ?: return emptyList()
        return items.filter { it in inDns && pendingKinds(it) != null }
    }

    /** the rule-sets of the enabled rules */
    fun enabledItems() = SagerDatabase.rulesDao.enabledRules().flatMap { itemsOf(listOf(it.domains, it.ip)) }.distinct()

    /**
     * Removes the files no rule names any more (a rule turned off keeps its), with their kinds and pending versions,
     * and downloads left half done.
     */
    fun removeUnused(
        items: Collection<String> = SagerDatabase.rulesDao.allRules().flatMap { itemsOf(listOf(it.domains, it.ip)) },
    ) {
        val used = items.map { file(it).name }.toSet()
        val hourAgo = System.currentTimeMillis() - 3_600_000L
        dir().listFiles()?.forEach {
            val unused = when {
                it.name.endsWith(".tmp") -> it.lastModified() < hourAgo
                else -> it.name.removeSuffix(".kinds").removeSuffix(".pending") !in used
            }
            if (unused) it.delete()
        }
    }

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private var job: Job? = null

    /**
     * While the core runs: the enabled rules' rule-sets that are missing or stale, once the proxy has settled after
     * the start and then every rule-set update interval (the core reloads a file the app replaces). stop() ends it.
     */
    fun updateSoon() {
        job?.cancel()
        job = scope.launch {
            // the pending versions the config that just started took (its build took the sets out of the DNS rules)
            promote(enabledItems()).let { if (it.isNotEmpty()) Logs.i("rule-sets: ${it.size} newer versions in place") }
            delay(20_000)
            while (true) {
                removeUnused()
                val interval = DataStore.ruleSetUpdateHours.coerceIn(1, 24 * 30) * 3_600_000L
                val items = enabledItems()
                // stale by the next round: what this one fetched is older than the interval by then, less a margin
                val got = if (items.isEmpty()) 0 else update(items, interval - 600_000L, serviceRound = true)
                if (got > 0) Logs.i("rule-sets: $got updated, the core reloads them")
                ensureActive()
                // a newer version a DNS rule can not take: in place of a set the running config has in no DNS rule;
                // for one it has in one, a restart takes the set out of it, and the next start puts it in place
                promote(items)
                val waiting = waitingForRestart(items)
                // a list the running config left out is here: one restart takes it in (and lets the preset's direct
                // rule in once its blocked lists are here); the next build sets what is still missing
                val arrived = missingInConfig.filter(::available)
                if ((arrived.isNotEmpty() || waiting.isNotEmpty()) && DataStore.serviceState.started) {
                    missingInConfig = emptySet()
                    if (arrived.isNotEmpty()) {
                        Logs.i("rule-sets: ${arrived.size} the core started without are here, restarting it")
                    }
                    if (waiting.isNotEmpty()) {
                        Logs.i("rule-sets: ${waiting.size} no longer fit for DNS rules, restarting the core")
                    }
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
