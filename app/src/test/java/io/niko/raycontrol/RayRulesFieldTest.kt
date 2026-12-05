package io.niko.raycontrol

import com.google.gson.JsonArray
import com.google.gson.JsonObject
import com.google.gson.JsonParser
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

/**
 * rules-v1 §5 in the node record: the subscription's `rules` is kept as the node signed it and read by nobody here.
 * What it means is libcore's (nikorules); this is only that the text survives, every digit of it.
 */
class RayRulesFieldTest {

    private fun payload(members: String) = JsonParser.parseString("""{"v": 1, "profiles": []$members}""").asJsonObject

    private val node = RayNode(
        host = "203.0.113.7",
        spa = RaySpaParams(
            nodeId = "a0a1a2a3a4a5a6a7a8a9aaabacadaeaf", epochLenS = 600, slotLenS = 30,
            portKey = "11".repeat(32), portBase = 30000, portRange = 2000, lenMin = 96, lenMax = 160,
        ),
        deviceId = "d", deviceKeyWrapped = "w", services = emptyList(),
    )

    /** The node through the store's own text and back (RayNodes.save, RayNodes.parse). */
    private fun stored(node: RayNode): RayNode {
        val text = JsonArray().apply { add(node.toJson()) }.toString()
        return RayNode.fromJson(JsonParser.parseString(text).asJsonArray.single().asJsonObject)
    }

    // the value's text: the members in the node's order, the unknown ones too, only the white space gone
    @Test
    fun theTextAsTheNodeWroteIt() {
        val rules = RaySubscription.rulesOf(payload(
            """, "rules": { "zeta": "я", "v": 1, "preset" : "ru", "sets": [ {"tag": "ads", "own": false} ], "later": null }"""
        ))
        assertEquals("""{"zeta":"я","v":1,"preset":"ru","sets":[{"tag":"ads","own":false}],"later":null}""", rules)
        assertEquals(rules, RaySubscription.parse(payload(""", "rules": $rules"""), emptyMap(), 0).rules)
    }

    // a manifest's version may be 2^53, and one past it is another number: a Double holds neither apart
    @Test
    fun noNumberPassesThroughADouble() {
        for (number in listOf("9007199254740992", "9007199254740993", "18446744073709551616", "-0", "1.50", "1E+2")) {
            val text = """{"v":1,"manifest":{"version":$number}}"""
            val rules = RaySubscription.rulesOf(payload(""", "rules": $text"""))
            assertEquals(text, rules)
            // and through the store, twice
            val kept = stored(node.copy(rules = rules))
            assertEquals(text, kept.rules)
            assertEquals(text, stored(kept).rules)
        }
    }

    // none: no member, a null. Anything else is kept, an unknown version and what is not an object among it: the
    // reader's to refuse
    @Test
    fun noneAndWhatIsNotRead() {
        assertNull(RaySubscription.rulesOf(payload("")))
        assertNull(RaySubscription.rulesOf(payload(""", "rules": null""")))
        assertNull(RaySubscription.parse(payload(""), emptyMap(), 0).rules)
        assertEquals("""{"v":2,"preset":"ru"}""", RaySubscription.rulesOf(payload(""", "rules": {"v": 2, "preset": "ru"}""")))
        assertEquals("""{"v":1,"preset":"ru"}""", RaySubscription.rulesOf(payload(""", "rules": {"v": 1, "preset": "ru"}""")))
        assertEquals("[1,2]", RaySubscription.rulesOf(payload(""", "rules": [1, 2]""")))
        assertEquals("{}", RaySubscription.rulesOf(payload(""", "rules": {}""")))
        // the member's name in these letters; of two, the later one (libcore reads the same)
        assertNull(RaySubscription.rulesOf(payload(""", "Rules": {"v": 1}""")))
        assertEquals("""{"v":3}""", RaySubscription.rulesOf(payload(""", "rules": {"v": 1}, "rules": {"v": 3}""")))
    }

    // the record holds the text whole, every node in one row of the settings: a text over the bound is not kept
    @Test
    fun aTextOverTheBoundIsNotKept() {
        fun field(length: Int) = """{"v":1,"x":"${"a".repeat(length - """{"v":1,"x":""}""".length)}"}"""
        val most = field(RaySubscription.MAX_RULES)
        assertEquals(RaySubscription.MAX_RULES, most.length)
        assertEquals(most, RaySubscription.rulesOf(payload(""", "rules": $most""")))
        assertNull(RaySubscription.rulesOf(payload(""", "rules": ${field(RaySubscription.MAX_RULES + 1)}""")))
        // bytes, not characters
        val cyrillic = """{"v":1,"x":"${"я".repeat(RaySubscription.MAX_RULES / 2)}"}"""
        assertNull(RaySubscription.rulesOf(payload(""", "rules": $cyrillic""")))
    }

    // the record: the text back as it was, whatever is in it; gone with a subscription that has none; none in a
    // record written before the field, or where the member is not a text
    @Test
    fun theRecordKeepsTheText() {
        val text = """{"v":1,"note":"a \"quoted\" <b>&</b> \\   я","sets":[]}"""
        val kept = stored(node.copy(rules = text))
        assertEquals(text, kept.rules)
        assertEquals(kept, stored(kept))
        assertNull(stored(kept.copy(rules = null)).rules)
        assertNull(stored(node).rules)
        assertEquals(false, node.toJson().has("rules"))
        fun withMember(value: String) = RayNode.fromJson(node.toJson().apply { add("rules", JsonParser.parseString(value)) })
        assertNull(withMember("""{"v":1}""").rules)
        assertNull(withMember("7").rules)
        assertNull(withMember("\"\"").rules)
        assertEquals("""{"v":1}""", withMember(JsonObject().apply { addProperty("x", """{"v":1}""") }.get("x").toString()).rules)
    }
}
