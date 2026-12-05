package io.niko

import io.niko.SingBoxOptions.DNSRule_DefaultOptions
import io.niko.SingBoxOptions.RuleSet
import io.niko.SingBoxOptions.Rule_DefaultOptions
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class RuleSetTest {

    private val dir = java.nio.file.Files.createTempDirectory("rule-sets").toFile()
    private val domainSet = "rule-set:https://example.com/geosite-ru-blocked.srs"
    private val ipSet = "rule-set:https://example.com/geoip-ru-blocked.srs"

    init {
        RuleSetFiles.dir = { dir }
    }

    /** the app's download of an item, with what its check found kept beside it (none: not checked) */
    private fun download(item: String, kinds: Int?) {
        RuleSetFiles.file(item).apply { parentFile?.mkdirs(); writeBytes("SRS\u0001data".toByteArray()) }
        val kindsFile = java.io.File(RuleSetFiles.file(item).path + ".kinds")
        if (kinds == null) kindsFile.delete() else kindsFile.writeText(kinds.toString())
    }

    @Test
    fun routeRuleKeepsRuleSetsOfBothLists() {
        val rule = Rule_DefaultOptions()
        rule.makeSingBoxRule(listOf("geosite:ru", domainSet, "example.org"), false)
        rule.makeSingBoxRule(listOf("geoip:ru", ipSet, "10.0.0.0/8"), true)
        assertEquals(listOf("geosite:ru", domainSet, "geoip:ru", ipSet), rule.rule_set)
        assertEquals(listOf("example.org"), rule.domain_suffix)
        assertEquals(listOf("10.0.0.0/8"), rule.ip_cidr)
    }

    /**
     * A remote rule-set goes into a DNS rule by its file, as an srs: one: not by its name (a set named for domains may
     * keep its IP CIDRs in a rule of their own, which the core's DNS takes for every name).
     */
    @Test
    fun dnsRuleTakesRemoteRuleSetsByTheirFiles() {
        RuleSetFiles.file(domainSet).delete()
        RuleSetFiles.file(ipSet).delete()
        // not downloaded yet: the core fetches them itself, no DNS rule takes them
        val rule = DNSRule_DefaultOptions()
        rule.makeSingBoxRule(listOf(domainSet, ipSet, "example.org"))
        assertNull(rule.rule_set)
        assertEquals(listOf("example.org"), rule.domain_suffix)
        // downloaded: by what the check found
        val apart = "rule-set:https://example.com/geosite-apart.srs"
        download(domainSet, RuleSetFiles.HAS_DOMAIN or RuleSetFiles.DNS_CHECKED)
        download(ipSet, RuleSetFiles.HAS_IP or RuleSetFiles.NOT_FOR_DNS or RuleSetFiles.DNS_CHECKED)
        download(apart, RuleSetFiles.HAS_DOMAIN or RuleSetFiles.HAS_IP or RuleSetFiles.NOT_FOR_DNS or RuleSetFiles.DNS_CHECKED)
        val checked = DNSRule_DefaultOptions().apply { makeSingBoxRule(listOf(domainSet, ipSet, apart)) }
        assertEquals(listOf(domainSet), checked.rule_set)
        // over http: never the app's to fetch, a file under its name never taken
        val plain = "rule-set:http://example.com/geosite-plain.srs"
        download(plain, RuleSetFiles.HAS_DOMAIN or RuleSetFiles.DNS_CHECKED)
        assertNull(DNSRule_DefaultOptions().apply { makeSingBoxRule(listOf(plain)) }.rule_set)
        // an export: by what is kept here alone, the file not read; one not downloaded here in none
        val notHere = "rule-set:https://example.com/geosite-not-here.srs"
        val exported = DNSRule_DefaultOptions().apply {
            makeSingBoxRule(listOf(domainSet, ipSet, apart, plain, notHere), forExport = true)
        }
        assertEquals(listOf(domainSet), exported.rule_set)
    }

    @Test
    fun remoteRuleSetDefinition() {
        val json = "rule-set:https://example.com/list.json?v=2"
        RuleSetFiles.file(domainSet).delete()
        RuleSetFiles.file(json).delete()
        // not downloaded yet: the core's own, as before
        val sets = mutableListOf<RuleSet>()
        generateRuleSet(listOf(domainSet, json, "geosite:ru"), sets, 72)
        val remote = sets[0]
        assertEquals("remote", remote.type)
        assertEquals(domainSet, remote.tag)
        assertEquals("https://example.com/geosite-ru-blocked.srs", remote.url)
        assertEquals("binary", remote.format)
        assertEquals("72h", remote.update_interval)
        assertEquals("source", sets[1].format)
        assertEquals("local", sets[2].type)
        // downloaded: a local one by its file, in its format
        download(domainSet, RuleSetFiles.HAS_DOMAIN or RuleSetFiles.DNS_CHECKED)
        download(json, RuleSetFiles.HAS_DOMAIN or RuleSetFiles.DNS_CHECKED)
        val local = mutableListOf<RuleSet>()
        generateRuleSet(listOf(domainSet, json), local, 72)
        assertEquals(listOf("local", "local"), local.map { it.type })
        assertEquals(listOf(domainSet, json), local.map { it.tag })
        assertEquals(RuleSetFiles.file(domainSet).absolutePath, local[0].path)
        assertEquals(listOf("binary", "source"), local.map { it.format })
        assertTrue(local[1].path.endsWith(".json"))
        // an export names it by its URL all the same: this device's file means nothing elsewhere
        val exported = mutableListOf<RuleSet>()
        generateRuleSet(listOf(domainSet), exported, 72, forExport = true)
        assertEquals("remote", exported.single().type)
        assertEquals("https://example.com/geosite-ru-blocked.srs", exported.single().url)
    }
}

