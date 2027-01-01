package com.conchspike.push

import android.content.Context
import android.content.SharedPreferences
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import android.util.Base64
import com.conchspike.push.core.JArr
import com.conchspike.push.core.JObj
import com.conchspike.push.core.Json
import com.conchspike.push.core.RawJson
import com.conchspike.push.core.SeenCall
import com.conchspike.push.core.Shown
import com.conchspike.push.core.Told
import com.conchspike.push.core.Tombstone
import com.conchspike.push.core.arr
import com.conchspike.push.core.associatedData
import com.conchspike.push.core.bool
import com.conchspike.push.core.isFresh
import com.conchspike.push.core.keptTaps
import com.conchspike.push.core.long
import com.conchspike.push.core.mayKeep
import com.conchspike.push.core.obj
import com.conchspike.push.core.pruned
import com.conchspike.push.core.readSeen
import com.conchspike.push.core.readTold
import com.conchspike.push.core.refusedRegistrationId
import com.conchspike.push.core.retired
import com.conchspike.push.core.seenJson
import com.conchspike.push.core.str
import com.conchspike.push.core.toldJson
import java.security.KeyStore
import java.security.SecureRandom
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

// What the push path keeps on the phone (#2866). Notifications need the app to
// fetch the feed when it is woken with nothing running, so while they are on
// the sign-in is kept: the bearer encrypted with an AES-GCM key that lives in
// the Android Keystore and never leaves it (docs/design/mobile-app.md §8,
// "Keystore-backed storage with allowBackup off"; the manifest has
// allowBackup="false" and data extraction rules that exclude everything from
// cloud backup and device transfer). The ciphertext is bound to its origin and
// principal (GCM associated data), and only a member's sign-in is ever kept:
// PushController refuses any other role before it saves, and saves a new
// sign-in only after its first registration answered 2xx and a whoami with
// the same bearer said member (core enrol; #2875 ends at a promotion every
// credential that has held a registration). With notifications off, or
// while they are being turned on, nothing is kept and the app is as before:
// the bearer in memory only. Sign-out, turning notifications off and a 401
// all delete it.
//
// Also kept: the registration id the server issued and its fingerprint, the
// feed cursor, the tombstones of retired registration ids (§5.2) and the tap
// targets of the notifications shown (a random token each, so a tap names
// nothing an outside intent could forge). With the profile, and deleted with
// it: its preview switch, the ids of the people it has blocked and the missed
// calls already shown (#3338, core/Told.kt). None of them is a secret.
//
// The key is not bound to an unlocked device: the wake must be able to fetch
// with the phone locked in a pocket. Every access is on PushController's one
// thread, or synchronized here.

data class Profile(
  val key: String,
  val instance: String,
  val origin: String,
  val principalId: Long,
  val name: String,
  // Always "member": nothing else is kept (core mayKeep).
  val role: String,
  val bearer: String,
  val registrationId: String?,
  val fingerprint: String?,
  val cursor: String?,
  val quiet: Boolean,
  // The server's VAPID key (PushConfigV1), for registering again.
  val vapid: String,
  // pending (asked the distributor), on (the server holds the registration),
  // or failed (reason says why).
  val state: String,
  val reason: String?,
  // What the app told the push path about the person, and the missed calls
  // already shown (#3338, core/Told.kt). In the profile's record, so they go
  // with it.
  val told: Told = Told(),
  val seenCalls: List<SeenCall> = emptyList(),
) {
  // Never the bearer, the origin or the registration id, should a profile
  // ever reach a log line.
  override fun toString(): String = "Profile(state=$state, reason=$reason)"
}

// messageId is null for a missed call. tag is the notification it belongs to, and
// person who that is from, for a direct message or a missed call: what the
// notifications of someone since blocked are found by (#3338).
data class StoredTap(
  val profile: String,
  val origin: String,
  val principalId: Long,
  val kind: String,
  val contextId: Long,
  val messageId: Long?,
  val atMs: Long,
  val tag: String?,
  val person: Long?,
)

class PushStore(context: Context) {
  private val prefs: SharedPreferences = context.applicationContext.getSharedPreferences(FILE, Context.MODE_PRIVATE)

