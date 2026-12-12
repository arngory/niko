package io.niko.ui.profile

import io.niko.fmt.hysteria.HysteriaBean
import io.niko.fmt.ssh.SSHBean
import io.niko.fmt.trojan.TrojanBean
import io.niko.fmt.tuic.TuicBean
import io.niko.fmt.v2ray.VMessBean
import io.niko.fmt.wireguard.WireGuardBean
import io.niko.ktx.applyDefaultValues
import io.niko.proxy.config.ConfigBean
import io.niko.fmt.AbstractBean
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/** A new profile by parameters: what it starts with, what a save waits for, what is refused as typed, what a save writes. */
class ManualFormTest {

    private fun start(bean: AbstractBean): Pair<ProfileSpec, ProfileForm> {
        val spec = ProfileSpecs.of(bean)
        return spec to Manual.start(spec, spec.load(bean.applyDefaultValues()))
    }

    private fun vless() = VMessBean().apply { alterId = -1 }
    private fun hyOf() = start(HysteriaBean()).first
    private fun hyForm() = start(HysteriaBean()).second

    @Test
    fun startsEmptyOnItsPort() {
        val (spec, f) = start(vless())
        assertEquals("", f.text("serverAddress"))
        assertEquals("443", f.text("serverPort"))
        // VLESS starts on REALITY: TLS with REALITY's key to type
        assertEquals(Manual.REALITY, f.text(Manual.SECURITY))
        assertEquals("tls", f.text("security"))
        assertEquals(listOf("serverAddress", "uuid", "sni", "realityPubKey"), Manual.missing(spec, f))
        // Trojan as its bean has it: TLS
        val (_, trojan) = start(TrojanBean())
        assertEquals(Manual.TLS, trojan.text(Manual.SECURITY))
        // Hysteria: its ports, not a port
        val (hy, h) = start(HysteriaBean())
        assertEquals("443", h.text("serverPorts"))
        assertEquals(listOf("serverAddress", "authPayload"), Manual.missing(hy, h))
    }

    @Test
    fun protectionAsOneChoice() {
        val (_, f) = start(vless())
        val keyed = f.withText("realityPubKey", "k").withText("realityShortId", "ab")
        val tls = Manual.changed(keyed, keyed.withText(Manual.SECURITY, Manual.TLS))
        assertEquals("tls", tls.text("security"))
        assertEquals("", tls.text("realityPubKey"))
        assertEquals("", tls.text("realityShortId"))
        val none = Manual.changed(tls, tls.withText(Manual.SECURITY, Manual.NONE))
        assertEquals("none", none.text("security"))
        // a link read: REALITY by its key
        assertEquals(Manual.REALITY, Manual.securityOf(f.withText("security", "tls").withText("realityPubKey", "k")))
        assertEquals(Manual.NONE, Manual.securityOf(f.withText("security", "none")))
    }

    @Test
    fun refusesAsTyped() {
        val (spec, f) = start(vless())
        val bad = f.withText("serverAddress", "https://ams.example/x").withText("serverPort", "70000")
            .withText("realityPubKey", "A".repeat(40)).withText("realityShortId", "abc")
        val invalid = Manual.invalid(spec, bad)
        assertEquals(setOf("serverAddress", "serverPort", "realityPubKey", "realityShortId"), invalid.keys)
        assertEquals(io.niko.R.string.manual_reality_key_short, invalid.getValue("realityPubKey").res)
        val good = f.withText("serverAddress", "ams.example").withText("uuid", "any text")
            .withText("sni", "www.example.nl").withText("realityPubKey", "A".repeat(43)).withText("realityShortId", "6ba85179")
        assertTrue(Manual.invalid(spec, good).isEmpty())
        assertTrue(Manual.missing(spec, good).isEmpty())
        // a port of none waits
        assertEquals(listOf("serverPort"), Manual.missing(spec, good.withText("serverPort", "0")))
    }

    @Test
    fun typesOwnChecks() {
        val (wg, w) = start(WireGuardBean())
        assertEquals(setOf("privateKey", "peerPublicKey"), Manual.invalid(wg, w.withText("privateKey", "short").withText("peerPublicKey", "A".repeat(44))).keys)
        assertTrue(Manual.invalid(wg, w.withText("privateKey", "A".repeat(43) + "=")).isEmpty())
        // TUIC takes a UUID alone; VLESS any text
        val (tuic, t) = start(TuicBean())
        assertEquals(setOf("uuid"), Manual.invalid(tuic, t.withText("uuid", "not one")).keys)
        // the forms the core reads: hyphens or none, braces, urn:uuid:
        for (u in listOf("7f3c0b524d1e4c8a9b6f2a7dc4e1e21a", "{7f3c0b52-4d1e-4c8a-9b6f-2a7dc4e1e21a}", "urn:uuid:7f3c0b52-4d1e-4c8a-9b6f-2a7dc4e1e21a")) {
            assertTrue(u, Manual.invalid(tuic, t.withText("uuid", u)).isEmpty())
        }
        assertTrue(Manual.invalid(hyOf(), hyForm().withText("serverPorts", "443,5000:6000")).isEmpty())
        val (hy, h) = start(HysteriaBean())
        assertTrue(Manual.invalid(hy, h.withText("serverPorts", "443,5000-6000")).isEmpty())
        assertEquals(setOf("serverPorts"), Manual.invalid(hy, h.withText("serverPorts", "6000-5000")).keys)
        // SSH: the password or the key of the kind chosen
        val (ssh, s) = start(SSHBean())
        assertTrue("password" in Manual.missing(ssh, s.withText("authType", "1")))
        assertTrue("privateKey" in Manual.missing(ssh, s.withText("authType", "2")))
    }