/** Rule-sets the app downloads (srs:) and the Russian preset. */
class RuleSetFilesTest {

    private val dir = java.nio.file.Files.createTempDirectory("rule-sets").toFile()
    private val domains = "srs:https://example.com/geosite-ru-blocked.srs"
    private val ips = "srs:https://example.com/geoip-ru-blocked.srs"

    init {
        RuleSetFiles.dir = { dir }
    }

    @Test
    fun filesByURL() {
        val file = RuleSetFiles.file(domains)
        assertEquals(dir, file.parentFile)
        assertEquals(file, RuleSetFiles.file("srs: https://example.com/geosite-ru-blocked.srs"))
        org.junit.Assert.assertNotEquals(file, RuleSetFiles.file(ips))
        assertEquals("source", RuleSetFiles.format("srs:https://example.com/list.json?v=2"))
        assertEquals("binary", RuleSetFiles.format(domains))
        assertTrue(RuleSetFiles.file("srs:https://example.com/list.json").name.endsWith(".json"))
        assertTrue(RuleSetFiles.looksValid("SRS\u0001xx".toByteArray(), "binary"))
        org.junit.Assert.assertFalse(RuleSetFiles.looksValid("<html>".toByteArray(), "binary"))
        assertTrue(RuleSetFiles.looksValid("  {\"version\":2".toByteArray(), "source"))
        org.junit.Assert.assertFalse(RuleSetFiles.looksValid("SRS\u0001".toByteArray(), "source"))
        assertEquals(listOf(domains, ips), RuleSetFiles.itemsOf(listOf("$domains\ndomain:ru", "$ips,10.0.0.0/8", domains)))
    }

    /**
     * A remote rule-set (`rule-set:`) is the app's to download as an srs: one: its file in the same place, named by its
     * URL's SHA-256 (never the URL's text, which may hold a token), the same file as an srs: item of that URL; one
     * over http is not (the core fetches it itself, as before).
     */
    @Test
    fun remoteRuleSetsAreStoredToo() {
        val remote = "rule-set:https://example.com/geosite-ru-blocked.srs?token=fake-token"
        val plain = "rule-set:http://example.com/geosite-x.srs"
        assertTrue(RuleSetFiles.isStored(remote) && RuleSetFiles.isStored(domains))
        org.junit.Assert.assertFalse(RuleSetFiles.isStored(plain) || RuleSetFiles.isStored("geosite:ru"))
        assertEquals("https://example.com/geosite-ru-blocked.srs?token=fake-token", RuleSetFiles.url(remote))
        val file = RuleSetFiles.file(remote)
        assertEquals(dir, file.parentFile)
        assertEquals(file, RuleSetFiles.file("srs:https://example.com/geosite-ru-blocked.srs?token=fake-token"))
        assertTrue(file.name.matches(Regex("[0-9a-f]{32}\\.srs")))
        assertEquals("source", RuleSetFiles.format("rule-set:https://example.com/list.json?v=2"))
        // the lists the service round fetches and the files it keeps: both kinds, one over http left to the core
        assertEquals(listOf(remote, domains), RuleSetFiles.itemsOf(listOf("$remote\n$plain", domains)))
        // a remote one not downloaded stays in the config (the core's own download): not left out
        RuleSetFiles.file(remote).delete()
        assertEquals(listOf(remote) to emptyList<String>(), RuleSetFiles.withoutMissing(listOf(remote)))
        org.junit.Assert.assertFalse(RuleSetFiles.available(remote))
        file.apply { parentFile?.mkdirs(); writeBytes("SRS\u0001data".toByteArray()) }
        assertTrue(RuleSetFiles.available(remote))
        org.junit.Assert.assertFalse(RuleSetFiles.available(plain))
    }

