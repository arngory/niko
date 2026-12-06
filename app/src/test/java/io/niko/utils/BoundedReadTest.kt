package io.niko.utils

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.util.zip.ZipEntry
import java.util.zip.ZipInputStream
import java.util.zip.ZipOutputStream

/** An import reads a file up to a limit, and an archive up to the same for all it unpacks to. */
class BoundedReadTest {

    @Test
    fun aFileUpToTheLimit() {
        val text = "vless://example".toByteArray()
        assertArrayEquals(text, ByteArrayInputStream(text).readAtMost())
        assertArrayEquals(text, ByteArrayInputStream(text).readAtMost(text.size))
        assertNull(ByteArrayInputStream(text).readAtMost(text.size - 1))
        assertArrayEquals(ByteArray(0), ByteArrayInputStream(ByteArray(0)).readAtMost(0))
        // more than one buffer of it
        val long = ByteArray(100_000) { (it % 251).toByte() }
        assertArrayEquals(long, ByteArrayInputStream(long).readAtMost(100_000))
        assertNull(ByteArrayInputStream(long).readAtMost(99_999))
        // the limit of an import is a subscription's answer's
        assertEquals(16 * 1024 * 1024, MAX_IMPORT_BYTES)
    }

    /** An entry is read to its own end; one that unpacks past the limit is not, however small the archive is. */
    @Test
    fun anArchivesEntries() {
        val archive = ByteArrayOutputStream().also { bytes ->
            ZipOutputStream(bytes).use { zip ->
                zip.putNextEntry(ZipEntry("a.conf")); zip.write("first".toByteArray()); zip.closeEntry()
                zip.putNextEntry(ZipEntry("b.conf")); zip.write("second".toByteArray()); zip.closeEntry()
                zip.putNextEntry(ZipEntry("zeros.conf")); zip.write(ByteArray(4 shl 20)); zip.closeEntry()
            }
        }.toByteArray()
        // 4 MiB of zeros: a few kilobytes in the archive
        assertTrue(archive.size < 64 * 1024)
        ZipInputStream(ByteArrayInputStream(archive)).use { zip ->
            var left = 1 shl 20
            zip.nextEntry
            val first = zip.readAtMost(left)!!
            assertEquals("first", first.toString(Charsets.UTF_8))
            left -= first.size
            zip.closeEntry()
            zip.nextEntry
            assertEquals("second", zip.readAtMost(left)!!.toString(Charsets.UTF_8))
            zip.closeEntry()
            zip.nextEntry
            assertNull(zip.readAtMost(left))
        }
    }
}
