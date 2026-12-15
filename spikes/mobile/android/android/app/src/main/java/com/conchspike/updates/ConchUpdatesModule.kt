package com.conchspike.updates

import android.content.Context
import android.content.pm.PackageManager
import com.facebook.react.bridge.Promise
import com.facebook.react.bridge.ReactApplicationContext
import com.facebook.react.bridge.ReactContextBaseJavaModule
import com.facebook.react.bridge.ReactMethod
import java.io.IOException
import java.io.InputStream
import java.net.CookieHandler
import java.net.HttpURLConnection
import java.net.Proxy
import java.net.SocketTimeoutException
import java.net.URL
import java.util.concurrent.Executors
import java.util.concurrent.Future
import java.util.concurrent.ScheduledThreadPoolExecutor
import java.util.concurrent.TimeUnit

/**
 * Input: request IDs, fetch limits and preference edits from src/app/updateNotice.ts.
 * Output: the APK version, stored preferences, and the GitHub releases body or a rejected promise.
 * Owns the private update preferences and the lifetime of each credential-free release check.
 */
class ConchUpdatesModule(private val context: ReactApplicationContext) : ReactContextBaseJavaModule(context) {
  private val preferences by lazy { context.getSharedPreferences(PREFERENCES, Context.MODE_PRIVATE) }
  private val fetches = mutableMapOf<Int, Fetch>()
  private var invalidated = false

  override fun getName() = NAME

  override fun getConstants(): Map<String, Any?> = mapOf(
    "running" to runningVersion(),
    "enabled" to preferences.getBoolean("enabled", true),
    "dismissed" to preferences.getString("dismissed", null),
  )

  @Suppress("DEPRECATION")
  private fun runningVersion(): String = try {
    context.packageManager.getPackageInfo(context.packageName, 0).versionName.orEmpty()
  } catch (_: PackageManager.NameNotFoundException) {
    ""
  }

  @ReactMethod
  fun savePreferences(enabled: Boolean, dismissed: String?, promise: Promise) {
    // Keep edits in JS call order and acknowledge them after the disk write.
    preferenceWriter.execute {
      val saved = try {
        preferences.edit().putBoolean("enabled", enabled).putString("dismissed", dismissed).commit()
      } catch (_: RuntimeException) {
        false
      }
      if (saved) promise.resolve(null) else promise.reject("E_UPDATE_PREFERENCES", "Could not save update preferences")
    }
  }

  @ReactMethod
  fun fetchReleases(id: Double, maxBytes: Double, timeoutMs: Double, promise: Promise) {
    val token = positiveInt(id)
    // JS asks for its limits, but the native side is the boundary: never
    // more than MAX_BYTES or MAX_TIMEOUT_MS, whatever it asks.
    val limit = positiveInt(maxBytes)?.let { minOf(it, MAX_BYTES) }
    val timeout = positiveInt(timeoutMs)?.let { minOf(it, MAX_TIMEOUT_MS) }
    if (token == null || limit == null || timeout == null) {
      promise.reject(FETCH_ERROR, "Invalid release check limits or request ID")
      return
    }

    val fetch = Fetch(token, promise, System.nanoTime() + TimeUnit.MILLISECONDS.toNanos(timeout.toLong()))
    synchronized(fetches) {
      if (invalidated || fetches.containsKey(token)) {
        promise.reject(FETCH_ERROR, "Release check is unavailable for this request ID")
        return
      }
      fetches[token] = fetch
      // Socket timeouts bound individual waits. The watchdog also covers DNS,
      // response headers, and a server that trickles its body.
      fetch.timer = watchdog.schedule({ finish(fetch, failure = TIMED_OUT, abort = true) }, timeout.toLong(), TimeUnit.MILLISECONDS)
      fetch.work = io.submit { fetchOnWorker(fetch, limit) }
    }
  }

  @ReactMethod
  fun cancelFetch(id: Double) {
    val token = positiveInt(id) ?: return
    val fetch = synchronized(fetches) { fetches[token] } ?: return
    finish(fetch, failure = CANCELLED, abort = true)
  }

  override fun invalidate() {
    val active = synchronized(fetches) {
      invalidated = true
      fetches.values.toList()
    }
    active.forEach { finish(it, failure = CANCELLED, abort = true) }
    super.invalidate()
  }