    /**
     * A log line names a list by its scheme, host and path: a private list's token in its user, password, query or
     * fragment stays out, of the error text too (libcore's client names the URL it failed on, a server may echo it).
     */
    @Test
    fun logLinesNameNoToken() {
        val item = "rule-set:https://user:secret@lists.example.com/private/geosite.srs?token=fake-token#part"
        assertEquals("https://lists.example.com/…/geosite.srs", RuleSetFiles.listName(RuleSetFiles.url(item)))
        assertEquals("lists.example.com/x.srs", RuleSetFiles.listName("lists.example.com/x.srs?token=fake-token"))
        // of the path, the file alone: a token may be a segment of it; the path as the daemon cleans it
        assertEquals("https://lists.example.com/…/x.srs", RuleSetFiles.listName("https://lists.example.com/sub/fake-token/x.srs"))
        assertEquals("https://lists.example.com/b.srs", RuleSetFiles.listName("https://lists.example.com/a/../b.srs"))
        assertEquals("https://lists.example.com/", RuleSetFiles.listName("https://lists.example.com/"))
        assertEquals("https://lists.example.com", RuleSetFiles.listName("https://lists.example.com"))
        val failed = Exception(
            "Get \"https://user:***@lists.example.com/private/geosite.srs?token=fake-token#part\": dial tcp: " +
                "lookup lists.example.com: no such host"
        )
        assertEquals(
            "rule-set https://lists.example.com/…/geosite.srs: Get \"https://lists.example.com/…/geosite.srs\": " +
                "dial tcp: lookup lists.example.com: no such host",
            RuleSetFiles.failure(item, failed),
        )
        val echoed = RuleSetFiles.failure(
            "srs:https://lists.example.com/x.srs?key=fake-token",
            Exception("HTTP 403 Forbidden: no access to https://lists.example.com/x.srs?key=fake-token, sorry"),
        )
        assertEquals(
            "rule-set https://lists.example.com/x.srs: HTTP 403 Forbidden: no access to https://lists.example.com/x.srs, sorry",
            echoed,
        )
        for (line in listOf(RuleSetFiles.failure(item, failed), echoed)) {
            org.junit.Assert.assertFalse(line, listOf("fake-token", "user", "secret", "#part").any { it in line })
        }
        // what an update writes to the log of a download that failed so, and of a list not over https
        val secret = "rule-set:https://lists.example.com/sub/fake-token/geosite.srs?key=fake-token"
        val plain = "srs:http://lists.example.com/sub/fake-token/plain.srs?key=fake-token"
        val log = loggedBy {
            kotlinx.coroutines.runBlocking {
                RuleSetFiles.update(listOf(secret, plain), 0, { Unit }) { asked, _, _ ->
                    throw Exception("Get \"${RuleSetFiles.url(asked)}\": EOF")
                }
            }
        }
        assertTrue(log, "rule-set https://lists.example.com/…/geosite.srs: Get \"https://lists.example.com/…/geosite.srs\": EOF" in log)
        assertTrue(log, "rule-set http://lists.example.com/…/plain.srs: only https lists are fetched" in log)
        org.junit.Assert.assertFalse(log, "fake-token" in log)
    }

    /** what the app's log has of [block]: in a JVM test, Logs prints its lines */
    private fun loggedBy(block: () -> Unit): String {
        val out = System.out
        val captured = java.io.ByteArrayOutputStream()
        System.setOut(java.io.PrintStream(captured, true))
        try {
            block()
        } finally {
            System.setOut(out)
        }
        return captured.toString()
    }

