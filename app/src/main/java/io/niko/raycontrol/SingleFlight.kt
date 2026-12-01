package io.niko.raycontrol

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.async

/**
 * One run at a time per key, in [scope] (not the caller's): a call while one runs joins it ([Run.joined]) instead of
 * starting a second, and a caller that stops waiting leaves the run going. For the user's channel measurement
 * (RayBrutal.adjustOnce): libcore's probe blocks and is not cancelled with a dialog, and a second one at once would
 * meet the node's one probe slot (429) and spend the day's volume twice.
 */
class SingleFlight<T>(private val scope: CoroutineScope) {

    class Run<T>(val result: Deferred<T>, val joined: Boolean)

    private val lock = Any()
    private val running = HashMap<String, Deferred<T>>()

    /** Whether a run for [key] is going. */
    fun running(key: String) = synchronized(lock) { running[key]?.isActive == true }

    /** The run for [key] going now (joined), null none: nothing is started. */
    fun join(key: String): Run<T>? = synchronized(lock) { running[key]?.takeIf { it.isActive }?.let { Run(it, joined = true) } }

    /** The run for [key] going now, or [block] started as it. */
    fun run(key: String, block: suspend () -> T): Run<T> = synchronized(lock) {
        running[key]?.takeIf { it.isActive }?.let { return Run(it, joined = true) }
        val deferred = scope.async(start = CoroutineStart.LAZY) { block() }
        running[key] = deferred
        deferred.invokeOnCompletion { synchronized(lock) { if (running[key] === deferred) running.remove(key) } }
        deferred.start()
        Run(deferred, joined = false)
    }
}
