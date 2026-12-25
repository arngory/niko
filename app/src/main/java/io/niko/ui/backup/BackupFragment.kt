package io.niko.ui.backup

import android.content.Intent
import android.net.Uri
import android.os.Bundle
import android.provider.OpenableColumns
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.ComposeView
import androidx.compose.ui.platform.ViewCompositionStrategy
import androidx.core.content.FileProvider
import androidx.fragment.app.Fragment
import io.niko.BuildConfig
import io.niko.R
import io.niko.SagerNet
import io.niko.database.DataStore
import io.niko.ktx.Logs
import io.niko.ktx.alert
import io.niko.ktx.app
import io.niko.ktx.onMainDispatcher
import io.niko.ktx.readableMessage
import io.niko.ktx.runOnDefaultDispatcher
import io.niko.ktx.snackbar
import io.niko.ktx.startFilesForResult
import io.niko.ktx.triggerFullRestart
import io.niko.ui.MainActivity
import io.niko.ui.compose.NikoDialog
import io.niko.ui.compose.NikoSnackbar
import io.niko.ui.compose.NikoTheme
import org.json.JSONObject
import java.io.File
import java.time.LocalDate
import java.util.Date

/**
 * Резервная копия on Compose, in place of the old BackupFragment: the same file (Backup, version 1), saved, shared or
 * restored part by part; the reset of the settings, nodes and profiles kept. Opened from the settings, back to them.
 */
class BackupFragment : Fragment() {

    companion object {
        private const val PARTS = "parts"
        private const val SAVING = "saving"

        /** a letter's share of the time a message stays */
        private const val READING_MS = 50
    }

    private var state by mutableStateOf(BackupState())

    private enum class Saving { APP, DESKTOP }

    // the file picked to restore, read
    private var picked: JSONObject? = null

    // what the system's dialog asks a place for. The text is made once there is one: this fragment may be another by
    // then (a turned screen, a process the system ended), which knows only what onSaveInstanceState kept
    private var saving: Saving? = null