    @Test
    fun ruleSetsAsLocalFiles() {
        val rule = Rule_DefaultOptions()
        rule.makeSingBoxRule(listOf(domains, "example.org"), false)
        rule.makeSingBoxRule(listOf(ips), true)
        assertEquals(listOf(domains, ips), rule.rule_set)
        val sets = mutableListOf<RuleSet>()
        generateRuleSet(rule.rule_set, sets, 24)
        assertEquals("local", sets[0].type)
        assertEquals(RuleSetFiles.file(domains).absolutePath, sets[0].path)
        assertEquals("binary", sets[0].format)
        // a DNS rule takes a downloaded rule-set with domains (by what its check found, kept beside it), not one of IP
        // CIDRs only whatever its name, nor one not downloaded
        fun download(item: String, kinds: Int?) {
            RuleSetFiles.file(item).apply { parentFile?.mkdirs(); writeBytes("SRS\u0001data".toByteArray()) }
            val kindsFile = java.io.File(RuleSetFiles.file(item).path + ".kinds")
            if (kinds == null) kindsFile.delete() else kindsFile.writeText(kinds.toString())
        }
        download(domains, RuleSetFiles.HAS_DOMAIN)
        val cidrs = "srs:https://example.com/ru-cidr.srs"
        download(cidrs, RuleSetFiles.HAS_IP)
        RuleSetFiles.file(ips).delete()
        val dns = DNSRule_DefaultOptions()
        dns.makeSingBoxRule(listOf(domains, cidrs, ips))
        assertEquals(listOf(domains), dns.rule_set)
        assertTrue(dns.hasDomain())
        val none = DNSRule_DefaultOptions().apply { makeSingBoxRule(listOf(cidrs)) }
        org.junit.Assert.assertFalse(none.hasDomain())
        // a file whose kinds are not known (no check here: no core in the test) is in no DNS rule, whatever its name:
        // the name does not say how the set is laid out
        val unknownIP = "srs:https://example.com/geoip-x.srs"
        download(unknownIP, null)
        download("srs:https://example.com/geosite-x.srs", null)
        org.junit.Assert.assertFalse(RuleSetFiles.usableInDns(unknownIP))
        org.junit.Assert.assertFalse(RuleSetFiles.usableInDns("srs:https://example.com/geosite-x.srs"))
        // a set with domains and IP CIDRs, by what its check says of its rules: IP CIDRs beside the domains of a rule
        // are the rule's, IP CIDRs in a rule of their own (or a rule by query type) keep the set out of a DNS rule,
        // which the core would take for every name
        val together = "srs:https://example.com/together.srs"
        val apart = "srs:https://example.com/apart.srs"
        val typed = "srs:https://example.com/typed.srs"
        val both = RuleSetFiles.HAS_DOMAIN or RuleSetFiles.HAS_IP
        download(together, both or RuleSetFiles.DNS_CHECKED)
        download(apart, both or RuleSetFiles.NOT_FOR_DNS or RuleSetFiles.DNS_CHECKED)
        download(typed, RuleSetFiles.HAS_DOMAIN or RuleSetFiles.NOT_FOR_DNS or RuleSetFiles.DNS_CHECKED)
        val laidOut = DNSRule_DefaultOptions().apply { makeSingBoxRule(listOf(together, apart, typed)) }
        assertEquals(listOf(together), laidOut.rule_set)
        val route = Rule_DefaultOptions().apply { makeSingBoxRule(listOf(together, apart, typed), false) }
        assertEquals(listOf(together, apart, typed), route.rule_set)
        // what an earlier version's check kept says what a set holds, not how: where the file is not read anew (an
        // export; here, with no core) a set of both is not for DNS, one of domains alone is what it was
        val before = "srs:https://example.com/before.srs"
        download(before, both)
        assertEquals(both or RuleSetFiles.NOT_FOR_DNS, RuleSetFiles.kinds(before))
        assertEquals(both or RuleSetFiles.NOT_FOR_DNS, RuleSetFiles.kinds(before, check = false))
        org.junit.Assert.assertFalse(RuleSetFiles.usableInDns(before))
        org.junit.Assert.assertFalse(RuleSetFiles.usableInDns(before, forExport = true))
        assertEquals(RuleSetFiles.HAS_DOMAIN, RuleSetFiles.kinds(domains, check = false))
        assertTrue(RuleSetFiles.usableInDns(domains, forExport = true))
        assertEquals(RuleSetFiles.HAS_IP, RuleSetFiles.keptBefore(RuleSetFiles.HAS_IP))
        // a kinds file older than its file is not about it
        val stale = java.io.File(RuleSetFiles.file(cidrs).path + ".kinds")
        stale.setLastModified(RuleSetFiles.file(cidrs).lastModified() - 60_000)
        assertEquals(null, RuleSetFiles.kinds(cidrs))
        download(cidrs, RuleSetFiles.HAS_IP)
        // an exported config names them by URL, as remote rule-sets (those over https only); its DNS rule by what is
        // known here alone: one not downloaded here is not in it, whatever its name
        val exported = mutableListOf<RuleSet>()
        generateRuleSet(listOf(domains, "srs:http://example.com/geosite-x.srs"), exported, 24, forExport = true)
        assertEquals(1, exported.size)
        assertEquals("remote", exported[0].type)
        assertEquals("https://example.com/geosite-ru-blocked.srs", exported[0].url)
        val notHere = "srs:https://example.com/geosite-not-here.srs"
        val exportedDns = DNSRule_DefaultOptions().apply {
            makeSingBoxRule(listOf(notHere, domains, cidrs, ips, apart, together), forExport = true)
        }
        assertEquals(listOf(domains, together), exportedDns.rule_set)
    }

