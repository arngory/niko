package io.niko.ui.add

import androidx.activity.compose.BackHandler
import androidx.annotation.DrawableRes
import androidx.annotation.StringRes
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.interaction.MutableInteractionSource
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.navigationBarsPadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import io.niko.R
import io.niko.ui.compose.Niko
import io.niko.ui.compose.NikoSpace
import io.niko.ui.compose.NikoType
import io.niko.ui.home.Icon
import io.niko.ui.home.ListRow
import io.niko.ui.home.Sheet
import io.niko.ui.home.Sub
import io.niko.ui.home.Tag
import io.niko.ui.home.Text
import io.niko.ui.home.Trail
import io.niko.ui.settings.IconButton

/**
 * The ways of «+» (P-AddSheet), one menu on the configs' and the subscriptions' tabs alike: what is read
 * ([SCAN], [CLIPBOARD], [FILE]), then what is typed ([SUBSCRIPTION], a profile by its parameters, [CHAIN],
 * [GROUP]).
 */
enum class AddWay(@DrawableRes val icon: Int, @StringRes val title: Int, @StringRes val sub: Int) {
    SCAN(R.drawable.ic_l_camera, R.string.add_menu_scan, R.string.add_menu_scan_sub),
    CLIPBOARD(R.drawable.ic_l_clipboard, R.string.add_clipboard, R.string.add_menu_clipboard_sub),
    FILE(R.drawable.ic_l_file_up, R.string.add_menu_file, R.string.add_menu_file_sub),
    SUBSCRIPTION(R.drawable.ic_l_refresh_cw, R.string.add_menu_subscription, R.string.add_menu_subscription_sub),
    CHAIN(R.drawable.ic_l_link, R.string.add_menu_chain, R.string.add_menu_chain_sub),
    GROUP(R.drawable.ic_l_folder_plus, R.string.add_menu_group, R.string.add_menu_group_sub),
}

/**
 * P-ManualPick: the protocols used most, with what they are often seen with, over the others; a chain is a way of
 * its own in the menu, not a protocol.
 */
internal val MANUAL_OFTEN = listOf(
    AddManual.VLESS to listOf("REALITY", "TLS", "XHTTP"),
    AddManual.HYSTERIA to listOf("QUIC"),
    AddManual.TROJAN to listOf("TLS", "WS", "gRPC"),
    AddManual.SHADOWSOCKS to listOf("UoT"),
    AddManual.NAIVE to listOf("HTTPS", "UDP"),
)

internal val MANUAL_OTHER = listOf(
    AddManual.TUIC, AddManual.ANYTLS, AddManual.WIREGUARD, AddManual.VMESS, AddManual.SSH, AddManual.SOCKS,
    AddManual.HTTP, AddManual.MIERU, AddManual.SHADOWTLS, AddManual.TROJAN_GO, AddManual.CONFIG,
)

/**
 * «Добавить» over the sheet: the ways to add, and from «Профиль по параметрам» its protocols, the second step of the
 * same sheet (back returns to the ways), open on it with [pickFirst]. A way or a protocol picked closes it.
 */
@Composable
internal fun AddMenuSheet(
    onWay: (AddWay) -> Unit,
    onManual: (AddManual) -> Unit,
    pickFirst: Boolean = false,
    onClose: () -> Unit,
) {
    val c = Niko.colors
    var picking by rememberSaveable { mutableStateOf(pickFirst) }
    BackHandler { if (picking) picking = false else onClose() }
    Box(
        Modifier.fillMaxSize().background(c.scrim).statusBarsPadding()
            .clickable(remember { MutableInteractionSource() }, indication = null, onClick = onClose),
        contentAlignment = Alignment.BottomCenter,
    ) {
        Sheet(
            Modifier.clickable(remember { MutableInteractionSource() }, indication = null) { }.navigationBarsPadding(),
        ) {
            Row(
                Modifier.fillMaxWidth().heightIn(min = 40.dp)
                    .padding(start = if (picking) NikoSpace.s2 else NikoSpace.s5, end = NikoSpace.s5),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(NikoSpace.s1),
            ) {
                if (picking) IconButton(R.drawable.ic_l_arrow_left, stringResource(R.string.screen_back)) { picking = false }
                Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
                    Text(stringResource(if (picking) R.string.add_menu_manual else R.string.add_title), NikoType.headline, c.ink)
                    if (picking) Text(stringResource(R.string.add_pick_sub), NikoType.bodySm, c.ink2)
                }
            }
            Column(Modifier.verticalScroll(rememberScrollState()).padding(bottom = NikoSpace.s6)) {
                if (picking) {
                    Head(R.string.add_pick_often)
                    MANUAL_OFTEN.forEachIndexed { i, (kind, tags) ->
                        ListRow(
                            kind.plain ?: stringResource(kind.title), side = NikoSpace.s5, divider = i > 0,
                            sub = { tags.forEach { Tag(it) } }, trail = { Trail(null) }, onClick = { onManual(kind) },
                        )
                    }
                    Head(R.string.add_pick_other)
                    MANUAL_OTHER.forEachIndexed { i, kind ->
                        ListRow(
                            kind.plain ?: stringResource(kind.title), side = NikoSpace.s5, divider = i > 0,
                            trail = { Trail(null) }, onClick = { onManual(kind) },
                        )
                    }
                } else {
                    Way(AddWay.SCAN, false, onWay)
                    Way(AddWay.CLIPBOARD, true, onWay)
                    Way(AddWay.FILE, true, onWay)
                    Head(R.string.add_menu_by_hand)
                    Way(AddWay.SUBSCRIPTION, false, onWay)
                    ListRow(
                        stringResource(R.string.add_menu_manual), side = NikoSpace.s5, divider = true,
                        lead = { Icon(R.drawable.ic_l_pencil, c.ink2) },
                        sub = { Sub(stringResource(R.string.add_menu_manual_sub)) }, trail = { Trail(null) },
                        onClick = { picking = true },
                    )
                    Way(AddWay.CHAIN, true, onWay)
                    Way(AddWay.GROUP, true, onWay)
                }
            }
        }
    }
}

@Composable
private fun Way(way: AddWay, divider: Boolean, onWay: (AddWay) -> Unit) = ListRow(
    stringResource(way.title), side = NikoSpace.s5, divider = divider,
    lead = { Icon(way.icon, Niko.colors.ink2) }, sub = { Sub(stringResource(way.sub)) }, onClick = { onWay(way) },
)

/** m-overline between the sheet's groups. */
@Composable
private fun Head(@StringRes text: Int) = Text(
    stringResource(text).uppercase(), NikoType.label, Niko.colors.ink2,
    Modifier.padding(start = NikoSpace.s5, end = NikoSpace.s5, top = NikoSpace.s3, bottom = NikoSpace.s1),
)
