package io.niko.ui.admin

import com.google.gson.JsonObject
import io.niko.R
import io.niko.raycontrol.RayNode

// ---- app attest on the node (GetAttest, SetAttest, ListAttestedDevices: app-attest-v1 §11, raycontrol v0.37.5)

/** The modes in the page's order. */
internal val ATTEST_MODES = listOf("off", "consider", "strict")

/** How far a phone's security updates may lag, months (the node's bounds). */
internal val PATCH_AGES = 1..36

/** What SetAttest refuses with words of the node's own, told as they are. */
internal val ATTEST_REFUSALS = setOf("invalid_argument", "failed_precondition", "not_found")

private const val ATTEST_TEXT = 300

/** The page of GetAttest's answer. */
internal fun attestData(answer: JsonObject, t: AdminTexts, date: (Long) -> String) = AttestData(
    mode = answer.s("mode").ifEmpty { "off" },
    deny = answer.b("unattestedDeny"),
    rkpOnly = answer.b("rkpOnly"),
    patchAge = answer.l("patchAge").toInt(),
    facts = attestFacts(answer, t, date),
    notEnforced = nodeLines(answer, "notEnforced"),
    tags = answer.strs("allow"),
    trusted = answer.strs("exempt"),
    bootKeys = answer.arr("bootKeys").map { BootKey(it.s("sha256"), RayNode.nodeNote(it.s("name")).orEmpty()) },
)

/** The proven devices by verdict and the age of Google's revocation list, a line each. */
private fun attestFacts(answer: JsonObject, t: AdminTexts, date: (Long) -> String): String {
    val devices = answer.arr("devices").filter { it.l("count") > 0 }
        .joinToString(", ") { "${proofLevel(it)}: ${it.l("count")}" }
    val lines = mutableListOf(if (devices.isEmpty()) t(R.string.ad_attest_devices_none) else t(R.string.ad_attest_devices, devices))
    lines += if (answer.b("haveList")) t(R.string.ad_attest_list, date(answer.l("listFetched"))) else t(R.string.ad_attest_list_none)
    RayNode.nodeNote(answer.s("error"), ATTEST_TEXT)?.takeIf { it.isNotEmpty() }?.let { lines += "⚠ \u2068$it\u2069" }
    return lines.joinToString("\n")
}

private fun proofLevel(proof: JsonObject): String {
    val level = when (val l = proof.s("level")) {
        "strongbox" -> "StrongBox"
        "tee" -> "TEE"
        else -> RayNode.nodeNote(l).orEmpty()
    }
    return if (proof.b("rkp")) "$level + RKP" else level
}

/** What a device's proof says in its row ([proof] of ListAttestedDevices): the level and until when it holds. */
internal fun proofText(proof: JsonObject, t: AdminTexts, date: (Long) -> String) =
    t(R.string.node_attest_proven, proofLevel(proof), date(proof.l("until")))

/** The mode in a word, for the row that leads to the page; one this build does not know as the node names it. */
internal fun attestMode(mode: String, t: AdminTexts): String = when (mode) {
    "off", "" -> t(R.string.ad_off)
    "consider" -> t(R.string.ad_attest_consider_short)
    "strict" -> t(R.string.ad_attest_strict_short)
    else -> RayNode.nodeNote(mode, 32).orEmpty()
}

/** Turned to [mode], the node lets fewer of naive's streams through than now: said before it is. */
internal fun modeCuts(now: AttestData, mode: String) = mode == "strict" || (mode == "consider" && now.mode == "off" && now.deny)

/** Unproven clients are refused as the node is set now: strict, or the switch while the mode is on. */
internal fun refusesUnproven(data: AttestData) = data.mode == "strict" || (data.mode != "off" && data.deny)

/**
 * A tag as the node takes one: a rule set's of the lists, small letters, digits and hyphens with dots inside, or a set's
 * of the node's own, own: and its name. The node checks it whole.
 */
internal fun attestTag(text: String): String? =
    text.trim().takeIf { it.length <= 128 && Regex("[a-z0-9-]+(\\.[a-z0-9-]+)*|own:[a-z0-9-]+").matches(it) }

/** The node's text in one line, cleaned: a tag, a user's name, its words of a refusal. */
internal fun nodeText(text: String): String = RayNode.nodeNote(text, ATTEST_TEXT).orEmpty()

/** A verified-boot key's SHA-256 as typed or pasted, spaces and colons in it: 64 hex digits, else null. */
internal fun bootKey(text: String): String? =
    text.filterNot { it.isWhitespace() || it == ':' }.lowercase().takeIf { Regex("[0-9a-f]{64}").matches(it) }
