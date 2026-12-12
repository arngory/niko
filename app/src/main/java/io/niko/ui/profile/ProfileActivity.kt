package io.niko.ui.profile

import android.app.Activity
import android.content.Context
import android.content.Intent
import android.os.Bundle
import android.os.Parcel
import android.widget.Toast
import androidx.lifecycle.lifecycleScope
import kotlinx.coroutines.launch
import io.niko.ktx.readableMessage
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.runtime.mutableStateOf
import androidx.core.os.BundleCompat
import io.niko.GroupType
import io.niko.Key
import io.niko.QuickToggleShortcut
import io.niko.R
import io.niko.SagerNet
import io.niko.database.DataStore
import io.niko.database.GroupManager
import io.niko.database.ProfileManager
import io.niko.database.ProxyEntity
import io.niko.database.SagerDatabase
import io.niko.fmt.AbstractBean
import io.niko.fmt.internal.ChainBean
import io.niko.fmt.v2ray.VMessBean
import io.niko.ktx.applyDefaultValues
import io.niko.ktx.onMainDispatcher
import io.niko.ktx.runOnDefaultDispatcher
import io.niko.ui.ProfileSelectActivity
import io.niko.ui.ThemedActivity
import io.niko.ui.compose.NikoDialog
import io.niko.ui.compose.NikoTheme

/**
 * A profile's editor (P-Profile) on Compose, every type's: [ProfileScreen] over the type's [ProfileSpec] and a
 * [ProfileForm], saved by «Сохранить» (back with changes asks, as the old editors did). The JSON is edited in
 * ConfigEditActivity (P-Json) and a chain's links picked in ProfileSelectActivity, as before: through the old editors'
 * DataStore keys (serverCustomOutbound, serverCustom, serverConfig). [EXTRA_PROFILE_ID] the profile; none: a new one
 * of [EXTRA_TYPE] (a ProxyEntity type, [EXTRA_VLESS] for VLESS), made in the group new profiles go to when saved.
 */
class ProfileActivity : ThemedActivity() {

    companion object {
        const val EXTRA_PROFILE_ID = "id"
        const val EXTRA_TYPE = "type"
        const val EXTRA_VLESS = "vless"
        private const val FORM = "form"
        private const val PASTED = "pasted"
        // a form saved with the activity's state above this goes unsaved (read again from the database): the Binder
        // transaction of the saved state is ~1 MB for all of the app's
        private const val MAX_SAVED_FORM = 256 * 1024

        private fun parcelSize(form: ProfileForm): Int {
            val parcel = Parcel.obtain()
            return try {
                parcel.writeParcelable(form, 0)
                parcel.dataSize()
            } finally {
                parcel.recycle()
            }
        }
        private const val PAGE = "page"
        private const val ERROR = "error"
        private const val GROUP = "group"
        private const val REPLACING = "replacing"
        private const val KIND = "kind"
        private const val KIND_VLESS = "kindVless"

        fun edit(context: Context, profileId: Long): Intent =
            Intent(context, ProfileActivity::class.java).putExtra(EXTRA_PROFILE_ID, profileId)

        fun create(context: Context, type: Int, vless: Boolean = false): Intent =
            Intent(context, ProfileActivity::class.java).putExtra(EXTRA_TYPE, type).putExtra(EXTRA_VLESS, vless)
    }

    private var profileId = 0L
    // the profile's ProxyEntity type, VLESS's VMess told apart: the spec, at once after the activity is made again
    private var type = -1
    private var vless = false
    private var groupId = 0L
    private val spec = mutableStateOf<ProfileSpec?>(null)
    private val form = mutableStateOf<ProfileForm?>(null)
    private val info = mutableStateOf(ProfileInfo(existing = false))
    private val page = mutableStateOf(ProfilePage.MAIN)
    private val error = mutableStateOf<FieldError?>(null)
    // a new profile by parameters (P-ManualForm): its check through it as typed
    private val manual = mutableStateOf(false)
    private val test = mutableStateOf<ManualTest?>(null)
    private var testing: kotlinx.coroutines.Job? = null
    // a pasted link's bean: what a save and a check start from, so its fields the form has no place for (a tunnel's
    // signed auth and seal, its spare zones, Yggdrasil's peer, Hysteria's niko-ack) go with it
    private var pasted: ByteArray? = null

