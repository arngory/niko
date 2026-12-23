package io.niko.utils

import io.niko.R
import io.niko.raycontrol.RaySubscription
import org.json.JSONArray
import org.json.JSONObject
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.fail
import org.junit.Test
import java.io.File
import java.nio.file.Files

class UpdatesTest {

    private val arm64 = "a".repeat(64)
    private val x86 = "B".repeat(64)
    private val sumsText = """
        $arm64  Niko-1.36.0-arm64-v8a.apk
        ${"c".repeat(64)}  Niko-1.36.0-armeabi-v7a.apk
        $x86 *Niko-1.36.0-x86_64.apk
        ${"d".repeat(64)}  ../Niko-1.36.0-x86.apk
        not a line
        ${"e".repeat(63)}  Niko-short.apk
    """.trimIndent().replace("\n", "\r\n")

    @Test
    fun sumsAsSha256sumWritesThem() {
        val sums = Updates.sums(sumsText)
        assertEquals(
            mapOf(
                "Niko-1.36.0-arm64-v8a.apk" to arm64,
                "Niko-1.36.0-armeabi-v7a.apk" to "c".repeat(64),
                // the binary marker, the hash in lower case
                "Niko-1.36.0-x86_64.apk" to "b".repeat(64),
            ),
            sums,
        )
    }

    @Test
    fun theApkOfTheFirstAbiListed() {
        val sums = Updates.sums(sumsText)
        assertEquals("Niko-1.36.0-arm64-v8a.apk" to arm64, Updates.apkFor(sums, listOf("arm64-v8a", "armeabi-v7a")))
        assertEquals("Niko-1.36.0-armeabi-v7a.apk", Updates.apkFor(sums, listOf("armeabi-v7a", "arm64-v8a"))?.first)
        assertEquals("Niko-1.36.0-x86_64.apk", Updates.apkFor(sums, listOf("mips", "x86_64"))?.first)
        assertNull(Updates.apkFor(sums, listOf("x86", "riscv64")))
        // another app's APK in the list is not ours
        assertNull(Updates.apkFor(mapOf("Other-1.0-arm64-v8a.apk" to arm64), listOf("arm64-v8a")))
    }

    @Test
    fun assetsOfThisAppsReleasesOnly() {
        fun asset(name: String, url: String) = JSONObject().put("name", name).put("browser_download_url", url)
        val release = JSONObject().put(
            "assets", JSONArray()
                .put(asset("SHA256SUMS", "https://github.com/arngory/niko/releases/download/v1.36.0/SHA256SUMS"))
                .put(asset("SHA256SUMS.minisig", "https://github.com/arngory/niko/releases/download/v1.36.0/SHA256SUMS.minisig"))
                .put(asset("Niko-1.36.0-arm64-v8a.apk", "https://github.com/arngory/niko/releases/download/v1.36.0/Niko-1.36.0-arm64-v8a.apk"))
                // the repository renamed: the API answers with its new name
                .put(asset("Niko-1.36.0-armeabi-v7a.apk", "https://github.com/arngory/niko-app/releases/download/v1.36.0/Niko-1.36.0-armeabi-v7a.apk"))
                // another owner, another host, a query, plain HTTP: left out
                .put(asset("Niko-1.36.0-x86.apk", "https://github.com/someone/niko/releases/download/v1.36.0/Niko-1.36.0-x86.apk"))
                .put(asset("Niko-1.36.0-x86_64.apk", "https://example.com/arngory/niko/releases/download/v1.36.0/Niko-1.36.0-x86_64.apk"))
                .put(asset("query", "https://github.com/arngory/niko/releases/download/v1.36.0/x.apk?y=1"))
                .put(asset("plain", "http://github.com/arngory/niko/releases/download/v1.36.0/plain"))
        )
        assertEquals(
            setOf("SHA256SUMS", "SHA256SUMS.minisig", "Niko-1.36.0-arm64-v8a.apk", "Niko-1.36.0-armeabi-v7a.apk"),
            Updates.assets(release).keys,
        )
        assertEquals(emptyMap<String, String>(), Updates.assets(JSONObject()))
    }

