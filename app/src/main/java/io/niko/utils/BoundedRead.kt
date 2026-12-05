package io.niko.utils

import java.io.ByteArrayOutputStream
import java.io.InputStream

/** What an import reads of a file at most: as much as of a subscription's answer over HTTP (libcore: maxContent). */
const val MAX_IMPORT_BYTES = 16 shl 20

/**
 * The stream to its end, or null where it holds more than [max] bytes: a file someone else gave is not read into
 * memory whole whatever its size (an archive's entry may unpack to any). The stream is left open.
 */
fun InputStream.readAtMost(max: Int = MAX_IMPORT_BYTES): ByteArray? {
    val out = ByteArrayOutputStream()
    val buffer = ByteArray(8192)
    while (true) {
        val count = read(buffer)
        if (count < 0) return out.toByteArray()
        if (out.size() + count > max) return null
        out.write(buffer, 0, count)
    }
}
