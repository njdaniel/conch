package com.conchspike.picture.core

import java.io.InputStream

// The rules for pictures the app did not make itself (#3334): one that another
// app handed over, and one that the other person sent. Pure Kotlin, so its
// tests run on the build machine (./gradlew pictureCoreTest).

// The type goes into a header of the signed-in upload, so it is taken only
// when it is a plain image type. matchEntire, since a line break after it
// would pass find.
private val imageType = Regex("image/[A-Za-z0-9.+-]{1,64}")

fun imageTypeOf(type: String?): String? = type?.takeIf { imageType.matchEntire(it) != null }

// Whether an address belongs to this app: its own providers are named after
// it. An authority can carry a user before the last "@" (content://10@name),
// which Android takes off again when it opens the address.
fun isOwn(authority: String?, app: String): Boolean {
  val name = authority?.substringAfterLast('@') ?: return false
  return name == app || name.startsWith("$app.")
}

// readUpTo reads the whole stream, or answers null as soon as it holds more
// than max bytes. expected is what the other app says it holds, which is only
// good for choosing the first buffer.
fun readUpTo(stream: InputStream, max: Int, expected: Long): ByteArray? {
  var bytes = ByteArray(if (expected in 0..max) expected.toInt() + 1 else minOf(64 * 1024, max + 1))
  var held = 0
  while (true) {
    if (held == bytes.size) {
      if (held > max) return null
      bytes = bytes.copyOf(minOf(held.toLong() * 2, max + 1L).toInt())
    }
    val n = stream.read(bytes, held, bytes.size - held)
    if (n < 0) return if (held > max) null else bytes.copyOf(held)
    held += n
  }
}

// The most pixels of a picture that a decoder may hold in full: about 200 MB
// at four bytes each, and twice that for the pictures it decodes at eight, for
// a moment. Whole photos of 50 megapixels fit (8160 x 6144).
const val MAX_PIXELS = 52_000_000L

// The most pixels of a JPEG that is read row by row: a phone's 200 megapixels
// (16320 x 12240).
const val MAX_ROWS_PIXELS = 205_000_000L

// The formats the small copies are made of. Camera raw files are left out:
// what their decoder needs has nothing to do with the size asked of it.
private val drawable = setOf("image/jpeg", "image/png", "image/gif", "image/webp", "image/heif", "image/heic", "image/avif", "image/bmp")

// mayDraw is whether a picture may be decoded, from what its header says.
// Asking the decoder for a small copy does not bound its memory: an interlaced
// PNG, a lossless WebP, a HEIF and a progressive JPEG are first held whole. An
// ordinary JPEG is not, and it is what the largest cameras write.
fun mayDraw(type: String, width: Int, height: Int, bytes: ByteArray): Boolean {
  val pixels = width.toLong() * height
  if (width < 1 || height < 1 || type !in drawable) return false
  return pixels <= MAX_PIXELS || (type == "image/jpeg" && pixels <= MAX_ROWS_PIXELS && readByRows(bytes))
}

// readByRows is whether a JPEG's decoder needs only a few rows at a time: a
// sequential, Huffman-coded frame of eight bits whose first scan has all its
// components. Any other (progressive, or one scan for each component) makes
// the decoder hold the coefficients of the whole picture. Anything unexpected
// before the first scan is a no.
fun readByRows(jpeg: ByteArray): Boolean {
  fun at(i: Int) = if (i < jpeg.size) jpeg[i].toInt() and 0xff else -1
  if (at(0) != 0xff || at(1) != 0xd8) return false
  var i = 2
  var components = 0
  while (true) {
    if (at(i) != 0xff) return false
    // Any number of fill bytes may stand before a marker.
    while (at(i + 1) == 0xff) i++
    val marker = at(i + 1)
    val length = (at(i + 2) shl 8) or at(i + 3)
    if (at(i + 3) < 0 || length < 2) return false
    when (marker) {
      // The frame: sequential, one only.
      0xc0, 0xc1 -> {
        if (components != 0 || at(i + 4) != 8) return false
        components = at(i + 9)
        if (components < 1) return false
      }
      // The first scan.
      0xda -> return components != 0 && at(i + 4) == components
      // Tables, a restart interval, a comment, and what programs add.
      0xc4, 0xdb, 0xdd, 0xfe, in 0xe0..0xef -> Unit
      else -> return false
    }
    i += 2 + length
  }
}
