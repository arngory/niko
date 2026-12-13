package io.niko.bg.proto

import android.os.SystemClock
import io.niko.SagerNet
import io.niko.bg.AbstractInstance
import io.niko.bg.GuardedProcessPool
import io.niko.database.DataStore
import io.niko.database.ProxyEntity
import io.niko.fmt.ConfigBuildResult
import io.niko.fmt.ConfigInput
import io.niko.fmt.buildConfig
import io.niko.fmt.hysteria.HysteriaBean
import io.niko.fmt.hysteria.buildHysteria1Config
import io.niko.fmt.mieru.MieruBean
import io.niko.fmt.mieru.buildMieruConfig
import io.niko.fmt.naive.NaiveBean
import io.niko.fmt.naive.buildNaiveConfig
import io.niko.fmt.trojan_go.TrojanGoBean
import io.niko.fmt.trojan_go.buildTrojanGoConfig
import io.niko.ktx.*
import io.niko.plugin.PluginManager
import io.niko.raycontrol.RayRules
import kotlinx.coroutines.*
import libcore.BoxInstance
import libcore.Libcore
import io.niko.net.LocalResolverImpl
import java.io.File

abstract class BoxInstance(
    val profile: ProxyEntity
) : AbstractInstance {

    lateinit var config: ConfigBuildResult
    lateinit var box: BoxInstance

    companion object {
        const val SLIPSTREAM_SO = "libslipstream.so"
        // the client's exit codes (arngory/slipstream docs/usage.md): 2, a failed handshake, is restarted
        const val SLIPSTREAM_EXIT_ARGUMENTS = 1
        const val SLIPSTREAM_EXIT_PIN = 3
    }

    val pluginPath = hashMapOf<String, PluginManager.InitResult>()
    val pluginConfigs = hashMapOf<Int, Pair<Int, String>>()
    val externalInstances = hashMapOf<Int, AbstractInstance>()
    open lateinit var processes: GuardedProcessPool
    private var cacheFiles = ArrayList<File>()
    fun isInitialized(): Boolean {
        return ::config.isInitialized && ::box.isInitialized
    }

    protected fun initPlugin(name: String): PluginManager.InitResult {
        return pluginPath.getOrPut(name) { PluginManager.init(name)!! }
    }

    /** whether the config built will run (not a temporary one to compare with): it records what it applies */
    protected open val runs: Boolean get() = true

    /**
     * rules-v1: this is the service's core, which holds its node's plan in the store's one slot ([init]); not a test,
     * a probe or a core that only compares, which would take the slot from it
     */
    protected open val holdsRules: Boolean get() = false

    /** the running core's plan of its node, its files held for it ([init]) */
    private var enforce: io.niko.fmt.EnforcePlan? = null

    protected open fun buildConfig() {
        config = buildConfig(ConfigInput.fromApp(profile).withEnforce(if (holdsRules) enforce else null), notes = runs)
    }

    protected open suspend fun loadConfig() {
        // the running core's failed connections wake the watchdog (Libcore.newSingBoxInstanceWatched); a core that
        // only compares does not
        // app-attest-v1 §5: the sets of this config's rules of checked apps, apart from the config; libcore drops a set
        // from every other rule. The running core's: another one's config carries none, and finds none it may keep
        if (runs) Libcore.setAttestAppSets(com.google.gson.Gson().toJson(config.appSets))
        box = if (runs) Libcore.newSingBoxInstanceWatched(config.config, LocalResolverImpl)
        else Libcore.newSingBoxInstance(config.config, LocalResolverImpl)
    }

    open suspend fun init() {
        // off the main thread: the store's lock may be the other process', and its first open checks every file
        if (holdsRules) enforce = withContext(Dispatchers.IO) { RayRules.hold(profile.id) }
        buildConfig()
        for ((chain) in config.externalIndex) {
            chain.entries.forEachIndexed { index, (port, profile) ->
                when (val bean = profile.requireBean()) {
                    is TrojanGoBean -> {
                        initPlugin("trojan-go-plugin")
                        pluginConfigs[port] = profile.type to bean.buildTrojanGoConfig(port)
                    }

                    is MieruBean -> {
                        initPlugin("mieru-plugin")
                        pluginConfigs[port] = profile.type to bean.buildMieruConfig(port)
                    }

                    is NaiveBean -> {
                        initPlugin("naive-plugin")
                        pluginConfigs[port] = profile.type to bean.buildNaiveConfig(port)
                    }

                    is HysteriaBean -> {
                        initPlugin("hysteria-plugin")
                        pluginConfigs[port] = profile.type to bean.buildHysteria1Config(port, config.pluginPasswords[port]) {
                            File(
                                app.cacheDir, "hysteria_" + SystemClock.elapsedRealtime() + ".ca"
                            ).apply {
                                parentFile?.mkdirs()
                                cacheFiles.add(this)
                            }
                        }
                    }
                }
            }
        }
        loadConfig()
    }

    override fun launch() {
        // TODO move, this is not box
        val cacheDir = File(SagerNet.application.cacheDir, "tmpcfg")
        cacheDir.mkdirs()

        for ((chain) in config.externalIndex) {
            chain.entries.forEachIndexed { index, (port, profile) ->
                val bean = profile.requireBean()
                val needChain = index != chain.size - 1
                val (profileType, config) = pluginConfigs[port] ?: (0 to "")

                when {
                    externalInstances.containsKey(port) -> {
                        externalInstances[port]!!.launch()
                    }

                    bean is TrojanGoBean -> {
                        val configFile = File(
                            cacheDir, "trojan_go_" + SystemClock.elapsedRealtime() + ".json"
                        )
                        configFile.parentFile?.mkdirs()
                        configFile.writeText(config)
                        cacheFiles.add(configFile)

                        val commands = mutableListOf(
                            initPlugin("trojan-go-plugin").path, "-config", configFile.absolutePath
                        )

                        processes.start(commands)
                    }

                    bean is MieruBean -> {
                        val configFile = File(
                            cacheDir, "mieru_" + SystemClock.elapsedRealtime() + ".json"
                        )

                        configFile.parentFile?.mkdirs()
                        configFile.writeText(config)
                        cacheFiles.add(configFile)

                        val envMap = mutableMapOf<String, String>()
                        envMap["MIERU_CONFIG_JSON_FILE"] = configFile.absolutePath
                        envMap["MIERU_PROTECT_PATH"] = "protect_path"

                        val commands = mutableListOf(
                            initPlugin("mieru-plugin").path, "run",
                        )

                        processes.start(commands, envMap)
                    }

                    bean is NaiveBean -> {
                        val configFile = File(
                            cacheDir, "naive_" + SystemClock.elapsedRealtime() + ".json"
                        )

                        configFile.parentFile?.mkdirs()
                        configFile.writeText(config)
                        cacheFiles.add(configFile)

                        val envMap = mutableMapOf<String, String>()

                        if (bean.certificates.isNotBlank()) {
                            val certFile = File(
                                cacheDir, "naive_" + SystemClock.elapsedRealtime() + ".crt"
                            )

                            certFile.parentFile?.mkdirs()
                            certFile.writeText(bean.certificates)
                            cacheFiles.add(certFile)

                            envMap["SSL_CERT_FILE"] = certFile.absolutePath
                        }

                        val commands = mutableListOf(
                            initPlugin("naive-plugin").path, configFile.absolutePath
                        )

                        processes.start(commands, envMap)
                    }

                    bean is HysteriaBean -> {
                        val configFile = File(
                            cacheDir, "hysteria_" + SystemClock.elapsedRealtime() + ".json"
                        )

                        configFile.parentFile?.mkdirs()
                        configFile.writeText(config)
                        cacheFiles.add(configFile)

                        val commands = mutableListOf(
                            initPlugin("hysteria-plugin").path,
                            "--no-check",
                            "--config",
                            configFile.absolutePath,
                            "--log-level",
                            if (DataStore.logLevel > 0) "trace" else "warn",
                            "client"
                        )

                        if (bean.protocol == HysteriaBean.PROTOCOL_FAKETCP) {
                            commands.addAll(0, listOf("su", "-c"))
                        }

                        // with its log on, the plugin prints the config it read: not the login of its port
                        processes.start(commands, secrets = listOfNotNull(this.config.pluginPasswords[port]))
                    }
                }
            }
        }

        box.start()
        // slipstream's clients after the core: their queries go out through its mapping ports
        for (slip in config.slipstream) {
            // the client ends when its server goes silent (120 s) or its handshake does not finish (30 s, exit 2):
            // started again, it reconnects. A wrong key or arguments stay so: the service stops with the reason
            processes.start(listOf(slipstreamPath()) + slip.args, slip.env.toMutableMap(), fatalExit = { code ->
                when (code) {
                    SLIPSTREAM_EXIT_ARGUMENTS -> "slipstream: the client refused its arguments (see the log)"
                    SLIPSTREAM_EXIT_PIN -> "slipstream: the server's key is not the pinned one"
                    else -> null
                }
            })
        }
        // the core restores the last selector choice from the cache file over the configured
        // default; make the profile that was started the selected one
        if (config.selectorGroupId >= 0) {
            config.profileTagMap[config.mainEntId]?.let { box.selectOutbound(it) }
        }
    }

    /** The bundled slipstream client (libslipstream.so, raycontrol slipstream-v1), runnable from the app's libraries */
    private fun slipstreamPath(): String {
        val file = File(SagerNet.application.applicationInfo.nativeLibraryDir, SLIPSTREAM_SO)
        if (!file.canExecute()) throw Exception("slipstream: the client is not in this build ($SLIPSTREAM_SO)")
        return file.absolutePath
    }

    @Suppress("EXPERIMENTAL_API_USAGE")
    override fun close() {
        for (instance in externalInstances.values) {
            runCatching {
                instance.close()
            }
        }

        cacheFiles.removeAll { it.delete(); true }

        if (::processes.isInitialized) processes.close(GlobalScope + Dispatchers.IO)

        if (::box.isInitialized) {
            box.close()
        }
    }

}