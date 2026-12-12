package io.niko.raycontrol

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/** The lists' status as nikorules.Status marshals it, read for the screens. */
class RayRulesStatusTest {

    private val json = """
        {"active":true,"epoch":0,
         "manifest":{"version":1042,"issued":1799827200,"source":"node"},
         "freshness":{"state":"confirmed","signed":1799900000,"expires":1800864000,"reference":true},
         "check":{"last_ok":1799222400,"last_try":1799996400,"failures":2},
         "alarms":[{"code":"could-not-verify"},{"code":"node-serves-old-lists","node":"n1","detail":"1041 < 1042"}],
         "nodes":{"n1":{"preset":"ru","rules":[
           {"set":"ru.gosuslugi","action":"direct","relay":"","fallback":"","adaptive":false,"state":"waiting",
            "reason":"direct-waits","do":"","tag":"","path":"","kinds":0,"packages":null,
            "set_kind":"inside-only","set_country":"ru","set_names":["Госуслуги"]},
           {"set":"ru-inside-only","action":"relay","relay":"r1","fallback":"node","adaptive":true,"state":"ok",
            "reason":"","do":"route","tag":"x","path":"/p","kinds":3,"packages":["ru.bank"]},
           {"set":"own:office","action":"direct","state":"ok"}]}}}
    """.trimIndent()

    @Test
    fun reads() {
        val s = RulesStatus.parse(json)!!
        assertTrue(s.active)
        assertEquals(1042L, s.version)
        assertEquals(RulesStatus.SOURCE_NODE, s.source)
        assertEquals(RulesStatus.FRESH_CONFIRMED, s.freshness)
        assertEquals(1800864000L, s.expires)
        assertTrue(s.reference)
        assertEquals(2, s.failures)
        assertEquals(listOf(RulesAlarm(RulesAlarm.COULD_NOT_VERIFY, ""), RulesAlarm(RulesAlarm.NODE_SERVES_OLD_LISTS, "n1")), s.alarms)
        val rules = s.nodes.getValue("n1")
        assertEquals(
            NodeRule("ru.gosuslugi", "direct", "", "", false, "waiting", "direct-waits", "inside-only", "ru", listOf("Госуслуги")),
            rules[0],
        )
        assertEquals(NodeRule("ru-inside-only", "relay", "r1", "node", true, "ok", ""), rules[1])
        assertTrue(rules[2].own)
    }

    /** No status (the store did not open), or one that does not read: none, not a screen of zeros. */
    @Test
    fun none() {
        assertNull(RulesStatus.parse(null))
        assertNull(RulesStatus.parse("{"))
        assertNull(RulesStatus.parse("[]"))
    }

    /** rules-v1 off: no nodes, the screens show no section. */
    @Test
    fun inert() {
        val s = RulesStatus.parse("""{"active":false,"manifest":{"version":0},"freshness":{},"check":{},"alarms":[],"nodes":{}}""")!!
        assertEquals(0L, s.version)
        assertTrue(s.nodes.isEmpty())
    }
}
