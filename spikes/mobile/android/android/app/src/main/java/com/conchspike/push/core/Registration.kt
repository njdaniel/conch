package com.conchspike.push.core

import java.net.URI
import java.net.URISyntaxException
import java.util.Base64

// The registration lifecycle with conchd (#2866; docs/design/mobile-
// notifications.md §5.3, §5.4): the requests the app makes to the push routes
// that the browser's Web Push already uses, and how it reads their answers.
//
//   GET    /v1/push/config                 is webpush on; the VAPID key
//   POST   /v1/push/registrations          a new endpoint
//   PUT    /v1/push/registrations/{id}     the endpoint changed (rotation)
//   GET    /v1/push/registrations/mine     does the server still hold ours
//   DELETE /v1/push/registrations/{id}     sign-out, or notifications off
//
// A UnifiedPush endpoint takes RFC 8030/8291 Web Push, so the registration is
// a webpush one: the endpoint the distributor gave and the connector's own
// key pair (pkg/schema CreatePushRegistrationRequestV1).

// pkg/schema: MaxPushEndpointBytes, PushP256DHBytes, PushAuthBytes,
// PushTargetFingerprintLength.
const val MAX_ENDPOINT_BYTES = 1000
const val P256DH_BYTES = 65
const val AUTH_BYTES = 16
const val FINGERPRINT_LENGTH = 16

data class PushConfig(val webpush: Boolean, val vapid: String?)

data class Registered(val id: String, val fingerprint: String)

// validEndpoint is the form check pkg/schema makes (an absolute https URL with
// a host, no userinfo, no fragment, printable ASCII within the bound), made
// before anything is sent: an endpoint that fails it is never sent.
fun validEndpoint(endpoint: String): Boolean {
  if (endpoint.isEmpty() || endpoint.length > MAX_ENDPOINT_BYTES) return false
  if (endpoint.any { it <= ' ' || it > '~' }) return false
  if ('#' in endpoint) return false
  val u =
    try {
      URI(endpoint)
    } catch (e: URISyntaxException) {
      return false
    }
  return u.scheme == "https" && !u.isOpaque && !u.host.isNullOrEmpty() && u.rawUserInfo == null
}

private fun decodedSize(s: String): Int? {
  val body = s.trimEnd('=')
  if (body.isEmpty() || body.any { !(it in 'A'..'Z' || it in 'a'..'z' || it in '0'..'9' || it == '-' || it == '_') }) return null
  return try {
    Base64.getUrlDecoder().decode(body).size
  } catch (e: IllegalArgumentException) {
    null
  }
}

// validKeys checks the connector's public key and auth secret have the sizes
// the server requires. (The server also checks the point is on the curve.)
fun validKeys(p256dh: String, auth: String): Boolean {
  val raw =
    try {
      Base64.getUrlDecoder().decode(p256dh.trimEnd('='))
    } catch (e: IllegalArgumentException) {
      return false
    }
  return raw.size == P256DH_BYTES && raw[0] == 4.toByte() && decodedSize(auth) == AUTH_BYTES
}

// registrationBody is a CreatePushRegistrationRequestV1 (and, the same fields,
// an UpdatePushRegistrationRequestV1) for an Android webpush registration.
fun registrationBody(app: String, endpoint: String, p256dh: String, auth: String): String =
  Json.obj(
    "transport" to "webpush",
    "platform" to "android",
    "app" to app,
    "endpoint" to endpoint,
    "p256dh" to p256dh.trimEnd('='),
    "auth" to auth.trimEnd('='),
  )

private val HEX = Regex("[0-9a-f]{$FINGERPRINT_LENGTH}")

// parseRegistration reads a PushRegistrationV1: the id and fingerprint the
// app keeps. Null for anything else, a non-webpush or non-android one
// included.
fun parseRegistration(body: String): Registered? {
  val o = Json.parse(body) as? JObj ?: return null
  return readRegistration(o)
}

private fun readRegistration(o: JObj): Registered? {
  val id = o.str("id") ?: return null
  val fp = o.str("target_fingerprint") ?: return null
  if (!validRegistrationId(id) || !HEX.matches(fp)) return null
  if (o.str("transport") != "webpush" || o.str("platform") != "android") return null
  return Registered(id, fp)
}

// parseOwnRegistrations reads ListOwnPushRegistrationsResponseV1: the
// registrations the calling credential holds. Null when it is not one.
fun parseOwnRegistrations(body: String): List<Registered>? {
  val o = Json.parse(body) as? JObj ?: return null
  val items = o.arr("registrations")?.items ?: return null
  return items.mapNotNull { (it as? JObj)?.let(::readRegistration) }
}

