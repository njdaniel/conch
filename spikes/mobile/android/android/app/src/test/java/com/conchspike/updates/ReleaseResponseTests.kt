package com.conchspike.updates

import java.io.ByteArrayInputStream
import java.io.IOException
import java.net.SocketTimeoutException
import java.nio.charset.CharacterCodingException

internal fun releaseResponseCases(case: (String, () -> Unit) -> Unit) {
  case("updates: accepts HTTP 200 and rejects redirects and other statuses") {
    checkReleaseResponse(200, -1, 4)
    checkReleaseResponse(200, 4, 4)
    for (status in listOf(204, 300, 301, 302, 303, 304, 307, 308, 399, 403, 500)) {
      check(runCatching { checkReleaseResponse(status, -1, 4) }.exceptionOrNull() is IOException) { "HTTP $status" }
    }
    check(runCatching { checkReleaseResponse(200, 5, 4) }.exceptionOrNull() is IOException)
  }

  case("updates: the body limit counts UTF-8 bytes and accepts an exact fit") {
    for ((text, limit) in listOf("" to 1, "[]" to 4, "é" to 2, "🦀" to 4)) {
      check(readReleaseBody(text.byteInputStream(), limit) {} == text)
    }
    val input = "éxyz".byteInputStream()
    check(runCatching { readReleaseBody(input, 2) {} }.exceptionOrNull() is IOException)
    check(input.available() == 2) { "The reader consumed more than the overflow probe" }
  }

  case("updates: rejects malformed UTF-8") {
    val input = ByteArrayInputStream(byteArrayOf(0xff.toByte()))
    check(runCatching { readReleaseBody(input, 4) {} }.exceptionOrNull() is CharacterCodingException)
  }

  case("updates: the remaining deadline rounds up and bounds the EOF probe") {
    check(remainingReleaseMillis(2_000_001, 0) == 3)
    check(remainingReleaseMillis(2_000_001, 2_000_000) == 1)
    val input = "[]x".byteInputStream()
    var now = 0L
    val result = runCatching {
      readReleaseBody(input, 2) {
        remainingReleaseMillis(1, now)
        now++
      }
    }
    check(result.exceptionOrNull() is SocketTimeoutException)
    check(input.available() == 1) { "The reader probed for EOF after the deadline" }
  }
}
