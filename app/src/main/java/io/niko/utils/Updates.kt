package io.niko.utils

import android.content.Context
import android.content.Intent
import android.os.Build
import android.provider.Settings
import androidx.core.content.FileProvider
import androidx.core.net.toUri
import io.niko.BuildConfig
import io.niko.R
import io.niko.RELEASE_REPO
import io.niko.raycontrol.RaySubscription
import libcore.HTTPClient
import libcore.Libcore
import org.json.JSONObject
import java.io.File
import java.security.MessageDigest
import kotlinx.coroutines.sync.Mutex
import java.util.concurrent.atomic.AtomicBoolean

/**
 * The app's own updates (release.yml): a release's SHA256SUMS signed with minisign by the key of niko-update.pub
 * (BuildConfig.UPDATE_PUBLIC_KEY, in the GitHub build alone), its trusted comment `niko <tag>`, and with ML-DSA-65 by
 * the key of niko-update.mldsa65.pub when the build has one and the release its file (hybrid-sig-v1 step 1); the APK of
 * this device's ABI is checked against it before the installer gets it. Android then checks that the APK is signed as
 * the installed app is.
 */
object Updates {

    /** Whether this build installs its updates itself: it carries the key its releases are signed with. */
    val enabled get() = BuildConfig.UPDATE_PUBLIC_KEY.isNotBlank()

    /** Whether it can on this device: the installer takes the APK by a content:// address; the release page otherwise. */
    val canInstall get() = enabled

    // the signed list and its signature are small: a minute for each whole. The APK is some tens of MB, through the
    // core at its slowest (a DNS tunnel) for longer than any bound: it goes on while it moves, and stops when nothing
    // comes for two minutes (a hung transfer through a cut tunnel no longer holds the download for good)
    private const val SMALL_TIMEOUT_MS = 60_000
    private const val APK_IDLE_TIMEOUT_MS = 2 * 60_000

    /**
     * The release check's bound: through a core (the service's, or a profile's) a minute, as the signed list; direct, the
     * service off, 20 s, so a handshake dropped on the way (no reset) goes on to the profile soon
     */
    const val CHECK_TIMEOUT_MS = SMALL_TIMEOUT_MS
    const val CHECK_DIRECT_TIMEOUT_MS = 20_000

    // each of a release's small files read before its dialog (notice); the read from a node's mirror, all of
    // it (noticeFromMirror, its deadline from the caller): the list, its minisig, the notes, and the ML-DSA-65 file in a
    // build with that key
    private const val NOTICE_TIMEOUT_MS = 15_000
    val NOTICE_BOUND_MS = (if (BuildConfig.UPDATE_MLDSA_PUBLIC_KEY.isBlank()) 3L else 4L) * NOTICE_TIMEOUT_MS

    const val SUMS = "SHA256SUMS"
    const val SIGNATURE = "SHA256SUMS.minisig"

    /** The name of [SUMS]' ML-DSA-65 signature file made with the build's key; empty in a build with none. */
    private fun mldsaName(): String =
        if (BuildConfig.UPDATE_MLDSA_PUBLIC_KEY.isBlank()) "" else Libcore.updateMLDSAFileName(BuildConfig.UPDATE_MLDSA_PUBLIC_KEY)

    /** libcore's check of [SUMS] under the build's keys, its result the trusted comment; no ML-DSA-65 file is null. */
    private fun verifySums(sums: ByteArray, signature: String, mldsa: ByteArray?): String = Libcore.updateSumsVerify(
        BuildConfig.UPDATE_PUBLIC_KEY, BuildConfig.UPDATE_MLDSA_PUBLIC_KEY, sums, signature, mldsa, mldsa != null
    )

    /** An update not installed: [reason] says why to the user, [detail] to the log. */
    class Refused(val reason: Int, detail: String) : Exception(detail)

    /**
     * Whether [e] says GitHub was not reached, so another way may reach it: not a refusal of the release's files, and
     * not GitHub's own 404 (no such release).
     */
    fun unreached(e: Exception): Boolean = e !is Refused && e.message?.startsWith("HTTP 404") != true

    /** The trusted comment of a release's signature: the tag it was signed for. */
    fun trustedComment(tag: String) = "niko $tag"

    private val sumLine = Regex("^([0-9a-fA-F]{64}) [ *]([^/\\\\]+)$")