private val VAPID = Regex("[A-Za-z0-9_-]{87}")

// parseConfig reads PushConfigV1. webpush is on only when it is listed and a
// well-formed VAPID key (87 base64url characters: a 65-byte point) comes
// with it, which is what the connector requires.
fun parseConfig(body: String): PushConfig? {
  val o = Json.parse(body) as? JObj ?: return null
  val transports = o.arr("transports")?.items ?: return null
  val listed = transports.any { (it as? JStr)?.value == "webpush" }
  val vapid = o.str("vapid_public_key")
  return if (listed && vapid != null && VAPID.matches(vapid)) PushConfig(true, vapid) else PushConfig(false, null)
}

// What the app does with an answer from a registration route.
enum class Answer {
  OK,
  // 404 push_registration_not_found on a PUT or DELETE: the server no longer
  // holds that id (it ended); a PUT becomes a POST.
  GONE,
  // 401: the credential is dead; the profile is signed out.
  SIGNED_OUT,
  // Refused for good (push off, the endpoint refused, too many, a 4xx):
  // nothing is retried until something changes.
  REFUSED,
  // No answer, a 5xx or 429: the next launch or endpoint tries again.
  RETRY,
}

fun answerOf(status: Int?, code: String?): Answer =
  when {
    status == null -> Answer.RETRY
    status in 200..299 -> Answer.OK
    status == 401 -> Answer.SIGNED_OUT
    status == 404 && code == "push_registration_not_found" -> Answer.GONE
    status == 429 || status >= 500 -> Answer.RETRY
    else -> Answer.REFUSED
  }

// errorCode reads Error.code from a refusal, or null.
fun errorCode(body: String?): String? {
  if (body == null) return null
  val o = Json.parse(body) as? JObj ?: return null
  return o.str("code")
}

// What onNewEndpoint does: replace the target of the registration the app
// holds (the endpoint rotated), or create one.
sealed interface EndpointStep {
  data class Put(val id: String) : EndpointStep

  object Post : EndpointStep
}

fun endpointStep(held: String?): EndpointStep = if (held != null && validRegistrationId(held)) EndpointStep.Put(held) else EndpointStep.Post

// originOk: the server a stored profile names must be https, or plain http
// only in a debuggable build (the development profile; the release build
// refuses cleartext anyway). No path, query, userinfo or fragment.
fun originOk(origin: String, debuggable: Boolean): Boolean {
  val u =
    try {
      URI(origin)
    } catch (e: URISyntaxException) {
      return false
    }
  val schemeOk = u.scheme == "https" || (debuggable && u.scheme == "http")
  return schemeOk && !u.host.isNullOrEmpty() && u.rawUserInfo == null && (u.rawPath.isNullOrEmpty()) &&
    u.rawQuery == null && u.rawFragment == null
}

// Only a member's sign-in is ever kept for notifications (#2866 security
// review): an operator's approvals go through ntfy (ADR-000 D7), and an
// operator's or agent's bearer is never persisted on a phone. The role is
// from a fresh whoami; a missing one is refused.
fun mayKeep(role: String?): Boolean = role == "member"

// associatedData binds the encrypted bearer to the server and account it was
// stored for: a stored record whose origin or principal was edited no longer
// decrypts.
fun associatedData(origin: String, principalId: Long): ByteArray =
  "conch.push.bearer\n$origin\n$principalId".toByteArray(Charsets.UTF_8)

// staleTags: of the notification tags shown for a profile, those of channels
// no longer in the fresh channel list (§4.5: reconcile on open). A direct
// message's tag is left alone (it has no channel), and another profile's is
// not this profile's to touch.
fun staleTags(tags: List<String>, profileKey: String, visibleChannels: Set<Long>): List<String> =
  tags.filter { tag ->
    val parts = tag.split('|')
    parts.size == 3 && parts[0] == profileKey && parts[1].startsWith("c") &&
      parts[1].substring(1).toLongOrNull()?.let { it !in visibleChannels } == true
  }

// refusedRegistrationId: the registration id of a kept record PushStore
// refuses (unreadable bearer, no member role, a missing field), when the
// record still names a well-formed one, so it is tombstoned as the record is
// deleted; null otherwise. Nothing else of a refused record is trusted.
fun refusedRegistrationId(raw: String): String? {
  val o = Json.parse(raw) as? JObj ?: return null
  return o.str("registration_id")?.takeIf(::validRegistrationId)
}
