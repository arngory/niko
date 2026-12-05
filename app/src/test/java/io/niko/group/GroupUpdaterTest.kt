package io.niko.group

import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/** Which subscriptions an update by hand asks about before it goes out with no proxy connected. */
class GroupUpdaterTest {

    /** Plain http in any case of its scheme: the request lowers the scheme, so `HTTP://` is fetched in the clear too. */
    @Test
    fun plainHttpInAnyCase() {
        for (link in listOf("http://sub.example/list", "HTTP://sub.example/list", "Http://sub.example/list", "hTTp://203.0.113.5:8080/s?token=a")) {
            assertTrue(link, isPlainHttp(link))
        }
        for (link in listOf(
            "https://sub.example/list", "HTTPS://sub.example/list", "content://org.example.files/list", "httpx://sub.example/list",
            "http:/sub.example/list", "sub.example/http://list", "", null,
        )) assertFalse(link.toString(), isPlainHttp(link))
    }
}