    /**
     * A list a DNS rule takes, updated to one it can not (its subnets in a rule of their own): the running core, which
     * reads the file again and keeps its DNS rules as built, would send every name to the direct resolver. The update
     * waits beside the file; the next build takes the set out of the DNS rule, from the file's path; the service
     * restarts once where the running config has the set in a DNS rule, and the pending version replaces the file
     * where it has it in none. Unfit to fit, fit to fit and unfit to unfit replace the file as before.
     */
    @Test
    fun unfitUpdateWaitsForTheNextBuild() {
        val item = "srs:https://example.com/pending.srs"
        val file = RuleSetFiles.file(item)
        val pending = java.io.File(file.path + ".pending")
        val fit = RuleSetFiles.HAS_DOMAIN or RuleSetFiles.DNS_CHECKED
        val apart = RuleSetFiles.HAS_DOMAIN or RuleSetFiles.HAS_IP or RuleSetFiles.NOT_FOR_DNS or RuleSetFiles.DNS_CHECKED
        val ipOnly = RuleSetFiles.HAS_IP or RuleSetFiles.DNS_CHECKED
        fun download(body: String, kinds: Int) {
            dir.mkdirs()
            val tmp = java.io.File(dir, "${file.name}.${java.util.UUID.randomUUID()}.tmp")
            tmp.writeText("SRS\u0001$body")
            RuleSetFiles.keep(item, tmp, kinds)
        }
        fun holds(live: String, waiting: String?) {
            assertEquals("SRS\u0001$live", file.readText())
            if (waiting == null) {
                org.junit.Assert.assertFalse(pending.exists() || RuleSetFiles.hasPending(item))
            } else {
                assertEquals("SRS\u0001$waiting", pending.readText())
                assertTrue(RuleSetFiles.hasPending(item))
            }
        }
        fun inDnsRule() = DNSRule_DefaultOptions().apply { makeSingBoxRule(listOf(item)) }.rule_set.orEmpty().contains(item)

        download("fit", fit)
        holds("fit", null)
        assertTrue(inDnsRule())
        // the running config has it in a DNS rule; the update waits, the next build takes it out, from the same path
        RuleSetFiles.dnsInConfig = setOf(item)
        download("apart", apart)
        holds("fit", "apart")
        org.junit.Assert.assertFalse(inDnsRule())
        assertEquals(apart, RuleSetFiles.kinds(item))
        val route = Rule_DefaultOptions().apply { makeSingBoxRule(listOf(item), false) }
        val sets = mutableListOf<RuleSet>()
        generateRuleSet(route.rule_set, sets, 24)
        assertEquals(file.absolutePath, sets[0].path)
        // fresh by the pending version; kept with its file
        val now = System.currentTimeMillis()
        file.setLastModified(now - 7_200_000L)
        java.io.File(file.path + ".kinds").setLastModified(now - 7_200_000L)
        assertTrue(RuleSetFiles.fresh(item, 3_600_000L, now))
        RuleSetFiles.removeUnused(listOf(item))
        holds("fit", "apart")
        // the running config has it in a DNS rule: it waits for a restart, it is not put in place
        assertEquals(listOf(item), RuleSetFiles.waitingForRestart(listOf(item)))
        assertEquals(emptyList<String>(), RuleSetFiles.promote(listOf(item)))
        holds("fit", "apart")
        // nor while a build runs (it has not said which sets its DNS rules have)
        RuleSetFiles.dnsInConfig = null
        assertEquals(emptyList<String>(), RuleSetFiles.promote(listOf(item)))
        assertEquals(emptyList<String>(), RuleSetFiles.waitingForRestart(listOf(item)))
        holds("fit", "apart")
        // the config of the restart has it in no DNS rule: in place, with its kinds, nothing waits
        RuleSetFiles.dnsInConfig = emptySet()
        assertEquals(listOf(item), RuleSetFiles.promote(listOf(item)))
        holds("apart", null)
        assertEquals(apart, RuleSetFiles.kinds(item))
        assertEquals(emptyList<String>(), RuleSetFiles.waitingForRestart(listOf(item)))

        // unfit to unfit, unfit to fit, fit to fit: in place
        RuleSetFiles.dnsInConfig = setOf(item)
        download("ip only", ipOnly)
        holds("ip only", null)
        download("fit", fit)
        holds("fit", null)
        download("fit too", fit)
        holds("fit too", null)
        // a newer download a DNS rule takes replaces the file and drops the pending version, its kinds too
        download("apart", apart)
        holds("fit too", "apart")
        download("fit", fit)
        holds("fit", null)
        org.junit.Assert.assertFalse(java.io.File(pending.path + ".kinds").exists())
        assertEquals(fit, RuleSetFiles.kinds(item))
        // gone with its file
        download("apart", apart)
        RuleSetFiles.removeUnused(emptyList())
        org.junit.Assert.assertFalse(file.exists() || pending.exists() || java.io.File(pending.path + ".kinds").exists())
        RuleSetFiles.dnsInConfig = null
    }

