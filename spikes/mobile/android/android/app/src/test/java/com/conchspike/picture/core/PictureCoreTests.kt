package com.conchspike.picture.core

import java.io.ByteArrayInputStream
import java.io.InputStream
import kotlin.system.exitProcess

// The tests of the picture rules (#3334), with their own main as the push
// core's have: ./gradlew pictureCoreTest.

private var passed = 0
private var failures = 0

private fun <T> eq(name: String, want: T, got: T) {
  if (want == got) passed++
  else {
    failures++
    println("FAIL $name: want $want, got $got")
  }
}

private fun bytes(vararg v: Int) = ByteArray(v.size) { v[it].toByte() }

// A JPEG's beginning: the markers before the first scan's data.
private fun segment(marker: Int, vararg body: Int) = bytes(0xff, marker, (body.size + 2) shr 8, (body.size + 2) and 0xff, *body)
private fun frame(marker: Int, components: Int, bits: Int = 8) = segment(marker, bits, 0x2f, 0xd0, 0x3f, 0xc0, components, *IntArray(components * 3))
private fun scan(components: Int) = segment(0xda, components, *IntArray(components * 2 + 3))
private val start = bytes(0xff, 0xd8)
private val app = segment(0xe1, 1, 2, 3)

// Gives a few bytes at a time and counts them; endless when it has no end.
private class Slow(private val size: Int) : InputStream() {
  var given = 0
  override fun read(): Int = throw UnsupportedOperationException()
  override fun read(b: ByteArray, off: Int, len: Int): Int {
    if (given == size) return -1
    val n = minOf(len, 1000, size - given)
    given += n
    return n
  }
}

fun main() {
  for (type in listOf("image/jpeg", "image/svg+xml", "image/vnd.adobe.photoshop", "image/x-icon")) eq("type $type", type, imageTypeOf(type))
  for (type in listOf(null, "", "image/", "image/*", "text/plain", "image/png\r\nX-Other: 1", "image/png\n", "\nimage/png", "image/png; a=b", "image/pn g", "image/" + "a".repeat(65), "image/pñg", "Ximage/png")) {
    eq("type ${type?.replace("\n", "\\n")}", null, imageTypeOf(type))
  }

  for ((authority, want) in listOf(
    "com.example" to true, "com.example.files" to true, "10@com.example.files" to true, "a@b@com.example" to true,
    "com.example.files@other" to false, "com.example2.files" to false, "media" to false, "0@media" to false, "" to false, null to false,
  )) eq("own $authority", want, isOwn(authority, "com.example"))

  val some = ByteArray(5000) { it.toByte() }
  for (expected in listOf(-1L, 0L, 10L, 5000L, 9000L, 999_999L, Long.MAX_VALUE)) {
    eq("read whole, told $expected", true, some.contentEquals(readUpTo(ByteArrayInputStream(some), 10_000, expected)))
    eq("read exactly the most, told $expected", true, some.contentEquals(readUpTo(ByteArrayInputStream(some), 5000, expected)))
    eq("read one too many, told $expected", null, readUpTo(ByteArrayInputStream(some), 4999, expected))
  }
  eq("read nothing", 0, readUpTo(ByteArrayInputStream(ByteArray(0)), 10, -1)?.size)
  val endless = Slow(Int.MAX_VALUE)
  eq("an endless stream", null, readUpTo(endless, 300_000, -1))
  eq("an endless stream is left at one byte more", 300_001, endless.given)
  eq("slow and large", 250_000, readUpTo(Slow(250_000), 300_000, 7)?.size)

  val ordinary = start + app + segment(0xdb, 0) + frame(0xc0, 3) + segment(0xc4, 0) + scan(3)
  for ((name, jpeg, want) in listOf(
    Triple("ordinary", ordinary, true),
    Triple("grey", start + frame(0xc0, 1) + scan(1), true),
    Triple("extended sequential", start + frame(0xc1, 3) + scan(3), true),
    Triple("fill bytes", start + bytes(0xff, 0xff) + frame(0xc0, 3) + scan(3), true),
    Triple("progressive", start + app + frame(0xc2, 3) + scan(3), false),
    Triple("arithmetic", start + frame(0xc9, 3) + scan(3), false),
    Triple("a scan for each component", start + frame(0xc0, 3) + scan(1), false),
    Triple("two frames", start + frame(0xc0, 3) + frame(0xc0, 1) + scan(1), false),
    Triple("twelve bits", start + frame(0xc1, 3, 12) + scan(3), false),
    Triple("no frame", start + app + scan(3), false),
    Triple("cut off", ordinary.copyOf(ordinary.size - 10), false),
    Triple("cut off in a length", start + bytes(0xff, 0xe1, 0), false),
    Triple("a length of nothing", start + bytes(0xff, 0xe1, 0, 0) + frame(0xc0, 3) + scan(3), false),
    Triple("not a JPEG", bytes(0x89, 0x50, 0x4e, 0x47), false),
    Triple("empty", ByteArray(0), false),
  )) eq("rows: $name", want, readByRows(jpeg))

  val progressive = start + frame(0xc2, 3) + scan(3)
  for ((name, want, got) in listOf(
    Triple("a 50 MP photo of any format", true, mayDraw("image/heif", 8160, 6144, some)),
    Triple("a 108 MP photo", true, mayDraw("image/jpeg", 12000, 9000, ordinary)),
    Triple("a 200 MP photo", true, mayDraw("image/jpeg", 16320, 12240, ordinary)),
    Triple("a 108 MP HEIF", false, mayDraw("image/heif", 12000, 9000, some)),
    Triple("a 108 MP progressive JPEG", false, mayDraw("image/jpeg", 12000, 9000, progressive)),
    Triple("a 12 MP progressive JPEG", true, mayDraw("image/jpeg", 4000, 3000, progressive)),
    Triple("a JPEG as large as they get", false, mayDraw("image/jpeg", 65500, 65500, ordinary)),
    Triple("a JPEG's bytes under another type", false, mayDraw("image/png", 16320, 12240, ordinary)),
    Triple("the PNG of the review", false, mayDraw("image/png", 30000, 30000, some)),
    Triple("a product past 32 bits", false, mayDraw("image/png", 65536, 65536, some)),
    Triple("a camera's raw file", false, mayDraw("image/x-adobe-dng", 100, 100, some)),
    Triple("no size", false, mayDraw("image/png", 0, 5, some)),
  )) eq("draw: $name", want, got)

  println("picture core: $passed passed, $failures failed")
  if (failures > 0) exitProcess(1)
}