  // profile answers the kept sign-in, or null. A record that is present but
  // refused (unparseable, no member role, a bearer that does not decrypt
  // under its origin and principal, a missing field) is deleted here, with
  // its tap targets, and its registration id, when one is readable, is
  // tombstoned so a later wake for it is dropped without a request. So no
  // caller ever has to clear a record it cannot see.
  @Synchronized
  fun profile(): Profile? {
    val raw = prefs.getString(PROFILE, null) ?: return null
    return read(raw) ?: run {
      refuse(raw)
      null
    }
  }

  private fun read(raw: String): Profile? {
    val o = Json.parse(raw) as? JObj ?: return null
    val origin = o.str("origin") ?: return null
    val principalId = o.long("principal_id") ?: return null
    val role = o.str("role")
    if (!mayKeep(role)) return null
    val bearer = decrypt(o.str("bearer") ?: return null, associatedData(origin, principalId)) ?: return null
    return Profile(
      key = o.str("key") ?: return null,
      instance = o.str("instance") ?: return null,
      origin = origin,
      principalId = principalId,
      name = o.str("name") ?: "",
      role = role ?: return null,
      bearer = bearer,
      registrationId = o.str("registration_id"),
      fingerprint = o.str("fingerprint"),
      cursor = o.str("cursor"),
      quiet = o.bool("quiet") ?: false,
      vapid = o.str("vapid") ?: return null,
      state = o.str("state") ?: "pending",
      reason = o.str("reason"),
      told = readTold(o.obj("told")),
      seenCalls = readSeen(o.arr("calls")),
    )
  }

  private fun refuse(raw: String) {
    val now = System.currentTimeMillis()
    val tombstones = retired(tombstones(now), refusedRegistrationId(raw), now)
    saveTombstones(tombstones)
    clearProfile()
  }

  @Synchronized
  fun save(p: Profile) {
    // The persistence boundary: a non-member's bearer is never written.
    require(mayKeep(p.role)) { "only a member's sign-in is kept" }
    val raw =
      Json.obj(
        "key" to p.key,
        "instance" to p.instance,
        "origin" to p.origin,
        "principal_id" to p.principalId,
        "name" to p.name,
        "role" to p.role,
        "bearer" to encrypt(p.bearer, associatedData(p.origin, p.principalId)),
        "registration_id" to p.registrationId,
        "fingerprint" to p.fingerprint,
        "cursor" to p.cursor,
        "quiet" to p.quiet,
        "vapid" to p.vapid,
        "state" to p.state,
        "reason" to p.reason,
        "told" to RawJson(toldJson(p.told)),
        "calls" to RawJson(seenJson(p.seenCalls)),
      )
    prefs.edit().putString(PROFILE, raw).commit()
  }

  // clearProfile deletes the kept sign-in and everything of the profile's
  // but its tombstone, which the caller has already written.
  @Synchronized
  fun clearProfile() {
    prefs.edit().remove(PROFILE).remove(TAPS).commit()
  }

  @Synchronized
  fun tombstones(nowMs: Long): List<Tombstone> {
    val raw = prefs.getString(TOMBSTONES, null) ?: return emptyList()
    val items = (Json.parse(raw) as? JArr)?.items ?: return emptyList()
    val out =
      items.mapNotNull {
        val o = it as? JObj ?: return@mapNotNull null
        Tombstone(o.str("id") ?: return@mapNotNull null, o.long("at") ?: return@mapNotNull null)
      }
    return pruned(out, nowMs)
  }

  @Synchronized
  fun saveTombstones(list: List<Tombstone>) {
    val raw = list.joinToString(",", "[", "]") { Json.obj("id" to it.id, "at" to it.retiredAtMs) }
    prefs.edit().putString(TOMBSTONES, raw).commit()
  }

  // addTap keeps a tap target under a new random token and answers the token.
  // showing is the tags of the notifications on the screen (core keptTaps).
  @Synchronized
  fun addTap(t: StoredTap, showing: Set<String>, nowMs: Long): String {
    val token = randomToken()
    // A notification that replaces one takes its place here too.
    val others = taps().filter { t.tag == null || it.second.tag != t.tag }
    writeTaps(keptTaps(others, showing, nowMs, { it.second.tag }, { it.second.atMs }) + (token to t))
    return token
  }

  // takeTap answers the tap target of a token once, and forgets it. An
  // unknown, expired or reused token answers null. The others are left alone:
  // addTap is what clears the old ones.
  @Synchronized
  fun takeTap(token: String, nowMs: Long): StoredTap? {
    val all = taps()
    val hit = all.firstOrNull { it.first == token }?.second
    if (hit == null) return null
    writeTaps(all.filter { it.first != token })
    return hit.takeIf { isFresh(it.atMs, nowMs) }
  }

