package io.niko.ui

import android.content.Intent
import android.os.Bundle
import android.view.LayoutInflater
import android.view.View
import android.view.ViewGroup
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.ComposeView
import androidx.compose.ui.platform.ViewCompositionStrategy
import androidx.fragment.app.Fragment
import io.niko.BuildConfig
import io.niko.Key
import io.niko.R
import io.niko.SagerNet
import io.niko.database.DataStore
import io.niko.database.SagerDatabase
import io.niko.database.preference.PublicDatabase
import io.niko.fmt.ConfigDevice
import io.niko.fmt.ConfigInput
import io.niko.fmt.ConfigWarning
import io.niko.fmt.buildConfig
import io.niko.ktx.Logs
import io.niko.ktx.needReload
import io.niko.ktx.needRestart
import io.niko.ktx.onMainDispatcher
import io.niko.ktx.runOnDefaultDispatcher
import io.niko.ktx.snackbar
import io.niko.ui.compose.NikoTheme
import io.niko.ui.profile.ConfigEditActivity
import io.niko.ui.settings.Choice
import io.niko.ui.settings.DpiInfo
import io.niko.ui.settings.HonestStatus
import io.niko.ui.settings.SettingEffect
import io.niko.ui.settings.SettingKeys
import io.niko.ui.settings.SettingsActions
import io.niko.ui.settings.SettingsInfo
import io.niko.ui.settings.SettingsPage
import io.niko.ui.settings.SettingsScreen
import io.niko.ui.settings.StoreSettingValues
import io.niko.utils.TcpDesync
import io.niko.utils.Theme
import libcore.Libcore
import java.security.SecureRandom

/**
 * Настройки (P-Settings): the list and its pages on Compose (ui/settings), over DataStore's settings. A page's text is
 * written when the page is left (back, another screen, the app in the background); a change the running service has
 * to take asks for a reload, as the old screen did.
 */
class SettingsFragment : Fragment() {

    private val values = StoreSettingValues(DataStore.configurationStore)
    private var page by mutableStateOf(SettingsPage.ROOT)
    private var sheet by mutableStateOf<Choice?>(null)
    private var info by mutableStateOf(SettingsInfo(BuildConfig.VERSION_NAME, 0, null))