    /** What a new profile is written into: the pasted link's bean, or a new one of the type. */
    private fun fresh(typeSpec: ProfileSpec): io.niko.fmt.AbstractBean =
        pasted?.let { bytes -> runCatching { io.niko.fmt.KryoConverters.deserialize(typeSpec.create(), bytes) }.getOrNull() }
            ?: typeSpec.create()
    // as read: back with it unchanged asks nothing, a save of it writes nothing
    private var original: ProfileForm? = null
    // the link a pick replaces, -1: a new one
    private var replacing = -1
    private var leaving = false

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        profileId = intent.getLongExtra(EXTRA_PROFILE_ID, 0L)
        type = savedInstanceState?.getInt(KIND, -1)?.takeIf { it >= 0 } ?: intent.getIntExtra(EXTRA_TYPE, -1)
        vless = savedInstanceState?.getBoolean(KIND_VLESS) ?: intent.getBooleanExtra(EXTRA_VLESS, false)
        val restored = savedInstanceState?.let { BundleCompat.getParcelable(it, FORM, ProfileForm::class.java) }
        error.value = savedInstanceState?.let { BundleCompat.getParcelable(it, ERROR, FieldError::class.java) }
        savedInstanceState?.getString(PAGE)?.let { page.value = it }
        groupId = savedInstanceState?.getLong(GROUP) ?: 0L
        pasted = savedInstanceState?.getByteArray(PASTED)
        replacing = savedInstanceState?.getInt(REPLACING, -1) ?: -1
        // the form as it was, at once: a picker's result after the activity was made again comes before the profile
        // is read, and would find no form to go into
        if (restored != null && type >= 0) {
            spec.value = ProfileSpecs.of(ProfileSpecs.newBean(type, vless))
            form.value = restored
            manual.value = profileId == 0L && Manual.applies(spec.value!!)
        }
        if (profileId == 0L && type < 0) return finish()
        val first = savedInstanceState == null
        if (first) DataStore.editingId = profileId
        runOnDefaultDispatcher {
            val entity = if (profileId == 0L) null else SagerDatabase.proxyDao.getById(profileId)
            if (profileId != 0L && entity == null) {
                onMainDispatcher { finish() }
                return@runOnDefaultDispatcher
            }
            val bean: AbstractBean = entity?.requireBean() ?: ProfileSpecs.newBean(type, vless).applyDefaultValues()
            if (entity == null && groupId == 0L) groupId = DataStore.selectedGroupForImport()
            // the main list follows to the group of the profile edited, as it did
            if (first) DataStore.editingGroup = entity?.groupId ?: groupId
            val typeSpec = ProfileSpecs.of(bean)
            val kind = entity?.type ?: type
            val kindVless = bean is VMessBean && bean.isVLESS
            var read = typeSpec.load(bean)
            // a new one by parameters starts with what it needs empty
            val byParameters = entity == null && Manual.applies(typeSpec)
            if (byParameters) read = Manual.start(typeSpec, read)
            // a link whose profile is gone is dropped, as the old chain editor dropped it; the names of the links of
            // the form as it was before the activity was made again too
            val links = linksOf((read.chain + restored?.chain.orEmpty()).distinct())
            if (bean is ChainBean) read = read.copy(chain = read.chain.filter { it in links })
            val loaded = infoOf(entity, links)
            onMainDispatcher {
                type = kind
                vless = kindVless
                spec.value = typeSpec
                manual.value = byParameters
                if (original == null) original = read
                if (form.value == null) form.value = restored ?: read
                // a link picked meanwhile (a result before this read) keeps its name
                info.value = ProfileInfo(loaded.existing, loaded.groups, loaded.links + info.value.links)
            }
        }
        setContent {
            NikoTheme {
                val s = spec.value
                val f = form.value
                if (s != null && f != null) {
                    val shown = info.value.let { ProfileInfo(it.existing, it.groups, it.links, error.value, test = test.value) }
                    ProfileScreen(s, f, shown, page.value, { p -> page.value = p }, ::change, actions, manual = manual.value)
                }
            }
        }
    }

    override fun onSaveInstanceState(outState: Bundle) {
        super.onSaveInstanceState(outState)
        // the form alone (the profile as stored is read again), and not one too large for a Binder transaction: a custom
        // config of hundreds of kilobytes is read again from the database too
        form.value?.takeIf { parcelSize(it) <= MAX_SAVED_FORM }?.let { outState.putParcelable(FORM, it) }
        error.value?.let { outState.putParcelable(ERROR, it) }
        outState.putString(PAGE, page.value)
        outState.putLong(GROUP, groupId)
        pasted?.let { outState.putByteArray(PASTED, it) }
        outState.putInt(REPLACING, replacing)
        outState.putInt(KIND, type)
        outState.putBoolean(KIND_VLESS, vless)
    }

    /** A change of the form; the error goes once its field is typed in. */
    private fun change(changed: ProfileForm) {
        val before = form.value
        form.value = changed
        // a check's answer was of the profile as it was
        if (before != changed && test.value !is ManualTest.Running) test.value = null
        val e = error.value ?: return
        if (before != null && (before.text[e.key] != changed.text[e.key] || before.tweaks != changed.tweaks)) error.value = null
    }

    private fun linksOf(ids: List<Long>): Map<Long, ChainLink> =
        if (ids.isEmpty()) emptyMap() else ProfileManager.getProfiles(ids).associate { it.id to ChainLink(it.displayName(), it.displayType()) }

    /** The groups a profile may move to: the user's own, another than its own, and only from an own group. */
    private fun infoOf(entity: ProxyEntity?, links: Map<Long, ChainLink>): ProfileInfo {
        if (entity == null) return ProfileInfo(existing = false, links = links)
        val groups = SagerDatabase.groupDao.allGroups()
        val own = groups.filter { it.type == GroupType.BASIC }
        val movable = groups.firstOrNull { it.id == entity.groupId }?.type == GroupType.BASIC && own.size > 1
        val targets = if (movable) own.filter { it.id != entity.groupId }.map { it.id to it.displayName() } else emptyList()
        return ProfileInfo(existing = true, groups = targets, links = links)
    }

    /**
     * Writes the form and closes: a new profile is made in its group, an existing one written over (the service
     * stops if it runs on it, as before); an existing one unchanged, closes. Tweaks that the old dialog would refuse
     * stop it on their page, with its words.
     */
    private fun save() {
        val f = form.value ?: return
        val read = original ?: return
        val typeSpec = spec.value ?: return
        if (leaving) return
        if (f.tweaks != read.tweaks) f.tweaks.check()?.let {
            error.value = it
            page.value = ProfilePage.of(it.key)
            return
        }
        if (profileId != 0L && f == read) return finish()
        // by parameters: «Сохранить» waits for what is missing or wrong (the screen keeps it off; back's «Да» too)
        if (manual.value && (Manual.missing(typeSpec, f).isNotEmpty() || Manual.invalid(typeSpec, f).isNotEmpty())) {
            Toast.makeText(this, R.string.manual_not_ready, Toast.LENGTH_LONG).show()
            return
        }
        leaving = true
        runOnDefaultDispatcher {
            if (profileId == 0L) {
                val made = ProfileManager.createProfile(groupId, fresh(typeSpec).also { typeSpec.save(f, it, read) })
                // «Цепочка» (P-ManualAdd): the chain beside it, through the profile picked first, then this one
                val via = if (manual.value) f.chain.firstOrNull()?.let { ProfileManager.getProfile(it) } else null
                if (via != null) ProfileManager.createProfile(groupId, io.niko.fmt.internal.ChainBean().apply {
                    name = getString(R.string.manual_via_name, made.displayName(), via.displayName())
                    proxies = arrayListOf(via.id, made.id)
                })
            } else {
                val entity = SagerDatabase.proxyDao.getById(profileId)
                if (entity != null) {
                    typeSpec.save(f, entity.requireBean(), read)
                    ProfileManager.updateProfile(entity)
                    // after the write: the stopping service saves its last traffic to the row then, not before it
                    if (entity.id == DataStore.selectedProxy) SagerNet.stopService()
                }
            }
            onMainDispatcher { finish() }
        }
    }

    private val pickLink = registerForActivityResult(ActivityResultContracts.StartActivityForResult()) { result ->
        if (result.resultCode != Activity.RESULT_OK) return@registerForActivityResult
        val id = result.data?.getLongExtra(ProfileSelectActivity.EXTRA_PROFILE_ID, 0L) ?: return@registerForActivityResult
        val at = replacing
        runOnDefaultDispatcher {
            val profile = ProfileManager.getProfile(id) ?: return@runOnDefaultDispatcher
            val chain = form.value?.chain.orEmpty()
            val allowed = linkAllowed(profile, chain)
            onMainDispatcher {
                if (!allowed) {
                    NikoDialog(this@ProfileActivity).title(R.string.circular_reference)
                        .message(R.string.circular_reference_sum)
                        .primary(android.R.string.ok).show()
                    return@onMainDispatcher
                }
                val f = form.value ?: return@onMainDispatcher
                val links = f.chain.toMutableList()
                if (at in links.indices) links[at] = profile.id else links += profile.id
                change(f.copy(chain = links))
                info.value.let {
                    info.value = ProfileInfo(it.existing, it.groups, it.links + (profile.id to ChainLink(profile.displayName(), profile.displayType())))
                }
            }
        }
    }

    /**
     * A link may not be the chain itself, nor a chain that has it or is one of its links' (the old testProfileAllowed),
     * nor a chain that has the chain edited among its links, however deep.
     */
    private fun linkAllowed(profile: ProxyEntity, chain: List<Long>): Boolean {
        if (profileId != 0L && profile.id == profileId) return false
        val links = ProfileManager.getProfiles(chain)
        if (links.any { contains(it, profile) }) return false
        if (profileId != 0L && containsId(profile, profileId, mutableSetOf())) return false
        return true
    }

    private fun contains(profile: ProxyEntity, another: ProxyEntity): Boolean {
        if (profile.type != ProxyEntity.TYPE_CHAIN || another.type != ProxyEntity.TYPE_CHAIN) return false
        if (profile.id == another.id) return true
        val proxies = profile.chainBean!!.proxies
        if (proxies.contains(another.id)) return true
        return proxies.isNotEmpty() && ProfileManager.getProfiles(proxies).any { contains(it, another) }
    }

    private fun containsId(profile: ProxyEntity, id: Long, seen: MutableSet<Long>): Boolean {
        if (profile.type != ProxyEntity.TYPE_CHAIN || !seen.add(profile.id)) return false
        val proxies = profile.chainBean?.proxies.orEmpty()
        if (id in proxies) return true
        return proxies.isNotEmpty() && ProfileManager.getProfiles(proxies).any { containsId(it, id, seen) }
    }

    // the JSON editor's text only when it saved: its store lives in memory, and after the process was killed it comes
    // back empty; taking it then would put an empty JSON in place of the profile's
    private val editOutbound = registerForActivityResult(ActivityResultContracts.StartActivityForResult()) { result ->
        if (result.resultCode != Activity.RESULT_OK) return@registerForActivityResult
        form.value?.let { change(it.copy(outboundJson = DataStore.serverCustomOutbound)) }
    }

    private val editConfig = registerForActivityResult(ActivityResultContracts.StartActivityForResult()) { result ->
        if (result.resultCode != Activity.RESULT_OK) return@registerForActivityResult
        form.value?.let { change(it.copy(configJson = DataStore.serverCustom)) }
    }

    private val editCustom = registerForActivityResult(ActivityResultContracts.StartActivityForResult()) { result ->
        if (result.resultCode != Activity.RESULT_OK) return@registerForActivityResult
        form.value?.let { change(it.withText("config", DataStore.serverConfig)) }
    }

    private val actions = object : ProfileActions {
        override fun back() {
            val f = form.value
            val read = original
            if (f == null || read == null || f == read || leaving) return finish()
            NikoDialog(this@ProfileActivity).title(R.string.unsaved_changes_prompt)
                .ghost(android.R.string.cancel)
                .ghost(R.string.no) { finish() }
                .primary(R.string.yes) { _, _ -> save() }
                .show()
        }

        override fun save() = this@ProfileActivity.save()

        /**
         * The fields from a link of this type in the clipboard, all of them (what it does not set at a new profile's
         * defaults): one of another type, or none, says so.
         */
        override fun paste() {
            val typeSpec = spec.value ?: return
            val clipboard = getSystemService(android.content.ClipboardManager::class.java)
            val text = clipboard?.primaryClip?.takeIf { it.itemCount > 0 }?.getItemAt(0)?.coerceToText(this@ProfileActivity)?.toString().orEmpty()
            runOnDefaultDispatcher {
                val bean = runCatching { io.niko.ktx.parseProxies(text) }.getOrNull().orEmpty()
                    .firstOrNull { runCatching { ProfileSpecs.of(it).title.raw == typeSpec.title.raw }.getOrDefault(false) }
                onMainDispatcher {
                    if (bean == null) {
                        Toast.makeText(this@ProfileActivity, getString(R.string.manual_paste_none, typeSpec.title.raw.orEmpty()), Toast.LENGTH_LONG).show()
                        return@onMainDispatcher
                    }
                    pasted = io.niko.fmt.KryoConverters.serialize(bean)
                    // a link has no chain: the one picked stays
                    change(Manual.fromLink(typeSpec, typeSpec.load(bean)).copy(chain = form.value?.chain.orEmpty()))
                }
            }
        }

        /** The server through the profile as typed, unsaved: the connection test's, in this process. */
        override fun test() {
            val typeSpec = spec.value ?: return
            val f = form.value ?: return
            val read = original ?: return
            if (test.value == ManualTest.Running) return
            test.value = ManualTest.Running
            testing = lifecycleScope.launch(kotlinx.coroutines.Dispatchers.Default) {
                val result = try {
                    val bean = fresh(typeSpec).applyDefaultValues().also { typeSpec.save(f, it, read) }
                    // in the group it is saved to: through its front and landing profiles, as it will go
                    ManualTest.Answered(io.niko.bg.proto.UrlTest().doTest(ProxyEntity(groupId = groupId).putBean(bean)))
                } catch (e: kotlinx.coroutines.CancellationException) {
                    throw e
                } catch (e: Exception) {
                    ManualTest.Failed(e.readableMessage)
                }
                onMainDispatcher {
                    // typed meanwhile: the answer was of another profile
                    test.value = if (form.value == f) result else null
                }
            }
        }

        override fun delete() {
            if (profileId == 0L) return finish()
            NikoDialog(this@ProfileActivity).title(R.string.delete_confirm_prompt)
                .ghost(R.string.no)
                .primary(R.string.yes, danger = true) { _, _ ->
                    leaving = true
                    runOnDefaultDispatcher {
                        val group = SagerDatabase.proxyDao.getById(profileId)?.groupId ?: DataStore.editingGroup
                        ProfileManager.deleteProfile(group, profileId)
                        onMainDispatcher { finish() }
                    }
                }
                .show()
        }

        /** The profile as stored goes to [groupId] (what is typed and not saved is left), and the editor closes. */
        override fun move(groupId: Long) {
            leaving = true
            runOnDefaultDispatcher {
                val entity = SagerDatabase.proxyDao.getById(profileId)
                if (entity == null) {
                    onMainDispatcher { finish() }
                    return@runOnDefaultDispatcher
                }
                val oldGroupId = entity.groupId
                entity.groupId = groupId
                ProfileManager.updateProfile(entity)
                GroupManager.postUpdate(oldGroupId) // reload
                GroupManager.postUpdate(groupId)
                DataStore.editingGroup = groupId // post switch animation
                onMainDispatcher { finish() }
            }
        }

        override fun shortcut() {
            runOnDefaultDispatcher {
                val entity = SagerDatabase.proxyDao.getById(profileId) ?: return@runOnDefaultDispatcher
                onMainDispatcher {
                    if (!QuickToggleShortcut.pinProfileShortcut(this@ProfileActivity, entity.id, entity.displayName())) {
                        Toast.makeText(this@ProfileActivity, R.string.shortcut_pin_unsupported, Toast.LENGTH_LONG).show()
                    }
                }
            }
        }

        override fun editJson(target: JsonTarget) {
            val f = form.value ?: return
            val intent = Intent(this@ProfileActivity, ConfigEditActivity::class.java)
            when (target) {
                JsonTarget.OUTBOUND -> {
                    DataStore.serverCustomOutbound = f.outboundJson
                    editOutbound.launch(intent.putExtra("key", Key.SERVER_CUSTOM_OUTBOUND))
                }
                JsonTarget.CONFIG -> {
                    DataStore.serverCustom = f.configJson
                    editConfig.launch(intent.putExtra("key", Key.SERVER_CUSTOM))
                }
                JsonTarget.CUSTOM -> {
                    DataStore.serverConfig = f.text("config")
                    editCustom.launch(intent)
                }
            }
        }

        override fun pickLink(replace: Int) {
            replacing = replace
            val intent = ProfileSelectActivity.intent(this@ProfileActivity, getString(R.string.pick_for_chain))
            val current = form.value?.chain?.getOrNull(replace)
            if (current == null) return pickLink.launch(intent)
            runOnDefaultDispatcher {
                val selected = ProfileManager.getProfile(current)
                onMainDispatcher {
                    if (selected != null) intent.putExtra(ProfileSelectActivity.EXTRA_SELECTED, selected)
                    pickLink.launch(intent)
                }
            }
        }
    }
}