  // shown answers the notifications that are from one person.
  @Synchronized
  fun shown(): List<Shown> = taps().mapNotNull { (_, t) -> if (t.tag == null || t.person == null) null else Shown(t.tag, t.person) }

  @Synchronized
  fun dropTaps(tags: Set<String>) {
    writeTaps(taps().filter { it.second.tag !in tags })
  }

  private fun taps(): List<Pair<String, StoredTap>> {
    val raw = prefs.getString(TAPS, null) ?: return emptyList()
    val items = (Json.parse(raw) as? JArr)?.items ?: return emptyList()
    return items.mapNotNull {
      val o = it as? JObj ?: return@mapNotNull null
      val token = o.str("token") ?: return@mapNotNull null
      token to
        StoredTap(
          profile = o.str("profile") ?: return@mapNotNull null,
          origin = o.str("origin") ?: return@mapNotNull null,
          principalId = o.long("principal_id") ?: return@mapNotNull null,
          kind = o.str("kind") ?: return@mapNotNull null,
          contextId = o.long("context_id") ?: return@mapNotNull null,
          messageId = o.long("message_id"),
          atMs = o.long("at") ?: return@mapNotNull null,
          tag = o.str("tag"),
          person = o.long("person"),
        )
    }
  }

  private fun writeTaps(list: List<Pair<String, StoredTap>>) {
    val raw =
      list.joinToString(",", "[", "]") { (token, t) ->
        Json.obj(
          "token" to token,
          "profile" to t.profile,
          "origin" to t.origin,
          "principal_id" to t.principalId,
          "kind" to t.kind,
          "context_id" to t.contextId,
          "message_id" to t.messageId,
          "at" to t.atMs,
          "tag" to t.tag,
          "person" to t.person,
        )
      }
    prefs.edit().putString(TAPS, raw).commit()
  }

  // ---- the bearer's encryption

  private fun key(): SecretKey {
    val ks = KeyStore.getInstance(KEYSTORE).apply { load(null) }
    (ks.getKey(ALIAS, null) as? SecretKey)?.let { return it }
    val gen = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, KEYSTORE)
    gen.init(
      KeyGenParameterSpec.Builder(ALIAS, KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
        .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
        .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
        .setKeySize(256)
        .build(),
    )
    return gen.generateKey()
  }

  private fun encrypt(plain: String, aad: ByteArray): String {
    val c = Cipher.getInstance(TRANSFORM)
    c.init(Cipher.ENCRYPT_MODE, key())
    c.updateAAD(aad)
    val out = c.iv + c.doFinal(plain.toByteArray(Charsets.UTF_8))
    return Base64.encodeToString(out, Base64.NO_WRAP)
  }

  // decrypt answers null when the ciphertext is damaged or the key is gone
  // (a restore to another device, a Keystore reset), or the record's origin or
  // principal was changed: the sign-in is lost and
  // the person signs in again, as the design intends.
  private fun decrypt(text: String, aad: ByteArray): String? =
    try {
      val raw = Base64.decode(text, Base64.NO_WRAP)
      if (raw.size <= IV_BYTES) {
        null
      } else {
        val c = Cipher.getInstance(TRANSFORM)
        c.init(Cipher.DECRYPT_MODE, key(), GCMParameterSpec(128, raw, 0, IV_BYTES))
        c.updateAAD(aad)
        String(c.doFinal(raw, IV_BYTES, raw.size - IV_BYTES), Charsets.UTF_8)
      }
    } catch (e: Exception) {
      null
    }

  companion object {
    private const val FILE = "conch.push"
    private const val PROFILE = "profile"
    private const val TOMBSTONES = "tombstones"
    private const val TAPS = "taps"
    private const val KEYSTORE = "AndroidKeyStore"
    private const val ALIAS = "conch.push.bearer"
    private const val TRANSFORM = "AES/GCM/NoPadding"
    private const val IV_BYTES = 12

    private val random = SecureRandom()

    fun randomToken(): String {
      val b = ByteArray(16)
      random.nextBytes(b)
      return Base64.encodeToString(b, Base64.URL_SAFE or Base64.NO_PADDING or Base64.NO_WRAP)
    }
  }
}
