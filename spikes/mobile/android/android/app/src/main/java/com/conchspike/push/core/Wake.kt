package com.conchspike.push.core

import java.nio.ByteBuffer
import java.nio.charset.CharacterCodingException
import java.nio.charset.CodingErrorAction
import java.nio.charset.StandardCharsets
import java.util.Base64

// The wake (#2866; docs/design/mobile-notifications.md §4.1, §4.3 step 1,
// §5.2): what a UnifiedPush message may make the app do, and nothing more.
//
// A push is never chat content. Its whole body is conch.push_wake.v1,
// {"schema":"conch.push_wake.v1","registration":"<id>"} (pkg/schema/push.go
// PushWakeV1), and the only thing read from it is the registration id, which
// is a label, not an authenticator. The app recognises the id as one of its
// own (a live profile's, or a tombstone's) and then fetches what is new with
// each live profile's own credential. An id it does not know is dropped:
// nothing is shown and no server is contacted. Anything else in the body (a
// text, a channel, a URL, a kind) is a forged or tampered wake, and the whole
// wake is dropped.

const val WAKE_SCHEMA = "conch.push_wake.v1"

// The largest wake read. A real one is about 90 bytes; UnifiedPush's own
// message bound is 4096.
const val MAX_WAKE_BYTES = 1024

// pkg/schema: MinPushRegistrationIDBytes, MaxPushRegistrationIDLength.
const val MIN_REGISTRATION_ID_BYTES = 16
const val MAX_REGISTRATION_ID_LENGTH = 86

// How long a retired registration id is still recognised (§5.2): the longest
// a push service may hold a wake sent before the retirement.
const val TOMBSTONE_MS = 30L * 24 * 60 * 60 * 1000

// At most this many tombstones are kept; the oldest go first.
const val MAX_TOMBSTONES = 32

private val BASE64URL = Regex("[A-Za-z0-9_-]+")

// validRegistrationId is pkg/schema's ValidatePushRegistrationID: unpadded
// base64url, at most 86 characters, decoding to at least 16 bytes.
fun validRegistrationId(id: String): Boolean {
  if (id.isEmpty() || id.length > MAX_REGISTRATION_ID_LENGTH || !BASE64URL.matches(id)) return false
  // A length of 1 mod 4 is never base64.
  if (id.length % 4 == 1) return false
  val raw =
    try {
      Base64.getUrlDecoder().decode(id)
    } catch (e: IllegalArgumentException) {
      return false
    }
  // The decoder ignores the unused low bits of the last character; the
  // server's strict decoder does not, so neither does this one.
  if (Base64.getUrlEncoder().withoutPadding().encodeToString(raw) != id) return false
  return raw.size >= MIN_REGISTRATION_ID_BYTES
}

// parseWake answers the registration id a push names, or null when the push is
// anything but a well-formed wake: not decrypted by the connector (it was not
// encrypted to this app's Web Push keys, so conchd did not send it), too long,
// not UTF-8, not JSON, another schema, an extra field, or a malformed id.
fun parseWake(content: ByteArray, decrypted: Boolean): String? {
  if (!decrypted) return null
  if (content.isEmpty() || content.size > MAX_WAKE_BYTES) return null
  val text =
    try {
      StandardCharsets.UTF_8.newDecoder()
        .onMalformedInput(CodingErrorAction.REPORT)
        .onUnmappableCharacter(CodingErrorAction.REPORT)
        .decode(ByteBuffer.wrap(content))
        .toString()
    } catch (e: CharacterCodingException) {
      return null
    }
  val doc = Json.parse(text) as? JObj ?: return null
  // Exactly the two fields: nothing may be added to a wake (PushWakeV1).
  if (doc.fields.keys != setOf("schema", "registration")) return null
  if (doc.str("schema") != WAKE_SCHEMA) return null
  val id = doc.str("registration") ?: return null
  return if (validRegistrationId(id)) id else null
}

data class Tombstone(val id: String, val retiredAtMs: Long)

enum class Recognition {
  // The id of a live profile's registration: sweep every live profile.
  LIVE,
  // The id of a registration this phone retired within TOMBSTONE_MS: sweep
  // every live profile (a collapsed wake may have been another server's).
  TOMBSTONE,
  // Not ours: drop it, show nothing, contact no server.
  UNKNOWN,
}

// recognise decides what a wake's id is to this phone. The lookup is local.
fun recognise(id: String, live: Collection<String>, tombstones: List<Tombstone>, nowMs: Long): Recognition =
  when {
    id in live -> Recognition.LIVE
    tombstones.any { it.id == id && nowMs - it.retiredAtMs in 0 until TOMBSTONE_MS } -> Recognition.TOMBSTONE
    else -> Recognition.UNKNOWN
  }

// pruned drops tombstones older than TOMBSTONE_MS (or dated in the future,
// which a clock change could leave), then keeps the newest MAX_TOMBSTONES.
fun pruned(tombstones: List<Tombstone>, nowMs: Long): List<Tombstone> =
  tombstones
    .filter { nowMs - it.retiredAtMs in 0 until TOMBSTONE_MS }
    .sortedByDescending { it.retiredAtMs }
    .take(MAX_TOMBSTONES)

// retired adds a retired id to the tombstones, pruned.
fun retired(tombstones: List<Tombstone>, id: String?, nowMs: Long): List<Tombstone> {
  if (id == null || !validRegistrationId(id)) return pruned(tombstones, nowMs)
  return pruned(tombstones.filter { it.id != id } + Tombstone(id, nowMs), nowMs)
}
