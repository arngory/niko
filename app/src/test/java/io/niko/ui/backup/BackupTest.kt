package io.niko.ui.backup

import io.niko.Key
import io.niko.database.INSTALL_OWN_KEYS
import io.niko.database.preference.KeyValuePair
import io.niko.database.restoredSettings
import io.niko.fmt.socks.SOCKSBean
import io.niko.proxy.config.ConfigBean
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/** Which files a restore reads, and which parts it offers: version 1 only, the parts the file holds. */
class BackupTest {

    @Test
    fun aVersionOneFileOffersTheParts() {
        val (_, parts) = Backup.parts("""{"version":1,"profiles":[],"groups":[],"settings":[]}""")!!
        assertEquals(setOf(BackupPart.PROFILES, BackupPart.SETTINGS), parts)
        assertEquals(BackupPart.entries.toSet(), Backup.parts("""{"version":1,"profiles":[],"groups":[],"rules":[],"settings":[]}""")!!.second)
        // a file without parts: read, nothing to restore (the screen says it is no backup)
        assertEquals(emptySet<BackupPart>(), Backup.parts("""{"version":1}""")!!.second)
    }

    @Test
    fun anotherVersionOrNoJsonIsRefused() {
        assertNull(Backup.parts("""{"version":2,"profiles":[]}"""))
        assertNull(Backup.parts("""{"profiles":[]}"""))
        assertNull(Backup.parts("not json"))
        assertNull(Backup.parts(""))
    }

    @Test
    fun theKeysAreTheOldScreens() {
        assertEquals(listOf("profiles", "rules", "settings"), BackupPart.entries.map(Backup::key))
    }

    private fun pair(key: String, value: String) = KeyValuePair(key).put(value)

    /**
     * What is the installation's own is not a backup's to give: the plugins its user confirmed and its secrets stay as
     * the device has them, whatever the file carries (an older backup, or one made by hand, carries them).
     */
    @Test
    fun aRestoreKeepsWhatIsTheInstallationsOwn() {
        assertTrue(Key.PLUGIN_TRUST in INSTALL_OWN_KEYS)
        val backup = listOf(
            pair(Key.PLUGIN_TRUST, """{"org.example.plugin":"AA:BB"}"""),
            pair("localProxyPassword", "theirs"),
            pair(Key.REMOTE_DNS, "https://dns.example/dns-query"),
            pair(Key.GLOBAL_CUSTOM_CONFIG, """{"inbounds":[]}"""),
        )
        val own = listOf(pair(Key.PLUGIN_TRUST, """{"io.niko.plugin.naive":"CC:DD"}"""), pair("localProxyPassword", "mine"))
        val restored = restoredSettings(backup, own).associate { it.key to it.string }
        assertEquals(
            mapOf(
                Key.REMOTE_DNS to "https://dns.example/dns-query",
                Key.GLOBAL_CUSTOM_CONFIG to """{"inbounds":[]}""",
                Key.PLUGIN_TRUST to """{"io.niko.plugin.naive":"CC:DD"}""",
                "localProxyPassword" to "mine",
            ),
            restored,
        )
        // a device that confirmed no plugin confirms none after the restore
        assertFalse(restoredSettings(backup, emptyList()).any { it.key == Key.PLUGIN_TRUST })
        // a reset: nothing but the installation's own
        assertEquals(listOf(Key.PLUGIN_TRUST, "localProxyPassword"), restoredSettings(emptyList(), own).map { it.key })
    }

    /** What a restore asks about first: the profiles that rewrite the whole config, the settings' own JSON for it. */
    @Test
    fun aRestoreAsksAboutWhatRewritesTheConfig() {
        val plain = SOCKSBean().apply { initializeDefaultValues(); name = "plain" }
        val custom = SOCKSBean().apply { initializeDefaultValues(); name = "custom"; customConfigJson = """{"inbounds":[]}""" }
        val full = ConfigBean().apply { initializeDefaultValues(); name = "full"; type = 0; config = """{"route":{}}""" }
        val settings = listOf(pair(Key.REMOTE_DNS, "tls://dns.example"), pair(Key.GLOBAL_CUSTOM_CONFIG, """{"experimental":{}}"""))

        val review = Backup.review(listOf(plain, custom, full), settings)
        assertEquals(listOf("custom", "full"), review.profiles.map { it.name })
        assertEquals("""{"experimental":{}}""", review.customConfig)

        // nothing to ask about: no such profile, no JSON (or a blank one)
        val none = Backup.review(listOf(plain), listOf(pair(Key.REMOTE_DNS, "tls://dns.example"), pair(Key.GLOBAL_CUSTOM_CONFIG, " ")))
        assertTrue(none.profiles.isEmpty())
        assertEquals("", none.customConfig)
        assertEquals("", Backup.review(emptyList(), emptyList()).customConfig)
    }
}