  private fun fetchOnWorker(fetch: Fetch, maxBytes: Int) {
    try {
      // Android takes the VM cookie handler when it creates the connection.
      // Fail closed if one is installed and leave the process setting alone.
      val connection = synchronized(CookieHandler::class.java) {
        if (CookieHandler.getDefault() != null) throw IOException("A system-wide cookie handler is installed")
        URL(RELEASES_URL).openConnection(Proxy.NO_PROXY) as HttpURLConnection
      }
      var stream: InputStream? = null
      try {
        val remaining = remainingReleaseMillis(fetch.deadlineNanos, System.nanoTime())
        connection.requestMethod = "GET"
        connection.instanceFollowRedirects = false
        connection.useCaches = false
        connection.connectTimeout = remaining
        connection.readTimeout = remaining
        connection.setRequestProperty("User-Agent", "Release-Checker")
        connection.setRequestProperty("Accept", "application/json")
        connection.setRequestProperty("Accept-Encoding", "identity")
        synchronized(fetches) {
          if (fetches[fetch.id] !== fetch) return
          fetch.connection = connection
        }

        val status = connection.responseCode
        checkReleaseResponse(status, connection.contentLengthLong, maxBytes)
        stream = connection.inputStream
        val body = readReleaseBody(stream, maxBytes) {
          if (Thread.currentThread().isInterrupted) throw IOException(CANCELLED)
          remainingReleaseMillis(fetch.deadlineNanos, System.nanoTime())
        }
        finish(fetch, body = body)
      } finally {
        // Disconnect first so closing a partial stream cannot drain the rest of the response.
        try {
          connection.disconnect()
        } finally {
          stream?.close()
        }
      }
    } catch (_: SocketTimeoutException) {
      finish(fetch, failure = TIMED_OUT)
    } catch (_: IOException) {
      finish(fetch)
    } catch (_: RuntimeException) {
      // Closing a connection during a read can surface as either exception type.
      finish(fetch)
    }
  }

  private fun finish(fetch: Fetch, body: String? = null, failure: String = "Release check failed", abort: Boolean = false) {
    val connection = synchronized(fetches) {
      // A reply, cancellation and deadline can race. Only the first settles the promise.
      if (!fetches.remove(fetch.id, fetch)) return
      fetch.timer?.cancel(false)
      if (abort) fetch.work?.cancel(true)
      fetch.connection
    }
    // A platform disconnect can block. Close away from the caller and the watchdog.
    if (abort && connection != null) io.execute { connection.disconnect() }
    when {
      fetch.deadlineNanos - System.nanoTime() <= 0 -> fetch.promise.reject(FETCH_ERROR, TIMED_OUT)
      body == null -> fetch.promise.reject(FETCH_ERROR, failure)
      else -> fetch.promise.resolve(body)
    }
  }

  // Mutable fields are guarded by fetches.
  private class Fetch(val id: Int, val promise: Promise, val deadlineNanos: Long) {
    var timer: Future<*>? = null
    var work: Future<*>? = null
    var connection: HttpURLConnection? = null
  }

  companion object {
    const val NAME = "ConchUpdates"
    private const val PREFERENCES = "conch_updates"
    private const val RELEASES_URL = "https://api.github.com/repos/njdaniel/conch/releases?per_page=20"
    private const val MAX_BYTES = 256 * 1024
    private const val MAX_TIMEOUT_MS = 15_000
    private const val FETCH_ERROR = "E_UPDATE_FETCH"
    private const val TIMED_OUT = "Release check timed out"
    private const val CANCELLED = "Release check cancelled"

    private val io = Executors.newCachedThreadPool { task -> Thread(task, "conch-updates-http").apply { isDaemon = true } }
    private val watchdog = ScheduledThreadPoolExecutor(1) { task ->
      Thread(task, "conch-updates-deadline").apply { isDaemon = true }
    }.apply { removeOnCancelPolicy = true }
    private val preferenceWriter = Executors.newSingleThreadExecutor { task ->
      Thread(task, "conch-updates-preferences").apply { isDaemon = true }
    }

    private fun positiveInt(value: Double): Int? {
      val number = value.toInt()
      return number.takeIf { it > 0 && it.toDouble() == value }
    }
  }
}
