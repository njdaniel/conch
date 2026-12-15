package com.conchspike.push

import java.io.ByteArrayOutputStream
import java.io.IOException
import java.net.HttpURLConnection
import java.net.URL
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit

// The push path's HTTP (#2866): the few conchd routes the native side calls
// when JavaScript may not be running (a wake, a new endpoint). Platform
// HttpURLConnection, no library.
//
// - The bearer goes in the Authorization header only, never a URL or a log.
// - Redirects are not followed: a redirect could carry the header to another
//   host. Caches are off.
// - Answers are read up to MAX_BODY bytes; anything longer is no answer.
// - Each request has an overall deadline (DEADLINE_MS), past which its
//   connection is closed: the connect and read timeouts bound each wait, not
//   a server that trickles bytes.
// - The origin was checked when it was stored (originOk): https, or plain
//   http in a debuggable build only; the release build also refuses
//   cleartext in its manifest.

data class HttpReply(val status: Int, val body: String?)

object ConchHttp {
  private const val TIMEOUT_MS = 10_000
  private const val MAX_BODY = 256 * 1024
  private const val DEADLINE_MS = 15_000L

  private val watchdog =
    Executors.newSingleThreadScheduledExecutor { r -> Thread(r, "conch-http-deadline").apply { isDaemon = true } }

  // call answers the status and body, or null when there was no answer.
  fun call(origin: String, method: String, path: String, bearer: String, body: String? = null): HttpReply? {
    val conn =
      try {
        URL(origin + path).openConnection() as HttpURLConnection
      } catch (e: IOException) {
        return null
      }
    val deadline = watchdog.schedule({ conn.disconnect() }, DEADLINE_MS, TimeUnit.MILLISECONDS)
    return try {
      conn.instanceFollowRedirects = false
      conn.useCaches = false
      conn.connectTimeout = TIMEOUT_MS
      conn.readTimeout = TIMEOUT_MS
      conn.requestMethod = method
      conn.setRequestProperty("Accept", "application/json")
      conn.setRequestProperty("Authorization", "Bearer $bearer")
      conn.setRequestProperty("Cache-Control", "no-store")
      if (body != null) {
        val bytes = body.toByteArray(Charsets.UTF_8)
        conn.doOutput = true
        conn.setRequestProperty("Content-Type", "application/json")
        conn.setFixedLengthStreamingMode(bytes.size)
        conn.outputStream.use { it.write(bytes) }
      }
      val status = conn.responseCode
      val stream = if (status >= 400) conn.errorStream else conn.inputStream
      HttpReply(status, stream?.use { read(it) })
    } catch (e: IOException) {
      null
    } catch (e: RuntimeException) {
      // A connection closed by the deadline can surface as either.
      null
    } finally {
      deadline.cancel(false)
      conn.disconnect()
    }
  }

  private fun read(input: java.io.InputStream): String? {
    val out = ByteArrayOutputStream()
    val buf = ByteArray(8192)
    var total = 0
    while (true) {
      val n = input.read(buf)
      if (n < 0) break
      total += n
      if (total > MAX_BODY) return null
      out.write(buf, 0, n)
    }
    return out.toString("UTF-8")
  }
}
