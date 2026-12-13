package io.niko.raycontrol

import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File

/**
 * app-attest-client.md §9: the app's own sources ask the Keystore for an attestation of the node's challenge alone.
 * The phone's identifiers (IMEI, serial, MEID, the device's properties: tags 710–717 and 723) go to no node: the
 * calls that would put them in the chain are nowhere in app/src/main/java, and the challenge's is there.
 */
class RayAttestSourceScanTest {

    private val sources: File = generateSequence(File("").absoluteFile) { it.parentFile }
        .map { File(it, "app/src/main/java") }.firstOrNull { it.isDirectory }
        ?: File("src/main/java").absoluteFile.takeIf { it.isDirectory }
        ?: error("no app/src/main/java above ${File("").absolutePath}")

    private fun containing(word: String) = sources.walkTopDown()
        .filter { it.isFile && (it.extension == "kt" || it.extension == "java") }
        .filter { it.readText().contains(word) }
        .map { it.relativeTo(sources).path }.toList()

    @Test
    fun noIdentifiersInTheAttestation() {
        for (word in listOf("setDevicePropertiesAttestationIncluded", "setAttestationId")) {
            val found = containing(word)
            assertTrue("$word in $found", found.isEmpty())
        }
        val challenge = containing("setAttestationChallenge")
        assertTrue("no setAttestationChallenge", challenge.isNotEmpty())
    }
}