    /** sha256sum's lines: the hash of each file by its name. */
    fun sums(text: String): Map<String, String> = text.lineSequence().mapNotNull { line ->
        sumLine.find(line.trimEnd('\r'))?.let { it.groupValues[2] to it.groupValues[1].lowercase() }
    }.toMap()

    /** The APK among [sums] for the first of [abis] it has (Niko-<version>-<abi>.apk), with its hash. */
    fun apkFor(sums: Map<String, String>, abis: List<String>): Pair<String, String>? = abis.firstNotNullOfOrNull { abi ->
        sums.entries.firstOrNull { (name, _) -> name.startsWith("Niko-") && name.endsWith("-$abi.apk") }?.toPair()
    }

    // the owner's releases, whatever the repository's name: after a rename the API answers with the new one (as the
    // release page's check in ui/about/AboutFragment); the trust is the signature's, not the address's
    private val assetUrl = Regex(
        "^https://github\\.com/${Regex.escape(RELEASE_REPO.substringBefore('/'))}/[A-Za-z0-9._-]+/releases/download/[^/?#]+/[^/?#]+$"
    )

    /** A release's assets by name (the GitHub API's release object), only those under the owner's releases. */
    fun assets(release: JSONObject): Map<String, String> {
        val list = release.optJSONArray("assets") ?: return emptyMap()
        return (0 until list.length()).mapNotNull { i ->
            val asset = list.optJSONObject(i) ?: return@mapNotNull null
            val url = asset.optString("browser_download_url")
            asset.optString("name").takeIf { it.isNotEmpty() && assetUrl.matches(url) }?.let { it to url }
        }.toMap()
    }

    /**
     * Checks [sums] against [signature], and [mldsa] when the release has that file, for the release [tag]: the names
     * and hashes it lists, or Refused. [verify] is the check of the signatures (libcore's), the trusted comment its
     * result.
     */
    fun checkedSums(
        tag: String, sums: ByteArray, signature: String, mldsa: ByteArray?,
        verify: (sums: ByteArray, signature: String, mldsa: ByteArray?) -> String = ::verifySums,
    ): Map<String, String> {
        val trusted = try {
            verify(sums, signature, mldsa)
        } catch (e: Exception) {
            throw Refused(R.string.update_bad_signature, "the signature does not hold: ${e.message}")
        }
        if (trusted != trustedComment(tag)) {
            throw Refused(R.string.update_other_release, "signed for \"$trusted\", not for $tag")
        }
        return sums(String(sums, Charsets.UTF_8)).ifEmpty { throw Refused(R.string.update_no_apk, "$SUMS lists nothing") }
    }

    /** The ABIs the APK is chosen by: the running app's own first, then the device's in its order. */
    fun abis(context: Context): List<String> {
        val own = when (File(context.applicationInfo.nativeLibraryDir ?: "").name) {
            "arm64" -> "arm64-v8a"
            "arm" -> "armeabi-v7a"
            "x86_64" -> "x86_64"
            "x86" -> "x86"
            else -> null
        }
        return (listOfNotNull(own) + Build.SUPPORTED_ABIS).distinct()
    }