    /**
     * A `rule-set:` list is stored as an `srs:` one, and its newer version a DNS rule can not take waits alike while
     * the running config has it in a DNS rule (dnsInConfig has the stored sets of both kinds). An `srs:` item and a
     * `rule-set:` one of the same URL share their file: the one in a DNS rule holds the pending version back for the
     * other too, which would otherwise put it in place under that DNS rule. A round counts the pending version as the
     * newest fetch ([RuleSetFiles.fresh]).
     */
    @Test
    fun remoteListInADnsRuleWaitsToo() {
        val remote = "rule-set:https://example.com/remote-pending.srs"
        val same = "srs:https://example.com/remote-pending.srs"
        val file = RuleSetFiles.file(remote)
        assertEquals(file, RuleSetFiles.file(same))
        val pending = java.io.File(file.path + ".pending")
        val fit = RuleSetFiles.HAS_DOMAIN or RuleSetFiles.DNS_CHECKED
        val apart = RuleSetFiles.HAS_DOMAIN or RuleSetFiles.HAS_IP or RuleSetFiles.NOT_FOR_DNS or RuleSetFiles.DNS_CHECKED
        fun keep(item: String, body: String, kinds: Int) {
            dir.mkdirs()
            val tmp = java.io.File(dir, "${file.name}.${java.util.UUID.randomUUID()}.tmp")
            tmp.writeText("SRS\u0001$body")
            RuleSetFiles.keep(item, tmp, kinds)
        }
        fun holds(live: String, waiting: String?) {
            assertEquals("SRS\u0001$live", file.readText())
            if (waiting == null) {
                org.junit.Assert.assertFalse(pending.exists() || RuleSetFiles.hasPending(remote))
            } else {
                assertEquals("SRS\u0001$waiting", pending.readText())
                assertTrue(RuleSetFiles.hasPending(remote) && RuleSetFiles.hasPending(same))
            }
        }

        keep(remote, "fit", fit)
        assertEquals(listOf(remote), DNSRule_DefaultOptions().apply { makeSingBoxRule(listOf(remote)) }.rule_set)
        // the running config has the remote list in a DNS rule: an update it can not take waits, a round leaves it
        RuleSetFiles.dnsInConfig = setOf(remote)
        keep(remote, "apart", apart)
        holds("fit", "apart")
        assertEquals(emptyList<String>(), RuleSetFiles.promote(listOf(remote, same)))
        assertEquals(listOf(remote, same), RuleSetFiles.waitingForRestart(listOf(remote, same)))
        holds("fit", "apart")
        // the other kind's item of the URL in the DNS rule, the same file: it holds the rule-set: item's back
        RuleSetFiles.dnsInConfig = setOf(same)
        assertEquals(emptyList<String>(), RuleSetFiles.promote(listOf(remote)))
        assertEquals(listOf(remote), RuleSetFiles.waitingForRestart(listOf(remote)))
        holds("fit", "apart")
        // a round's update: the pending version is the newest fetch, nothing is fetched within the interval
        val now = System.currentTimeMillis()
        file.setLastModified(now - 7_200_000L)
        java.io.File(file.path + ".kinds").setLastModified(now - 7_200_000L)
        var fetched = 0
        kotlinx.coroutines.runBlocking {
            RuleSetFiles.update(listOf(remote, same), 3_600_000L, { Any() }) { _, _, _ -> fetched++ }
        }
        assertEquals(0, fetched)
        // the config of a restart has neither in a DNS rule: in place, once
        RuleSetFiles.dnsInConfig = emptySet()
        assertEquals(listOf(remote), RuleSetFiles.promote(listOf(remote, same)))
        holds("apart", null)
        assertEquals(apart, RuleSetFiles.kinds(same))
        RuleSetFiles.dnsInConfig = null
    }

