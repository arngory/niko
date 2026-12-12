package io.niko.ui.profile

import app.cash.paparazzi.DeviceConfig
import app.cash.paparazzi.Paparazzi
import com.android.resources.Density
import com.android.resources.NightMode
import io.niko.fmt.AbstractBean
import io.niko.fmt.hysteria.HysteriaBean
import io.niko.fmt.v2ray.VMessBean
import io.niko.fmt.wireguard.WireGuardBean
import io.niko.ktx.applyDefaultValues
import io.niko.ui.compose.NikoTheme
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.junit.runners.Parameterized

/**
 * A new profile by parameters (P-ManualForm, P-ManualAdd) as images, light and dark, in Russian: VLESS on REALITY
 * with a key cut short and two parameters added (the canvas's artboard), the sheet of parameters, a new Hysteria2 as
 * it starts, a WireGuard checked and answered.
 */
@RunWith(Parameterized::class)
class ManualSnapshotTest(private val mode: String) {

    companion object {
        @JvmStatic
        @Parameterized.Parameters(name = "{0}")
        fun modes(): List<String> = listOf("light", "dark")
    }

    @get:Rule
    val paparazzi = Paparazzi(
        deviceConfig = DeviceConfig.PIXEL_5.copy(
            screenWidth = 412 * 3,
            screenHeight = 915 * 3,
            xdpi = 480,
            ydpi = 480,
            density = Density.XXHIGH,
            locale = "ru",
            nightMode = if (mode == "dark") NightMode.NIGHT else NightMode.NOTNIGHT,
        ),
    )

    private val none = object : ProfileActions {
        override fun back() {}
        override fun save() {}
        override fun delete() {}
        override fun move(groupId: Long) {}
        override fun shortcut() {}
        override fun editJson(target: JsonTarget) {}
        override fun pickLink(replace: Int) {}
    }

    /** A new [bean]'s form by parameters, as it starts, then [form]. */
    private fun shot(bean: AbstractBean, test: ManualTest? = null, open: String? = null, form: (ProfileForm) -> ProfileForm = { it }) {
        val spec = ProfileSpecs.of(bean)
        val f = form(Manual.start(spec, spec.load(bean.applyDefaultValues())))
        val info = ProfileInfo(existing = false, links = mapOf(7L to ChainLink("Москва", "VLESS")), invalid = Manual.invalid(spec, f), test = test)
        paparazzi.snapshot {
            NikoTheme(dark = mode == "dark") {
                ProfileScreen(spec, f, info, ProfilePage.MAIN, {}, {}, none, manual = true, manualOpen = open)
            }
        }
    }

    private fun vless() = VMessBean().apply { alterId = -1 }

    private val typed = { f: ProfileForm ->
        f.withText("serverAddress", "ams.example")
            .withText("uuid", "7f3c0b52-4d1e-4c8a-9b6f-2a7dc4e1e21a")
            .withText("sni", "www.example.nl")
            .withText("realityPubKey", "A".repeat(40))
            .withText("realityShortId", "6ba85179e30d4fc2")
            .withText("type", "xhttp").withText("path", "/x7")
            .withText("encryption", "xtls-rprx-vision")
            .copy(chain = listOf(7L))
    }

    @Test
    fun vlessReality() = shot(vless(), form = typed)

    @Test
    fun vlessAdd() = shot(vless(), open = MANUAL_ADD, form = typed)

    @Test
    fun hysteria2New() = shot(HysteriaBean())

    @Test
    fun wireGuardAnswered() = shot(WireGuardBean(), ManualTest.Answered(142)) {
        it.withText("serverAddress", "wg.example").withText("localAddress", "10.8.0.2/32")
            .withText("privateKey", "A".repeat(43) + "=")
            .withText("peerPublicKey", "xTIBA5rboUvnH4htodjb6e697QjLERt1NAB4mZqp8Dg=")
    }
}