    fun sha256(bytes: ByteArray): String =
        MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }

    /**
     * [release]'s UPDATE.json (client-min-v1 §6), read only as SHA256SUMS lists it under the release's signature;
     * null for a release without one. Through [client], the way the update check went.
     */
    fun notice(client: HTTPClient, release: JSONObject): UpdateNotice? {
        // a release without one costs no request: the dialog comes at once
        val assets = assets(release)
        val url = assets[UpdateNotice.NAME] ?: return null
        val sumsUrl = assets[SUMS] ?: throw Refused(R.string.update_no_signature, "the release has no $SUMS")
        val signatureUrl = assets[SIGNATURE] ?: throw Refused(R.string.update_no_signature, "the release has no signature")
        // the dialog waits for these: a short bound, past it the update is offered as an ordinary one
        client.setTimeout(NOTICE_TIMEOUT_MS)
        val sums = client.newRequest().apply { setURL(sumsUrl) }.execute().content
        val signature = Util.getStringBox(client.newRequest().apply { setURL(signatureUrl) }.execute().contentString)
        val listed = checkedSums(release.optString("tag_name"), sums, signature, mldsaAsset(client, assets))
        return checkedNotice(listed, client.newRequest().apply { setURL(url) }.execute().content)
    }

    /**
     * The ML-DSA-65 signature file among a release's [assets]; null when the release has none or the build no key. One
     * that is listed and does not come is an error: the minisign signature is not left alone for it.
     */
    private fun mldsaAsset(client: HTTPClient, assets: Map<String, String>): ByteArray? {
        val url = assets[mldsaName().ifEmpty { return null }] ?: return null
        return client.newRequest().apply { setURL(url) }.execute().content ?: ByteArray(0)
    }

    /**
     * [checkedSums] of the release [tag] from a node's mirror, its files written into [dir] with [prefix] before their
     * names; [file] as for [downloadFromMirror]. A node that says it does not hold the ML-DSA-65 file ([mldsaName], not
     * asked for when empty) is a release without one, and any other failure of it an error.
     */
    fun mirrorSums(
        dir: File, prefix: String, tag: String, file: (name: String, out: File, etag: String) -> Unit,
        mldsaName: String = mldsaName(),
        verify: (sums: ByteArray, signature: String, mldsa: ByteArray?) -> String = ::verifySums,
    ): Map<String, String> {
        val sumsFile = File(dir, prefix + SUMS)
        val signatureFile = File(dir, prefix + SIGNATURE)
        file(SUMS, sumsFile, "")
        file(SIGNATURE, signatureFile, "")
        val mldsa = if (mldsaName.isEmpty()) null else {
            val out = File(dir, prefix + mldsaName)
            try {
                file(mldsaName, out, "")
                out.readBytes()
            } catch (e: Exception) {
                if (!RaySubscription.notHeld(e)) throw e
                null
            } finally {
                out.delete()
            }
        }
        return checkedSums(tag, sumsFile.readBytes(), signatureFile.readText(), mldsa, verify)
    }

    /** [notice] (the file's bytes) as [listed] (the signed SHA256SUMS) has it, or Refused; null where it is not listed. */
    fun checkedNotice(listed: Map<String, String>, notice: ByteArray): UpdateNotice? {
        val hash = listed[UpdateNotice.NAME] ?: return null
        if (notice.size > UpdateNotice.MAX_BYTES || sha256(notice) != hash) {
            throw Refused(R.string.update_bad_notice, "the downloaded ${UpdateNotice.NAME} is not the signed one")
        }
        return UpdateNotice.parse(notice)
    }

    /**
     * The release [tag]'s UPDATE.json from a raycontrol node's mirror, which holds every file of SHA256SUMS
     * (app-update-v1 §3): the list and its signature checked as GitHub's, then the file against them; null where the
     * release lists none. [file] as for [downloadFromMirror].
     */
    fun noticeFromMirror(context: Context, tag: String, file: (name: String, out: File, etag: String) -> Unit): UpdateNotice? {
        // a folder of its own, not the install's (downloadFromMirror empties that of other files)
        val dir = File(context.cacheDir, "update-notice/${System.nanoTime()}").apply { mkdirs() }
        try {
            val listed = mirrorSums(dir, "", tag, file)
            if (UpdateNotice.NAME !in listed) return null
            val out = File(dir, UpdateNotice.NAME)
            file(UpdateNotice.NAME, out, "")
            if (out.length() > UpdateNotice.MAX_BYTES) {
                throw Refused(R.string.update_bad_notice, "${UpdateNotice.NAME} is too large")
            }
            return checkedNotice(listed, out.readBytes())
        } finally {
            dir.deleteRecursively()
        }
    }

    fun sha256(file: File): String {
        val digest = MessageDigest.getInstance("SHA-256")
        file.inputStream().use { input ->
            val buffer = ByteArray(64 * 1024)
            while (true) {
                val n = input.read(buffer)
                if (n < 0) break
                digest.update(buffer, 0, n)
            }
        }
        return digest.digest().joinToString("") { "%02x".format(it) }
    }

    private val downloading = AtomicBoolean()

    /** Whether an update downloads now (oneDownload): a second check would offer what it could not install. */
    val busy: Boolean get() = downloading.get()

    /**
     * A raycontrol node serves one download a device at a time and cuts the one under way for the device's next
     * (app-update-v1): every file asked of a node's mirror (the update's notice, the install) one after another.
     */
    val nodeFiles = Mutex()

    /**
     * [block] unless a download already runs (a tap before): null then. One at a time, whichever way it goes, and
     * claimed before the way is set up (a profile's core and its plugins are not started for a second tap).
     */
    suspend fun <T> oneDownload(block: suspend () -> T): T? {
        if (!downloading.compareAndSet(false, true)) return null
        try {
            return block()
        } finally {
            downloading.set(false)
        }
    }

    /**
     * The APK of [release] for this device, its signature and hash checked; through [client] (the way the update check
     * went), within [oneDownload]. A verified APK already in the cache is not downloaded again (the user allowed the
     * installs in between).
     */
    fun download(context: Context, client: HTTPClient, release: JSONObject): File {
        val tag = release.optString("tag_name")
        val assets = assets(release)
        val sumsUrl = assets[SUMS] ?: throw Refused(R.string.update_no_signature, "the release has no $SUMS")
        val signatureUrl = assets[SIGNATURE] ?: throw Refused(R.string.update_no_signature, "the release has no signature")
        client.setTimeout(SMALL_TIMEOUT_MS)
        val sums = client.newRequest().apply { setURL(sumsUrl) }.execute().content
        val signature = Util.getStringBox(client.newRequest().apply { setURL(signatureUrl) }.execute().contentString)
        val listed = checkedSums(tag, sums, signature, mldsaAsset(client, assets))
        val (name, hash) = apkFor(listed, abis(context))
            ?: throw Refused(R.string.update_no_apk, "no APK for ${abis(context)}")
        val url = assets[name] ?: throw Refused(R.string.update_no_apk, "the release lists $name but has no such file")
        val dir = File(context.cacheDir, "update")
        val file = File(dir, name)
        if (file.isFile && sha256(file) == hash) return file
        dir.deleteRecursively()
        dir.mkdirs()
        client.setTimeout(0)
        client.setIdleTimeout(APK_IDLE_TIMEOUT_MS)
        client.newRequest().apply { setURL(url) }.execute().writeTo(file.canonicalPath)
        if (sha256(file) != hash) {
            file.delete()
            throw Refused(R.string.update_bad_apk, "the downloaded $name is not the signed one")
        }
        return file
    }

    /**
     * The APK of [tag] for this device from a raycontrol node's mirror (app-update-v1), within [oneDownload]: the
     * release's SHA256SUMS and its signature checked as GitHub's, then the APK against them. [file] writes a file of the
     * release to a path; with the file's sha256 in quotes it goes on from a part already there (a download through a
     * slow tunnel that broke). The node is trusted for nothing.
     */
    fun downloadFromMirror(context: Context, tag: String, file: (name: String, out: File, etag: String) -> Unit): File {
        val dir = File(context.cacheDir, "update").apply { mkdirs() }
        val listed = mirrorSums(dir, "$tag.", tag, file)
        val (name, hash) = apkFor(listed, abis(context))
            ?: throw Refused(R.string.update_no_apk, "no APK for ${abis(context)}")
        val apk = File(dir, name)
        if (apk.isFile && sha256(apk) == hash) return apk
        val part = File(dir, "$name.part")
        // other releases' files go; this one's part stays
        dir.listFiles()?.forEach { if (it != part) it.deleteRecursively() }
        file(name, part, "\"$hash\"")
        if (sha256(part) != hash) {
            part.delete()
            throw Refused(R.string.update_bad_apk, "the downloaded $name is not the signed one")
        }
        if (!part.renameTo(apk)) throw Exception("the downloaded $name could not be kept")
        return apk
    }

    /**
     * The downloaded [file]'s version and the Android it needs (its minSdk), when that is newer than this phone's: its
     * installer would refuse it with a bare error. Null when it installs here or says nothing (a notice that was not
     * read in time, a release without min_android).
     */
    fun needsNewerAndroid(context: Context, file: File): Pair<String, Int>? {
        val info = runCatching { context.packageManager.getPackageArchiveInfo(file.path, 0) }.getOrNull() ?: return null
        val min = info.applicationInfo?.minSdkVersion ?: return null
        return if (Build.VERSION.SDK_INT < min) info.versionName.orEmpty() to min else null
    }

    /**
     * Hands [file] to the system's installer; false when the user has to allow this app to install apps first (the
     * settings page opened for it).
     */
    fun install(context: Context, file: File): Boolean {
        if (!context.packageManager.canRequestPackageInstalls()) {
            context.startActivity(
                Intent(Settings.ACTION_MANAGE_UNKNOWN_APP_SOURCES, "package:${context.packageName}".toUri())
                    .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
            )
            return false
        }
        val uri = FileProvider.getUriForFile(context, "${context.packageName}.cache", file)
        context.startActivity(
            Intent(Intent.ACTION_VIEW).setDataAndType(uri, "application/vnd.android.package-archive")
                .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION or Intent.FLAG_ACTIVITY_NEW_TASK)
        )
        return true
    }
}
