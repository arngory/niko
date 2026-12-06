package io.niko.raycontrol

import com.google.gson.JsonParser
import io.niko.fmt.DnsTunnel
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class RayDnsResolversTest {

    @Test
    fun hintsPerTunnelKind() {
        val h = RayHints.fromJson(
            JsonParser.parseString("""{"order":[7],"dns":{"dnstt":"doh","masterdns":"udp","x":1},"devices":12,"days":3}""").asJsonObject, 1
        )!!
        assertEquals(mapOf("dnstt" to "doh", "masterdns" to "udp", "x" to "1"), h.dns)
        assertEquals(h.dns, RayHints.fromJson(h.toJson(), 1)!!.dns)
        assertEquals("masterdns", RayDnsResolvers.tunnelKind("masterdnsvpn"))
        assertEquals("dnstt", RayDnsResolvers.tunnelKind("dnstt"))
    }

    @Test
    fun eachUdpResolverAlsoOnTcp() {
        val c = listOf(
            RayDnsResolvers.Candidate("192.168.1.1", "net"), RayDnsResolvers.Candidate("195.208.5.1", "udp"),
            RayDnsResolvers.Candidate("[2001:db8::53]", "net"), RayDnsResolvers.Candidate("tls://dns.example", "dot"),
        )
        assertEquals(
            listOf("192.168.1.1", "tcp://192.168.1.1", "195.208.5.1", "tcp://195.208.5.1", "[2001:db8::53]",
                "tcp://[2001:db8::53]", "tls://dns.example"),
            RayDnsResolvers.withTcp(c).map { it.resolver },
        )
        assertEquals(RayDnsResolvers.TCP, RayDnsResolvers.withTcp(c)[1].kind)
        // masterdns takes UDP only: the TCP ones are not its
        assertEquals(listOf("192.168.1.1", "195.208.5.1", "2001:db8::53"),
            RayDnsResolvers.masterdnsResolvers(RayDnsResolvers.withTcp(c), fallback = false).map { it.resolver })
    }

    @Test
    fun masterdnsTakesYandexOnlyAsTheFallback() {
        val c = listOf(
            RayDnsResolvers.Candidate("192.168.1.1", "net"), RayDnsResolvers.Candidate("tls://dns.example", "dot"),
            RayDnsResolvers.Candidate("195.208.5.1", "udp"), RayDnsResolvers.Candidate("77.88.8.8", "udp"),
            RayDnsResolvers.Candidate("62.76.76.62", "udp"), RayDnsResolvers.Candidate("77.88.8.1", "udp"),
            RayDnsResolvers.Candidate("https://common.dot.dns.yandex.net/dns-query", "doh"),
        )
        // UDP only, the network's first, Yandex's out
        assertEquals(listOf("192.168.1.1", "195.208.5.1", "62.76.76.62"),
            RayDnsResolvers.masterdnsResolvers(c, fallback = false).map { it.resolver })
        // the tunnel failed here without them: Yandex's join, last
        assertEquals(listOf("192.168.1.1", "195.208.5.1", "62.76.76.62", "77.88.8.8", "77.88.8.1"),
            RayDnsResolvers.masterdnsResolvers(c, fallback = true).map { it.resolver })
        // an IPv6 resolver of the network goes bare (MasterDnsVPN takes [..] only with a port)
        assertEquals(listOf("2001:db8::53", "195.208.5.1"), RayDnsResolvers.masterdnsResolvers(
            listOf(RayDnsResolvers.Candidate("[2001:db8::53]", "net"), RayDnsResolvers.Candidate("195.208.5.1", "udp")),
            fallback = false,
        ).map { it.resolver })
        // no others (another country, no network resolver known): Yandex's, as before
        assertEquals(listOf("77.88.8.8", "77.88.8.1"),
            RayDnsResolvers.masterdnsResolvers(listOf(RayDnsResolvers.Candidate("77.88.8.8", "udp")), fallback = false).map { it.resolver })
    }

    @Test
    fun scoreKeepsTheResolverKindItWentThrough() {
        assertEquals("doh", ChannelScore.fromJson(ChannelScore(1, tcpOk = true, dnsKind = "doh").toJson()).dnsKind)
        // and the number of the zone (dnszones-v1), none for a record before it
        assertEquals(2, ChannelScore.fromJson(ChannelScore(1, tcpOk = true, dnsZone = 2).toJson()).dnsZone)
        assertEquals(null, ChannelScore.fromJson(ChannelScore(1, tcpOk = true).toJson()).dnsZone)
        // not a DNS tunnel left to the client, and records before 1.33.0: no kind
        assertNull(ChannelScore.fromJson(ChannelScore(1, tcpOk = true).toJson()).dnsKind)
        assertNull(ChannelScore.fromJson(JsonParser.parseString("""{"at":1,"tcp_ok":true}""").asJsonObject).dnsKind)
    }

    /**
     * The review: the config replaced a resolver left to the client before it asked for the zone, so a dnstt tunnel
     * never took the spare its pick passed in. The zone is decided on the tunnel as the profile has it.
     */
    @Test
    fun theZoneOfAConfigDecidedBeforeTheResolverIsReplaced() {
        val auto = DnsTunnel(DnsTunnel.DNSTT, "auto", "t.example.com", "key", spare = "s1.example.com,s2.example.com")
        var asked = 0
        val picked = { asked++; "https://dns.example/dns-query" }
        val running = RayDnsResolvers.configTunnel(auto, "s1.example.com", picked)
        assertEquals("s1.example.com", running.zones.first())
        assertEquals("https://dns.example/dns-query", running.resolver)
        assertEquals(1, asked)
        // no pick on this network, or a pick of a zone the link no longer gives: the main one
        assertEquals("t.example.com", RayDnsResolvers.configTunnel(auto, "", picked).zones.first())
        assertEquals("t.example.com", RayDnsResolvers.configTunnel(auto, "gone.example.com", picked).zones.first())
        // a resolver set by hand: the main zone (the pick was measured through the network's candidates), its own resolver
        val byHand = auto.copy(resolver = "udp://9.9.9.9:53")
        assertFalse(RayDnsResolvers.followsPick(byHand))
        val own = RayDnsResolvers.configTunnel(byHand, "s1.example.com") { error("not asked") }
        assertEquals("t.example.com", own.zones.first())
        assertEquals("udp://9.9.9.9:53", own.resolver)
        // masterdns follows the zone its failures moved to, whatever its resolvers
        val masterdns = DnsTunnel(DnsTunnel.MASTERDNSVPN, "1.1.1.1:53", "m.example.com", "k", 3, spare = "n.example.com")
        assertTrue(RayDnsResolvers.followsPick(masterdns))
        assertEquals("n.example.com", RayDnsResolvers.configTunnel(masterdns, "n.example.com") { error("not asked") }.zones.first())
        // no spare zones: nothing to follow
        assertFalse(RayDnsResolvers.followsPick(auto.copy(spare = "")))
        assertNull(RayDnsResolvers.zoneOf(auto.copy(spare = ""), "s1.example.com"))
    }

    @Test
    fun slipstreamLeavesOutResolversWithTooLittleEdns() {
        val list = listOf(
            RayDnsResolvers.Candidate("192.168.1.1", "net"), RayDnsResolvers.Candidate("10.0.0.0/30", "udp"),
            RayDnsResolvers.Candidate("195.208.5.1", "udp"), RayDnsResolvers.Candidate("2001:db8::53", "net"),
            RayDnsResolvers.Candidate("62.76.76.62", "udp"), RayDnsResolvers.Candidate("77.88.8.8", "udp"),
            RayDnsResolvers.Candidate("77.88.8.1", "udp"),
        )
        // as before with none measured: addresses only, four at most
        assertEquals(listOf("192.168.1.1", "195.208.5.1", "2001:db8::53", "62.76.76.62"),
            RayDnsResolvers.slipResolvers(list, emptySet()))
        // the network's resolver and one public one pass too little: the next ones take their places
        assertEquals(listOf("195.208.5.1", "62.76.76.62", "77.88.8.8", "77.88.8.1"),
            RayDnsResolvers.slipResolvers(list, setOf("192.168.1.1", "2001:db8::53")))
        // all of them too small: the list stays, a tunnel through them may still carry something
        val all = list.map { it.resolver }.toSet()
        assertEquals(listOf("192.168.1.1", "195.208.5.1", "2001:db8::53", "62.76.76.62"),
            RayDnsResolvers.slipResolvers(list, all))
        assertEquals(1206, RayDnsResolvers.SLIP_MIN_EDNS)
    }

    @Test
    fun slipstreamProbesTheDnsttZoneElseItsOwn() {
        val dnstt = "dnstt" to "t.example.org"
        val slip = "slipstream" to "s.example.org"
        // the dnstt zone first, wherever it is in the node's profiles
        assertEquals("t.example.org", RayDnsResolvers.probeZoneOf(listOf(slip, dnstt)))
        // a node with slipstream alone: its zone (its front answers probes since raycontrol v0.36.1)
        assertEquals("s.example.org", RayDnsResolvers.probeZoneOf(listOf("masterdns" to "m.example.org", slip)))
        // no zone to probe
        assertEquals(null, RayDnsResolvers.probeZoneOf(listOf("masterdns" to "m.example.org", "dnstt" to null)))
        assertEquals(null, RayDnsResolvers.probeZoneOf(emptyList()))
    }

    @Test
    fun slipstreamTakesYandexOnlyInPlaceOfSmallOnes() {
        // the candidates of a phone in ru: the network's, the country's (Yandex among them), DoT and DoH
        val candidates = listOf(
            RayDnsResolvers.Candidate("192.168.1.1", "net"), RayDnsResolvers.Candidate("195.208.5.1", "udp"),
            RayDnsResolvers.Candidate("195.208.4.1", "udp"), RayDnsResolvers.Candidate("62.76.76.62", "udp"),
            RayDnsResolvers.Candidate("77.88.8.8", "udp"), RayDnsResolvers.Candidate("77.88.8.1", "udp"),
            RayDnsResolvers.Candidate("tls://common.dot.dns.yandex.net", "dot"),
        )
        val before = listOf("192.168.1.1", "195.208.5.1", "195.208.4.1", "62.76.76.62")
        val yandex = setOf("77.88.8.8", "77.88.8.1")
        // nothing measured small, no masterdns fallback: Yandex stays out, as for masterdns
        assertEquals(before, RayDnsResolvers.slipList(candidates, fallback = false, small = emptySet(), whole = yandex))
        // all but Yandex's measured small, Yandex's whole: they take the places
        val small = before.toSet()
        assertEquals(yandex.toList(), RayDnsResolvers.slipList(candidates, fallback = false, small = small, whole = yandex))
        // Yandex's did not answer the probe (neither small nor whole): the list as it was, not two dead ones
        assertEquals(before, RayDnsResolvers.slipList(candidates, fallback = false, small = small, whole = emptySet()))
        // one small: the rest, then only the Yandex measured whole
        assertEquals(listOf("195.208.5.1", "195.208.4.1", "62.76.76.62", "77.88.8.1"),
            RayDnsResolvers.slipList(candidates, fallback = false, small = setOf("192.168.1.1"), whole = setOf("77.88.8.1")))
        // Yandex's small too: the list as it was, nothing measured whole to take its place
        assertEquals(before, RayDnsResolvers.slipList(candidates, fallback = false, small = small + yandex, whole = emptySet()))
        // a phone in cn, three of its own: one small, one Yandex in its place, not both (Yandex stays the last resort)
        val cn = listOf(
            RayDnsResolvers.Candidate("119.29.29.29", "udp"), RayDnsResolvers.Candidate("223.5.5.5", "udp"),
            RayDnsResolvers.Candidate("1.2.4.8", "udp"),
        )
        assertEquals(listOf("119.29.29.29", "223.5.5.5", "77.88.8.8"),
            RayDnsResolvers.slipList(cn, fallback = false, small = setOf("1.2.4.8"), whole = yandex))
        // only a Yandex measured small, none of the list: nothing left, nothing to take its place
        assertEquals(listOf("119.29.29.29", "223.5.5.5", "1.2.4.8"),
            RayDnsResolvers.slipList(cn, fallback = false, small = setOf("77.88.8.8"), whole = setOf("77.88.8.1")))
        // masterdns's fallback: Yandex's in the list as before, measured or not
        assertEquals(listOf("192.168.1.1", "195.208.5.1", "195.208.4.1", "62.76.76.62"),
            RayDnsResolvers.slipList(candidates, fallback = true, small = emptySet(), whole = emptySet()))
    }

    // libcore's pick: "<transport>\t<resolver>" a line
    @Test
    fun theListsPickAsCandidates() {
        val text = "udp\tudp://198.51.100.1:53\ntcp\ttcp://198.51.100.1:53\ndot\ttls://dns.example.net:853\n" +
            "doh\thttps://dns.example.net/dns-query\n\nbad line\nsmtp\tx\nudp\t \nudp\tudp://198.51.100.1:53\n"
        assertEquals(
            listOf(
                RayDnsResolvers.Candidate("udp://198.51.100.1:53", "udp"), RayDnsResolvers.Candidate("tcp://198.51.100.1:53", "tcp"),
                RayDnsResolvers.Candidate("tls://dns.example.net:853", "dot"),
                RayDnsResolvers.Candidate("https://dns.example.net/dns-query", "doh"),
            ),
            RayDnsResolvers.parsePick(text),
        )
        assertTrue(RayDnsResolvers.parsePick("").isEmpty())
    }

    // the lists' dnstt resolvers have their scheme: no tcp:// is put before it, they name their tcp endpoints
    @Test
    fun aResolverWithItsSchemeGetsNoTcpTwin() {
        val c = listOf(
            RayDnsResolvers.Candidate("192.168.1.1", "net"),
            RayDnsResolvers.Candidate("udp://198.51.100.1:53", "udp"), RayDnsResolvers.Candidate("tcp://198.51.100.1:53", "tcp"),
            RayDnsResolvers.Candidate("195.208.5.1", "udp"),
        )
        assertEquals(
            listOf("192.168.1.1", "tcp://192.168.1.1", "udp://198.51.100.1:53", "tcp://198.51.100.1:53", "195.208.5.1",
                "tcp://195.208.5.1"),
            RayDnsResolvers.withTcp(c).map { it.resolver },
        )
    }

    // the lists give a port when it is not 53: the probe takes each form masterdns's and slipstream's settings do
    @Test
    fun probeUrlOfAnAddressWithAPort() {
        assertEquals("udp://77.88.8.8", RayDnsResolvers.udpUrl("77.88.8.8"))
        assertEquals("udp://77.88.8.8:5353", RayDnsResolvers.udpUrl("77.88.8.8:5353"))
        assertEquals("udp://[2a02:6b8::feed:ff]", RayDnsResolvers.udpUrl("2a02:6b8::feed:ff"))
        assertEquals("udp://[2a02:6b8::feed:ff]:5353", RayDnsResolvers.udpUrl("[2a02:6b8::feed:ff]:5353"))
    }

    // behind the network's own: a release's addresses join as the hardcoded ones did, Yandex's still the fallback only
    @Test
    fun theListsResolversFollowTheNetworksOwnForMasterdnsAndSlipstream() {
        val listed = RayDnsResolvers.parsePick("udp\t198.51.100.1\nudp\t198.51.100.2:5353\nudp\t2001:db8::53\nudp\t77.88.8.8\n")
        val candidates = listOf(RayDnsResolvers.Candidate("192.168.1.1", "net")) + listed
        assertEquals(listOf("192.168.1.1", "198.51.100.1", "198.51.100.2:5353", "2001:db8::53"),
            RayDnsResolvers.masterdnsResolvers(candidates, fallback = false).map { it.resolver })
        assertEquals(listOf("192.168.1.1", "198.51.100.1", "198.51.100.2:5353", "2001:db8::53"),
            RayDnsResolvers.slipList(candidates, fallback = false, small = emptySet(), whole = emptySet()))
        assertEquals(listOf("192.168.1.1", "198.51.100.1", "198.51.100.2:5353", "2001:db8::53", "77.88.8.8", "77.88.8.1"),
            RayDnsResolvers.masterdnsResolvers(candidates, fallback = true).map { it.resolver })
    }

    // no country known: the lists give nothing and the hardcoded map stays
    @Test
    fun noCountryNoLists() {
        assertTrue(RayDnsResolvers.knownCountry("ru"))
        for (c in listOf("", "c", "posix", "r1", "rus", " ", "RU")) assertFalse(c, RayDnsResolvers.knownCountry(c))
    }

    // the lists' country is the network's, else the SIM's: the device's locale is not where it is
    @Test
    fun theListsCountryIsTheNetworksThenTheSims() {
        assertEquals("ru", RayDnsResolvers.listCountryOf("RU", "kz"))
        assertEquals("kz", RayDnsResolvers.listCountryOf("", "KZ"))
        assertEquals("kz", RayDnsResolvers.listCountryOf(null, "kz"))
        assertEquals("", RayDnsResolvers.listCountryOf(null, null))
        assertFalse(RayDnsResolvers.knownCountry(RayDnsResolvers.listCountryOf("", "")))
    }
}
