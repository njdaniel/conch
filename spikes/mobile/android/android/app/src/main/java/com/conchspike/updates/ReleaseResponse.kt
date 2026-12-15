package com.conchspike.updates

import java.io.ByteArrayOutputStream
import java.io.IOException
import java.io.InputStream
import java.net.HttpURLConnection
import java.net.SocketTimeoutException
import java.nio.ByteBuffer
import java.util.concurrent.TimeUnit

internal fun checkReleaseResponse(status: Int, contentLength: Long, maxBytes: Int) {
  if (status != HttpURLConnection.HTTP_OK) throw IOException("Release check returned HTTP $status")
  if (contentLength > maxBytes) throw IOException("Release response exceeds the size limit")
}

internal fun readReleaseBody(input: InputStream, maxBytes: Int, checkDeadline: () -> Unit): String {
  val buffer = ByteArray(minOf(maxBytes, 8192))
  val body = ByteArrayOutputStream(buffer.size)
  while (body.size() < maxBytes) {
    checkDeadline()
    val count = input.read(buffer, 0, minOf(buffer.size, maxBytes - body.size()))
    if (count == -1) return decodeReleaseBody(body)
    body.write(buffer, 0, count)
  }

  // One EOF probe distinguishes a body that fits exactly from overflow.
  checkDeadline()
  if (input.read() != -1) throw IOException("Release response exceeds the size limit")
  return decodeReleaseBody(body)
}

private fun decodeReleaseBody(body: ByteArrayOutputStream): String =
  Charsets.UTF_8.newDecoder().decode(ByteBuffer.wrap(body.toByteArray())).toString()

internal fun remainingReleaseMillis(deadlineNanos: Long, nowNanos: Long): Int {
  val remaining = deadlineNanos - nowNanos
  if (remaining <= 0) throw SocketTimeoutException("Release check timed out")
  // Round up because HttpURLConnection interprets a zero timeout as unlimited.
  return (TimeUnit.NANOSECONDS.toMillis(remaining - 1) + 1).toInt()
}