    @Test
    fun missingRuleSetsLeftOut() {
        RuleSetFiles.file(domains).apply { parentFile?.mkdirs(); writeBytes("SRS\u0001data".toByteArray()) }
        RuleSetFiles.file(ips).delete()
        val (kept, missing) = RuleSetFiles.withoutMissing(listOf(domains, ips, "domain:ru"))
        assertEquals(listOf(domains, "domain:ru"), kept)
        assertEquals(listOf(ips), missing)
        assertEquals(listOf("domain:ru") to emptyList<String>(), RuleSetFiles.withoutMissing(listOf("domain:ru")))
        // only https: a list over http is never fetched, and a file under its name never taken
        val plain = "srs:http://example.com/geosite-x.srs"
        RuleSetFiles.file(plain).writeBytes("SRS\u0001data".toByteArray())
        org.junit.Assert.assertFalse(RuleSetFiles.fetchable(plain) || RuleSetFiles.available(plain))
        // a rule left without any address is left out whole; one with another address keeps it
        val left = Rule_DefaultOptions().apply { makeSingBoxRule(RuleSetFiles.withoutMissing(listOf(ips)).first, true) }
        org.junit.Assert.assertFalse(left.hasAddress())
        val kept2 = Rule_DefaultOptions().apply { makeSingBoxRule(kept, false) }
        assertTrue(kept2.hasAddress())
    }

    @Test
    fun russianDirectWaitsForTheBlockedLists() {
        val (blocked, direct) = RoutePresets.russia("blocked", "direct")
        assertTrue(RoutePresets.isRussiaBlocked(blocked) && !RoutePresets.isRussiaBlocked(direct))
        assertTrue(RoutePresets.isRussiaDirect(direct) && !RoutePresets.isRussiaDirect(blocked))
        val lists = listOf(RoutePresets.RU_BLOCKED_DOMAINS, RoutePresets.RU_BLOCKED_IPS)
        lists.forEach { RuleSetFiles.file(it).delete() }
        // the blocked rule on, its lists not here: the direct one waits (alone it would send blocked .ru sites directly)
        assertTrue(RoutePresets.russiaDirectWaits(listOf(blocked, direct)))
        RuleSetFiles.file(lists[0]).apply { parentFile?.mkdirs(); writeBytes("SRS\u0001data".toByteArray()) }
        assertTrue(RoutePresets.russiaDirectWaits(listOf(blocked, direct)))
        RuleSetFiles.file(lists[1]).writeBytes("SRS\u0001data".toByteArray())
        org.junit.Assert.assertFalse(RoutePresets.russiaDirectWaits(listOf(blocked, direct)))
        // a remote list the user added to the blocked rule is in its config all the same (the core's own download
        // till the app's is here): the direct one does not wait for it
        val remote = "rule-set:https://example.com/geosite-more-blocked.srs"
        RuleSetFiles.file(remote).delete()
        org.junit.Assert.assertFalse(
            RoutePresets.russiaDirectWaits(listOf(blocked.copy(domains = blocked.domains + "\n" + remote), direct))
        )
        // the blocked rule turned off (not among the enabled): the user's choice, the direct one goes
        lists.forEach { RuleSetFiles.file(it).delete() }
        org.junit.Assert.assertFalse(RoutePresets.russiaDirectWaits(listOf(direct)))
    }

    @Test
    fun downloadsOnlyThroughTheRunningCore() {
        // each list through the core running as it starts (the service connected), asked anew for each: one that
        // stops under the update takes no more, and the rest wait for the service's next round
        val items = listOf(
            "srs:https://lists.example.com/a.srs", "rule-set:https://lists.example.com/b.srs",
            "srs:https://lists.example.com/c.srs",
        )
        items.forEach { RuleSetFiles.file(it).delete() }
        val core = Any()
        var running = true
        val through = mutableListOf<Pair<String, Any>>()
        val got = kotlinx.coroutines.runBlocking {
            RuleSetFiles.update(items, 0, { core.takeIf { running } }) { item, file, by ->
                through += item to by
                file.parentFile?.mkdirs()
                file.writeBytes("SRS\u0001data".toByteArray())
                if (through.size == 2) running = false
            }
        }
        assertEquals(2, got)
        assertEquals(listOf(items[0] to core, items[1] to core), through)
        assertTrue(RuleSetFiles.available(items[0]) && RuleSetFiles.available(items[1]))
        org.junit.Assert.assertFalse(RuleSetFiles.available(items[2]))
        // fresh ones are not fetched again; a failed one is not counted
        through.clear()
        running = true
        val again = kotlinx.coroutines.runBlocking {
            RuleSetFiles.update(items, 3_600_000L, { core }) { item, _, _ ->
                through += item to core
                error("no answer")
            }
        }
        assertEquals(0, again)
        assertEquals(listOf(items[2] to core), through)
    }