    private val main get() = requireActivity() as MainActivity

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        DataStore.initGlobal()
        // a switch or a choice is written at once, and so is what it asks for
        values.onChange = { apply(listOf(it)) }
        values.writeMissingDefaults { PublicDatabase.kvPairDao[it] != null }
        savedInstanceState?.getString(PAGE)?.let { saved -> SettingsPage.entries.firstOrNull { it.name == saved } }?.let { page = it }
    }

    override fun onCreateView(inflater: LayoutInflater, container: ViewGroup?, savedInstanceState: Bundle?): View =
        ComposeView(inflater.context).apply {
            setViewCompositionStrategy(ViewCompositionStrategy.DisposeOnViewTreeLifecycleDestroyed)
            setContent {
                NikoTheme {
                    SettingsScreen(page, values, info, actions, sheet) { sheet = null }
                }
            }
        }

    /** Back (MainActivity's back): the choice open closes, a page goes back to the list, the list to the main screen. */
    fun back() = actions.back()

    override fun onResume() {
        super.onResume()
        // the custom config is edited in its own activity; the address follows the key made on the first enable
        val config = DataStore.globalCustomConfig
        info = SettingsInfo(
            BuildConfig.VERSION_NAME,
            if (config.isBlank()) 0 else config.split('\n').size,
            yggdrasilAddress(),
            info.dpi,
            info.honest,
        )
        loadDpi()
        loadHonest()
        // access from the LAN turned on before it asked for a password (or restored so): the password is made now
        values.ensureLanPassword { newPassword(16) }
    }

    /** The DPI page's: what the phone can send (probed once, off the main thread) and the rules with the flag. */
    private fun loadDpi() = runOnDefaultDispatcher {
        val dpi = DpiInfo(TcpDesync.capabilities, SagerDatabase.rulesDao.enabledRules().count { it.dpiBypass && it.outbound == -1L })
        onMainDispatcher { info = SettingsInfo(info.version, info.customConfigLines, info.yggdrasilAddress, dpi, info.honest) }
    }

    /**
     * Honest connect's sub-line: whether it holds in the selected profile's config and why not, from a build of it that
     * runs nothing and notes nothing (as a selector's comparison), off the main thread. Only while the switch is on.
     */
    /** The phone's, its warnings left unsaid. */
    private class QuietDevice(device: ConfigDevice) : ConfigDevice by device {
        override fun warn(warning: ConfigWarning) {}
    }

    // the last build asked for: an earlier one that ends later is not shown
    private var honestGeneration = 0

    private fun loadHonest() {
        val generation = ++honestGeneration
        runOnDefaultDispatcher { loadHonest(generation) }
    }

    private suspend fun loadHonest(generation: Int) {
        if (!DataStore.honestConnect) return
        val status = try {
            SagerDatabase.proxyDao.getById(DataStore.selectedProxy)?.let { proxy ->
                // the build's warnings are the running config's to show (toasts), not this trial's, off the main thread
                val app = ConfigInput.fromApp(proxy)
                val input = ConfigInput(proxy, app.settings, app.store, app.ray, QuietDevice(app.device), app.enforce)
                HonestStatus(buildConfig(input, notes = false).honestOff)
            }
        } catch (e: Exception) {
            Logs.w("honest connect: no build to tell whether it holds", e)
            null
        }
        onMainDispatcher {
            if (generation == honestGeneration) {
                info = SettingsInfo(info.version, info.customConfigLines, info.yggdrasilAddress, info.dpi, status)
            }
        }
    }

    override fun onPause() {
        super.onPause()
        apply(values.commit())
    }

    override fun onSaveInstanceState(outState: Bundle) {
        super.onSaveInstanceState(outState)
        outState.putString(PAGE, page.name)
    }

    private fun yggdrasilAddress(): String? = if (!DataStore.yggdrasilEnabled) null else try {
        Libcore.yggdrasilAddress(DataStore.yggdrasilPrivateKey).ifEmpty { null }
    } catch (_: Throwable) {
        null
    }

    /** What the changed [keys] ask of the app and of a running service. */
    private fun apply(keys: List<String>) {
        if (keys.isEmpty()) return
        // the LAN's access turned on, or its password cleared: there is always one (hears itself once, with it set)
        if (Key.ALLOW_ACCESS in keys || Key.MIXED_PASSWORD in keys) values.ensureLanPassword { newPassword(16) }
        for (key in keys) when (key) {
            Key.NIGHT_THEME -> {
                Theme.currentNightMode = DataStore.nightTheme
                Theme.applyNightTheme()
            }
            // another mode is another service: the running one stops, as the old screen did
            Key.SERVICE_MODE -> if (DataStore.serviceState.started) SagerNet.stopService()
            Key.YGGDRASIL_ENABLED -> info = SettingsInfo(info.version, info.customConfigLines, yggdrasilAddress(), info.dpi, info.honest)
        }
        val effects = keys.map(SettingKeys::effect)
        // the switch, or a setting of the config it depends on (the stack, FakeIP, the mode, sniffing): asked anew;
        // a setting the config does not read (the theme and the like) builds nothing
        if (Key.HONEST_CONNECT in keys || SettingEffect.RESTART in effects || SettingEffect.RELOAD in effects) loadHonest()
        when {
            SettingEffect.RESTART in effects -> needRestart()
            SettingEffect.RELOAD in effects -> needReload()
        }
    }

    private val actions = object : SettingsActions {
        override fun back() {
            when {
                sheet != null -> sheet = null
                page != SettingsPage.ROOT -> {
                    apply(values.commit())
                    page = page.parent
                }

                else -> main.displayFragmentWithId(R.id.nav_home)
            }
        }

        override fun open(page: SettingsPage) {
            this@SettingsFragment.page = page
        }

        override fun choose(choice: Choice) {
            sheet = choice
        }

        override fun newPassword() {
            values.setText(Key.MIXED_PASSWORD, newPassword(16))
        }

        override fun customConfig() {
            startActivity(
                Intent(requireContext(), ConfigEditActivity::class.java)
                    .putExtra("useConfigStore", "1")
                    .putExtra("key", Key.GLOBAL_CUSTOM_CONFIG),
            )
        }

        override fun backup() {
            main.displayFragment(io.niko.ui.backup.BackupFragment())
        }

        override fun about() {
            main.displayFragmentWithId(R.id.nav_about)
        }

        override fun copy(text: String) {
            SagerNet.trySetPrimaryClip(text)
            snackbar(R.string.copy_success).show()
        }

        override fun copySecret(text: String) {
            SagerNet.trySetPrimaryClip(text, sensitive = true)
            snackbar(R.string.copy_success).show()
        }
    }

    companion object {
        private const val PAGE = "page"
        private const val ALPHABET = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"

        /** A new password of [length] letters and digits, none of the ones alike (l, 1, O, 0). */
        fun newPassword(length: Int): String {
            val random = SecureRandom()
            return String(CharArray(length) { ALPHABET[random.nextInt(ALPHABET.length)] })
        }
    }
}
