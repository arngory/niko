package io.niko.ui.settings

import androidx.compose.foundation.layout.width
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import io.niko.Key
import io.niko.R
import io.niko.fmt.LOCAL_PROXY_DEFAULT_USER
import io.niko.ui.home.ListGroup
import io.niko.ui.home.ListRow
import io.niko.ui.home.Section
import io.niko.ui.home.Trail

/**
 * Настройки › Вход (P-SetInbound, D-SET-27), made by hand on the settings components: variant А of
 * docs/ui/platforms.md (docs/research/list-screens-probe.md).
 *
 * «Доступ из локальной сети» on: the port asks every device for the login, so the login shows under the switch as it
 * is used, the password in the clear, each row copied by a press ([onCopy]: the text, and whether it is a secret).
 */
@Composable
fun InboundScreen(values: SettingValues, onBack: () -> Unit, onNewPassword: () -> Unit, onCopy: (String, Boolean) -> Unit = { _, _ -> }) =
    ListPage(stringResource(R.string.inbound_title), stringResource(R.string.screen_back), onBack) {
        @Composable
        fun field(key: String, label: Int, input: FieldInput, modifier: Modifier = Modifier, button: FieldButton? = null) =
            Field(stringResource(label), values.text(key), { values.setText(key, it) }, modifier, input, mono = true, button = button)

        @Composable
        fun switch(key: String, title: Int, divider: Boolean, enabled: Boolean = true) =
            SwitchRow(stringResource(title), values.flag(key), { values.setFlag(key, it) }, enabled, divider)

        FieldsRow {
            field(Key.MIXED_USERNAME, R.string.inbound_user, FieldInput.TEXT, Modifier.weight(1f))
            field(Key.MIXED_PORT, R.string.inbound_port, FieldInput.PORT, Modifier.width(NarrowField))
        }
        field(
            Key.MIXED_PASSWORD, R.string.inbound_password, FieldInput.SECRET,
            button = FieldButton(R.drawable.ic_l_rotate_cw, stringResource(R.string.inbound_new_password), onNewPassword),
        )
        ListGroup {
            val lan = values.flag(Key.ALLOW_ACCESS)
            SwitchRow(
                stringResource(R.string.inbound_lan), lan, { values.setFlag(Key.ALLOW_ACCESS, it) },
                sub = stringResource(R.string.inbound_lan_sub),
            )
            if (lan) {
                @Composable
                fun login(title: Int, value: String, secret: Boolean) = ListRow(
                    stringResource(title), divider = true,
                    trail = { Trail(value, R.drawable.ic_l_copy, mono = true) },
                    onClick = { onCopy(value, secret) }.takeIf { value.isNotEmpty() },
                )
                login(R.string.inbound_user, values.text(Key.MIXED_USERNAME).trim().ifEmpty { LOCAL_PROXY_DEFAULT_USER }, secret = false)
                login(R.string.inbound_password, values.text(Key.MIXED_PASSWORD).trim(), secret = true)
            }
            switch(Key.LOCAL_PROXY_NO_AUTH_IN_VPN, R.string.inbound_no_auth_in_vpn, divider = true)
            switch(Key.APPEND_HTTP_PROXY, R.string.inbound_http_in_vpn, divider = true, enabled = values.flag(Key.LOCAL_PROXY_NO_AUTH_IN_VPN))
        }
        Section(stringResource(R.string.inbound_network)) {
            switch(Key.METERED_NETWORK, R.string.inbound_metered, divider = false)
            switch(Key.ACQUIRE_WAKE_LOCK, R.string.inbound_wake_lock, divider = true)
        }
    }