    @Test
    fun theSignatureForThisRelease() {
        val sums = sumsText.toByteArray()
        val second = byteArrayOf(1)
        val listed = Updates.checkedSums("v1.36.0", sums, "sig", second) { data, sig, mldsa ->
            assertEquals("sig", sig)
            assertEquals(sumsText, String(data))
            assertSame(second, mldsa)
            "niko v1.36.0"
        }
        assertEquals(3, listed.size)
        fun refused(reason: Int, verify: (ByteArray, String, ByteArray?) -> String, data: ByteArray = sums) {
            try {
                Updates.checkedSums("v1.36.0", data, "sig", null, verify)
                fail("taken")
            } catch (e: Updates.Refused) {
                assertEquals(e.message, reason, e.reason)
            }
        }
        // signed, but for another release: a client is not sent back to an older one under a newer tag
        refused(R.string.update_other_release, { _, _, _ -> "niko v1.35.0" })
        refused(R.string.update_other_release, { _, _, _ -> "raycontrol v1.36.0" })
        refused(R.string.update_bad_signature, { _, _, _ -> throw Exception("minisign: the signature does not hold") })
        refused(R.string.update_no_apk, { _, _, _ -> "niko v1.36.0" }, "nothing\n".toByteArray())
    }

    /** What the check of the signatures got for the ML-DSA-65 file, the node answering [answer] for it. */
    private fun fromMirror(name: String, asked: MutableList<String> = mutableListOf(), answer: (File) -> Unit): ByteArray? {
        val dir = Files.createTempDirectory("updates").toFile()
        try {
            var got: ByteArray? = null
            val listed = Updates.mirrorSums(dir, "v1.36.0.", "v1.36.0", { file, out, etag ->
                asked += file
                assertEquals("", etag)
                when (file) {
                    Updates.SUMS -> out.writeText(sumsText)
                    Updates.SIGNATURE -> out.writeText("sig")
                    else -> answer(out)
                }
            }, name) { _, sig, mldsa ->
                assertEquals("sig", sig)
                got = mldsa
                "niko v1.36.0"
            }
            assertEquals(3, listed.size)
            return got
        } finally {
            dir.deleteRecursively()
        }
    }

    @Test
    fun theSecondSignatureOfANodesMirror() {
        val name = "SHA256SUMS.0123456789abcdef.mldsa65"
        assertArrayEquals("both".toByteArray(), fromMirror(name) { it.writeText("both") })
        // an empty file is there, and is for the check to refuse
        assertArrayEquals(ByteArray(0), fromMirror(name) { it.writeText("") })
        // the node does not hold it: the release has none for this check, and the mirror is not refused
        assertNull(fromMirror(name) { throw Exception("raycontrol app: ${RaySubscription.APP_NOT_HELD}") })
        // any other failure does not leave the minisign signature alone
        val broken = Exception("read: connection reset by peer")
        try {
            fromMirror(name) { it.writeText("half"); throw broken }
            fail("taken")
        } catch (e: Exception) {
            assertSame(broken, e)
        }
        // a build with no key asks for no such file
        val asked = mutableListOf<String>()
        assertNull(fromMirror("", asked) { fail("asked") })
        assertEquals(listOf(Updates.SUMS, Updates.SIGNATURE), asked)
    }

    @Test
    fun anotherWayOnlyWhereGitHubWasNotReached() {
        // a dial, a reset, a TLS error, a rate limit: GitHub not reached from here, another way may reach it
        assertEquals(true, Updates.unreached(Exception("dial tcp 140.82.121.6:443: i/o timeout")))
        assertEquals(true, Updates.unreached(Exception("read: connection reset by peer")))
        assertEquals(true, Updates.unreached(Exception("HTTP 403: rate limit exceeded")))
        // GitHub answered: no such release, or the release's files refused by the app's own checks
        assertEquals(false, Updates.unreached(Exception("HTTP 404: Not Found")))
        assertEquals(false, Updates.unreached(Updates.Refused(R.string.update_bad_apk, "the downloaded APK is not the signed one")))
    }
}