    @Test
    fun spacesAroundATokenGo() {
        val (_, f) = start(vless())
        val typed = Manual.changed(f, f.withText("realityPubKey", " ${"A".repeat(43)} ").withText("serverAddress", "ams.example "))
        assertEquals("A".repeat(43), typed.text("realityPubKey"))
        assertEquals("ams.example", typed.text("serverAddress"))
        // SSH's PEM key is lines: a line typed stays
        val (ssh, s) = start(SSHBean())
        val pem = "-----BEGIN OPENSSH PRIVATE KEY-----\n"
        assertEquals(pem, Manual.changed(s, s.withText("privateKey", pem), ssh).text("privateKey"))
        // WireGuard's private key is one token
        val (wg, w) = start(WireGuardBean())
        assertEquals("A".repeat(43) + "=", Manual.changed(w, w.withText("privateKey", "A".repeat(43) + "=\n"), wg).text("privateKey"))
    }

    @Test
    fun offeredWhereShown() {
        val (spec, f) = start(vless())
        val entries = Manual.entries(spec, f)
        val plain = Manual.changed(f, f.withText(Manual.SECURITY, Manual.NONE))
        // without TLS: no fingerprint, no ALPN, no ECH to add
        assertFalse(entries.first { it.id == "item:utlsFingerprint" }.visible(plain))
        assertTrue(entries.first { it.id == "item:utlsFingerprint" }.visible(f))
        assertFalse(entries.filter { it.group == Manual.Group.MASK && it.id.startsWith("section:") }.any { it.visible(plain) })
        // «Цепочка»: the profile picked, as the form's one link
        val via = entries.first { it.id == Manual.VIA }
        assertEquals(Manual.Group.CONNECTION, via.group)
        assertTrue(via.set(f.copy(chain = listOf(7L))))
        assertTrue(via.reset(f.copy(chain = listOf(7L))).chain.isEmpty())
        // the tunnel by its domain, the engine shown first unwritten
        val tunnel = entries.first { it.id == "tweak:tunnel" }
        assertTrue(tunnel.set(f.copy(tweaks = f.tweaks.copy(dnsDomain = "t.example"))))
    }

    @Test
    fun parametersAddedAndReset() {
        val (spec, f) = start(vless())
        val entries = Manual.entries(spec, f)
        // the required ones are not offered again
        assertFalse(entries.any { it.items.any { item -> item.key in setOf("uuid", "sni", "realityPubKey", "security") } })
        val transport = entries.first { it.id == "section:type" }
        assertEquals(Manual.Group.CONNECTION, transport.group)
        assertEquals(Manual.Group.MASK, entries.first { it.id == "item:utlsFingerprint" }.group)
        val xhttp = f.withText("type", "xhttp").withText("path", "/x7")
        assertTrue(transport.set(xhttp))
        assertFalse(transport.set(transport.reset(xhttp)))
        val fragment = entries.first { it.id == "tweak:fragment" }
        val on = xhttp.copy(tweaks = xhttp.tweaks.copy(tlsFragment = 1))
        assertTrue(fragment.set(on))
        assertEquals(0, fragment.reset(on).tweaks.tlsFragment)
    }

    @Test
    fun savesWhatIsTyped() {
        val (spec, f) = start(vless())
        val typed = f.withText("serverAddress", "ams.example").withText("uuid", "7f3c0b52-4d1e-4c8a-9b6f-2a7dc4e1e21a")
            .withText("sni", "www.example.nl").withText("realityPubKey", "A".repeat(43))
        val bean = spec.create().applyDefaultValues().also { spec.save(typed, it, f) } as VMessBean
        assertTrue(bean.isVLESS)
        assertEquals("ams.example", bean.serverAddress)
        assertEquals(443, bean.serverPort)
        assertEquals("tls", bean.security)
        assertEquals("A".repeat(43), bean.realityPubKey)
        // a JSON config has its editor only
        assertFalse(Manual.applies(ProfileSpecs.of(ConfigBean())))
    }
}
