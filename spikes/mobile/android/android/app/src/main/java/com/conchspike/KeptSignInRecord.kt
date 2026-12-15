package com.conchspike

import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.DataInputStream
import java.io.DataOutputStream
import java.io.IOException
import javax.crypto.Cipher

/**
 * The sealed record of a kept operator sign-in (ADR-012, phone amendment,
 * items 4 and 6), as bytes. Plain Kotlin and javax.crypto only, with no
 * Android class, so the module test (src/test) runs it on the JVM with a
 * software key, independent of the build-variant gate.
 *
 * Input: an AES-GCM [Cipher] that the caller has initialised (in the app,
 * with the Keystore key, unlocked by the BiometricPrompt the cipher was
 * handed to) and the record to seal, or the sealed bytes to open.
 * Output: the sealed bytes, or the opened record.
 * Owns: the byte layout and the binding of the server's origin and the
 * principal id to the bearer. It owns no key and no file.
 *
 * Layout: the magic "CKS1", the IV's length (one byte), the IV, then the
 * AES-GCM ciphertext of origin, principal and bearer. The associated data is
 * the magic, so a record of another layout or version never opens as this
 * one. The origin and the principal are inside the ciphertext, so they are
 * authenticated with the bearer: a record cannot be moved to another server
 * or person without failing to open.
 */
object KeptSignInRecord {
  private val MAGIC = byteArrayOf('C'.code.toByte(), 'K'.code.toByte(), 'S'.code.toByte(), '1'.code.toByte())
  // GCM's tag, in bits: the Keystore's default and the most it allows.
  const val TAG_BITS = 128
  // The bearer, origin and record sizes this ever handles; anything larger is
  // not a record of ours.
  private const val MAX_FIELD = 4096
  private const val MAX_IV = 32

  /** The opened record. Its toString never shows the bearer or the origin. */
  class Kept(val origin: String, val principal: Long, val bearer: String) {
    override fun toString(): String = "Kept(principal=$principal)"
  }

  /** A record that is not ours, or was changed: it can never open. */
  class Unreadable(message: String) : Exception(message)

  /**
   * Whether an origin may hold a kept sign-in: https, a host and an optional
   * port, nothing after it (item 4). The app passes the origin it signed in
   * to, without a trailing slash.
   */
  fun keepableOrigin(origin: String): Boolean = ORIGIN.matches(origin)

  // The same rule as keepableOrigin in src/logic/kept.ts.
  private val ORIGIN = Regex("^https://[a-z0-9.\\-\\[\\]:]+$", RegexOption.IGNORE_CASE)

  /**
   * Seals [record] with [cipher], which must be an AES/GCM/NoPadding cipher
   * initialised to encrypt (the cipher chooses the IV). Refuses an origin that
   * may not be kept, a principal that is not an id and an empty bearer.
   */
  fun seal(cipher: Cipher, record: Kept): ByteArray {
    require(keepableOrigin(record.origin)) { "the origin may not hold a kept sign-in" }
    require(record.principal > 0) { "the principal is not an id" }
    require(record.bearer.isNotEmpty()) { "no bearer" }
    val plain = ByteArrayOutputStream()
    DataOutputStream(plain).use { out ->
      out.writeUTF(record.origin)
      out.writeLong(record.principal)
      out.writeUTF(record.bearer)
    }
    val bytes = plain.toByteArray()
    try {
      cipher.updateAAD(MAGIC)
      val sealed = cipher.doFinal(bytes)
      val iv = cipher.iv ?: throw IllegalStateException("the cipher chose no IV")
      check(iv.size in 1..MAX_IV) { "unexpected IV length" }
      return MAGIC + byteArrayOf(iv.size.toByte()) + iv + sealed
    } finally {
      bytes.fill(0)
    }
  }

  /** The IV a sealed record names, to initialise the cipher that opens it. */
  fun iv(sealed: ByteArray): ByteArray {
    if (sealed.size < MAGIC.size + 1 || !sealed.copyOfRange(0, MAGIC.size).contentEquals(MAGIC)) {
      throw Unreadable("not a kept sign-in record")
    }
    val length = sealed[MAGIC.size].toInt() and 0xff
    val start = MAGIC.size + 1
    if (length == 0 || length > MAX_IV || sealed.size < start + length + TAG_BITS / 8) {
      throw Unreadable("a kept sign-in record of the wrong size")
    }
    return sealed.copyOfRange(start, start + length)
  }

  /**
   * Opens [sealed] with [cipher], initialised to decrypt with the IV from
   * [iv]. A record that was changed, or sealed with another key, throws
   * [Unreadable] (javax.crypto's AEADBadTagException is a cause, never a
   * message with the record's bytes in it).
   */
  fun open(cipher: Cipher, sealed: ByteArray): Kept {
    val iv = iv(sealed)
    val start = MAGIC.size + 1 + iv.size
    val bytes = try {
      cipher.updateAAD(MAGIC)
      cipher.doFinal(sealed, start, sealed.size - start)
    } catch (e: javax.crypto.AEADBadTagException) {
      throw Unreadable("the kept sign-in record does not open with this key")
    }
    try {
      if (bytes.size > 3 * MAX_FIELD) throw Unreadable("a kept sign-in record of the wrong size")
      val kept = DataInputStream(ByteArrayInputStream(bytes)).use { input ->
        val origin = input.readUTF()
        val principal = input.readLong()
        val bearer = input.readUTF()
        if (input.read() != -1) throw Unreadable("a kept sign-in record with trailing bytes")
        Kept(origin, principal, bearer)
      }
      if (!keepableOrigin(kept.origin) || kept.principal <= 0 || kept.bearer.isEmpty()) {
        throw Unreadable("a kept sign-in record with a field out of range")
      }
      return kept
    } catch (e: IOException) {
      throw Unreadable("a kept sign-in record that does not parse")
    } finally {
      bytes.fill(0)
    }
  }
}