    @Test
    fun noDownloadWithoutTheService() {
        // the preset applied from the UI with the service off or connecting, a round as it stops: nothing fetched,
        // nothing asked of the address (it would be the device's own); the lists wait for the service's round
        val items = listOf("srs:https://lists.example.com/a.srs", "rule-set:https://lists.example.com/b.srs")
        items.forEach { RuleSetFiles.file(it).delete() }
        var asked = 0
        val got = kotlinx.coroutines.runBlocking {
            RuleSetFiles.update<Any>(items, 0, { asked++; null }) { _, _, _ -> error("fetched without a core") }
        }
        assertEquals(0, got)
        assertEquals(1, asked)
        items.forEach { org.junit.Assert.assertFalse(RuleSetFiles.available(it)) }
    }

    @Test
    fun russianPreset() {
        val (blocked, direct) = RoutePresets.russia("blocked", "direct")
        assertEquals(0L, blocked.outbound)
        assertEquals(-1L, direct.outbound)
        assertTrue(blocked.enabled && direct.enabled)
        assertEquals(RoutePresets.RU_BLOCKED_DOMAINS, blocked.domains)
        assertEquals(RoutePresets.RU_BLOCKED_IPS, blocked.ip)
        assertEquals(listOf(RoutePresets.RU_INSIDE_DOMAINS, "domain:ru", "domain:su", "domain:xn--p1ai"), direct.domains.split("\n"))
        assertEquals(RoutePresets.RU_IPS, direct.ip)
        assertTrue(RoutePresets.isRussia(blocked) && RoutePresets.isRussia(direct))
        org.junit.Assert.assertFalse(RoutePresets.isRussia(io.niko.database.RuleEntity(domains = "geosite:ru")))
        // a rule of the user's naming one of the lists is not the preset's: it is not replaced, nor held back
        val own = io.niko.database.RuleEntity(ip = RoutePresets.RU_IPS, outbound = -2)
        org.junit.Assert.assertFalse(RoutePresets.isRussia(own) || RoutePresets.isRussiaDirect(own))
        val ads = io.niko.database.RuleEntity(
            domains = "srs:https://raw.githubusercontent.com/runetfreedom/russia-v2ray-rules-dat/release/sing-box/rule-set-geosite/geosite-category-ads-all.srs",
            outbound = -2,
        )
        org.junit.Assert.assertFalse(RoutePresets.isRussia(ads))
        // the preset's direct rule sent elsewhere by the user is replaced on adding again, but not held back
        val moved = direct.copy(outbound = 5)
        assertTrue(RoutePresets.isRussia(moved))
        org.junit.Assert.assertFalse(RoutePresets.isRussiaDirect(moved))
        // every list is a downloaded rule-set of runetfreedom's
        for (item in RuleSetFiles.itemsOf(listOf(blocked.domains, blocked.ip, direct.domains, direct.ip))) {
            assertTrue(item, RuleSetFiles.url(item).startsWith("https://raw.githubusercontent.com/runetfreedom/russia-v2ray-rules-dat/release/sing-box/rule-set-"))
        }
    }
}

/** «Нет» on the preset removes its rules as it made them, and no rule the user changed or made. */
class RussiaPresetRemovalTest {

    private val made = RoutePresets.russia("Заблокированное", "Российские сервисы")

    @Test
    fun theRulesAsMadeAreThePresetsEvenRenamed() {
        for (rule in made) {
            assertTrue(RoutePresets.isRussiaAsMade(rule))
            assertTrue(RoutePresets.isRussiaAsMade(rule.copy(name = "мои банки", enabled = false, userOrder = 9)))
        }
    }

    @Test
    fun aChangedPresetRuleIsTheUsersAndStays() {
        val (blocked, direct) = made
        for (changed in listOf(
            blocked.copy(domains = blocked.domains + "\ndomain:example.com"),
            blocked.copy(outbound = 7),
            direct.copy(outbound = 0),
            direct.copy(packages = setOf("ru.sberbankmobile")),
            direct.copy(port = "443"),
            direct.copy(protocol = "tls"),
            direct.copy(config = "{}"),
            direct.copy(dpiBypass = true),
        )) {
            assertEquals(false, RoutePresets.isRussiaAsMade(changed))
        }
    }
}