    private val main get() = requireActivity() as MainActivity

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        savedInstanceState?.getStringArrayList(PARTS)?.let { saved ->
            state = state.copy(parts = BackupPart.entries.filterTo(LinkedHashSet()) { it.name in saved })
        }
        saving = Saving.entries.find { it.name == savedInstanceState?.getString(SAVING) }
    }

    override fun onCreateView(inflater: LayoutInflater, container: ViewGroup?, savedInstanceState: Bundle?): View =
        ComposeView(inflater.context).apply {
            setViewCompositionStrategy(ViewCompositionStrategy.DisposeOnViewTreeLifecycleDestroyed)
            setContent { NikoTheme { BackupScreen(state, actions) } }
        }

    override fun onSaveInstanceState(outState: Bundle) {
        super.onSaveInstanceState(outState)
        outState.putStringArrayList(PARTS, ArrayList(state.parts.map { it.name }))
        outState.putString(SAVING, saving?.name)
    }

    private fun fileName() = "niko_backup_${Date().toLocaleString()}.json"

    private fun save(what: Saving, name: String) {
        saving = what
        startFilesForResult(saveFile, name)
    }

    /** The text of a copy and what the user is told once it is written. */
    private fun written(what: Saving, parts: Set<BackupPart>): Pair<String, String> {
        if (what == Saving.APP) return Backup.write(parts) to app.getString(R.string.action_export_msg)
        val written = DesktopBackup.write(parts)
        return written.text to listOfNotNull(
            app.getString(R.string.bk_desktop_saved),
            written.nodes.takeIf { it > 0 }?.let { app.getString(R.string.bk_desktop_nodes, it) },
            written.other.takeIf { it > 0 }?.let { app.getString(R.string.bk_desktop_other, it) },
        ).joinToString(" ")
    }

    private val saveFile = registerForActivityResult(ActivityResultContracts.CreateDocument("application/json")) { uri ->
        val what = saving
        saving = null
        if (uri == null || what == null) return@registerForActivityResult
        val parts = state.parts
        runOnDefaultDispatcher {
            try {
                val (text, said) = written(what, parts)
                app.contentResolver.openOutputStream(uri)!!.bufferedWriter().use { it.write(text) }
                // time to read what was left out of a computer's file
                val time = maxOf(NikoSnackbar.LENGTH_LONG, said.length * READING_MS)
                onMainDispatcher { if (isAdded) snackbar(said).setDuration(time).show() }
            } catch (e: Exception) {
                Logs.w(e)
                onMainDispatcher { if (isAdded) snackbar(e.readableMessage).show() }
            }
        }
    }

    private val pickFile = registerForActivityResult(ActivityResultContracts.GetContent()) { uri ->
        if (uri != null) runOnDefaultDispatcher { read(uri) }
    }

    /** The file at [uri]: a .json of version 1 offers its parts to restore; anything else says why not. */
    private suspend fun read(uri: Uri) {
        val name = app.contentResolver.query(uri, null, null, null, null)?.use { cursor ->
            if (cursor.moveToFirst()) cursor.getString(cursor.getColumnIndexOrThrow(OpenableColumns.DISPLAY_NAME)) else null
        }?.takeIf { it.isNotBlank() } ?: uri.pathSegments.last().substringAfterLast('/').substringAfter(':')
        if (!name.endsWith(".json")) {
            onMainDispatcher { if (isAdded) snackbar(getString(R.string.backup_not_file, name)).show() }
            return
        }
        val text = try {
            app.contentResolver.openInputStream(uri)?.use { it.bufferedReader().readText() }
        } catch (e: Exception) {
            Logs.w(e)
            null
        }
        val parsed = text?.let(Backup::parts)
        onMainDispatcher {
            if (!isAdded) return@onMainDispatcher
            if (parsed == null || parsed.second.isEmpty()) {
                snackbar(getString(R.string.invalid_backup_file)).show()
                return@onMainDispatcher
            }
            picked = parsed.first
            state = state.copy(restore = BackupRestore(parsed.second))
        }
    }

    private val actions = object : BackupActions {
        override fun back() {
            main.displayFragmentWithId(R.id.nav_settings)
        }

        override fun part(part: BackupPart, on: Boolean) {
            state = state.copy(parts = if (on) state.parts + part else state.parts - part)
        }

        override fun save() {
            save(Saving.APP, fileName())
        }

        override fun saveForDesktop() {
            val parts = state.parts
            runOnDefaultDispatcher {
                // said before there is a file: the computer would refuse it
                val fits = DesktopBackup.write(parts).text.toByteArray().size <= DesktopBackup.MAX_BYTES
                onMainDispatcher {
                    if (!isAdded) return@onMainDispatcher
                    if (fits) {
                        save(Saving.DESKTOP, "niko_desktop_${LocalDate.now()}.json")
                    } else {
                        snackbar(getString(R.string.bk_desktop_large, DesktopBackup.MAX_BYTES shr 20)).show()
                    }
                }
            }
        }

        override fun share() {
            val parts = state.parts
            runOnDefaultDispatcher {
                val text = Backup.write(parts)
                app.cacheDir.mkdirs()
                val file = File(app.cacheDir, fileName())
                file.writeText(text)
                onMainDispatcher {
                    if (!isAdded) return@onMainDispatcher
                    startActivity(
                        Intent.createChooser(
                            Intent(Intent.ACTION_SEND).setType("application/json")
                                .setFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                                .putExtra(Intent.EXTRA_STREAM, FileProvider.getUriForFile(app, BuildConfig.APPLICATION_ID + ".cache", file)),
                            getString(R.string.share),
                        ),
                    )
                }
            }
        }

        override fun pick() = startFilesForResult(pickFile, "*/*")

        override fun restorePart(part: BackupPart, on: Boolean) {
            val r = state.restore ?: return
            state = state.copy(restore = r.copy(chosen = if (on) r.chosen + part else r.chosen - part))
        }

        override fun restore() {
            val json = picked ?: return
            val chosen = state.restore?.chosen?.takeIf { it.isNotEmpty() } ?: return
            if (state.restoring) return
            state = state.copy(restoring = true)
            val context = requireContext().applicationContext
            fun write() {
                state = state.copy(restoring = true)
                SagerNet.stopService()
                runOnDefaultDispatcher {
                    try {
                        Backup.restore(json, chosen)
                        triggerFullRestart(context)
                    } catch (e: Exception) {
                        Logs.w(e)
                        onMainDispatcher {
                            state = state.copy(restoring = false)
                            if (isAdded) alert(e.readableMessage).show()
                        }
                    }
                }
            }
            runOnDefaultDispatcher {
                // what rewrites the whole config is asked about first, as an import of it is (ImportReview)
                val question = try {
                    Backup.question(context, Backup.review(json, chosen))
                } catch (e: Exception) {
                    Logs.w(e)
                    onMainDispatcher {
                        state = state.copy(restoring = false)
                        if (isAdded) alert(e.readableMessage).show()
                    }
                    return@runOnDefaultDispatcher
                }
                onMainDispatcher {
                    if (!isAdded) {
                        state = state.copy(restoring = false)
                    } else if (question == null) {
                        write()
                    } else {
                        var answered = false
                        NikoDialog(requireContext()).title(R.string.bk_restore_title)
                            .message(question)
                            .ghost(R.string.dialog_cancel)
                            .primary(R.string.yes) { _, _ ->
                                answered = true
                                write()
                            }
                            .onDismiss { if (!answered) state = state.copy(restoring = false) }
                            .show()
                    }
                }
            }
        }

        override fun cancelRestore() {
            picked = null
            state = state.copy(restore = null)
        }

        override fun reset() {
            NikoDialog(requireContext()).title(R.string.confirm)
                .message(R.string.reset_settings_message)
                .ghost(R.string.no)
                .primary(R.string.yes, danger = true) { _, _ ->
                    // the dialog promises the nodes stay: their registrations and keys live in this store too
                    DataStore.replaceSettings()
                    triggerFullRestart(requireContext())
                }
                .show()
        }
    }
}
