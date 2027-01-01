package com.conchspike.push.core

// What the app has told the push path about the person, and which missed calls
// it has already shown (#3338). A wake can run with the app's process long
// gone, and it may ask the server for nothing but the pending feed
// (Feed.kt PENDING_PATH), so what the phone needs besides that is kept with the
// profile:
//
// - the preview switch (NotificationPreferencesV1.preview), which decides
//   whether a missed call names its caller (ADR-016's amendment, decision A5);
// - the principal ids the person has blocked. The server leaves blocks to the
//   client for direct messages and missed calls (docs/design/direct-messages
//   .md). For messages in a channel the server applies them itself, with its
//   own exceptions, so nothing here touches those.
//
// Neither is a secret. Both are refreshed whenever the app is open, and go with
// the profile. Between a change made elsewhere and the next time the app is
// open, a wake uses what was told last.

// Null is not known: nothing was told yet, as right after an update from a
// build that had no such values. An unknown preview is off. Unknown blocks hold
// every direct message and missed call back behind one line that names nobody
// (Sweep.kt).
data class Told(val preview: Boolean? = null, val blocked: Set<Long>? = null) {
  // Never who is blocked, should a value ever reach a log line.
  override fun toString(): String = "Told(preview=$preview, blocked=${if (blocked == null) "unknown" else "known"})"

  // with takes what is told now; null leaves what is held.
  fun with(preview: Boolean?, blocked: Set<Long>?): Told = Told(preview ?: this.preview, blocked ?: this.blocked)
}

fun toldJson(t: Told): String =
  Json.obj("preview" to t.preview, "blocked" to t.blocked?.let { ids -> RawJson(ids.sorted().joinToString(",", "[", "]")) })

// readTold reads what toldJson wrote. Anything else is not known: a list with
// one broken id is not a shorter list.
fun readTold(o: JObj?): Told {
  val ids = o?.arr("blocked")?.items?.map { (it as? JNum)?.long }
  return Told(o?.bool("preview"), if (ids == null || ids.any { it == null || it < 1 }) null else ids.filterNotNull().toSet())
}

// SeenCall is a missed call this phone was told of, by the attempt's id and
// revision. Kept with the profile, so that neither a page read again nor a
// restart of the process makes a second notification for it, also when the
// person has dismissed the first.
data class SeenCall(val callId: String, val revision: Long)

// How many are kept, the newest. The server lists a missed call for a day, and
// limits how often one person can ring another.
const val MAX_SEEN_CALLS = 256

// isSeen: this attempt was shown at this revision or a later one. A newer
// revision replaces the notification, which keeps its key (Render.kt).
fun isSeen(seen: List<SeenCall>, c: MissedCall): Boolean = seen.any { it.callId == c.callId && it.revision >= c.revision }

fun remembered(seen: List<SeenCall>, calls: List<MissedCall>): List<SeenCall> {
  val ids = calls.map { it.callId }.toSet()
  return (seen.filter { it.callId !in ids } + calls.map { SeenCall(it.callId, it.revision) }).takeLast(MAX_SEEN_CALLS)
}

fun seenJson(seen: List<SeenCall>): String = seen.joinToString(",", "[", "]") { Json.obj("id" to it.callId, "revision" to it.revision) }

fun readSeen(a: JArr?): List<SeenCall> =
  a?.items.orEmpty().mapNotNull {
    val o = it as? JObj ?: return@mapNotNull null
    SeenCall(o.str("id")?.takeIf(::validCallId) ?: return@mapNotNull null, o.long("revision") ?: return@mapNotNull null)
  }

// Shown is a notification of a direct message or a missed call that was
// posted, and whose it is.
data class Shown(val tag: String, val person: Long)

// Where the tap of a notification leads is kept for seven days, for the newest
// 64. What is still on the screen stays as well, however old it is and however
// many came after it, or a block could not find it to withdraw (Android shows an
// app's newest 50 or so, so this has an end). A tap still opens nothing after
// seven days (PushStore.takeTap).
const val MAX_TAPS = 64
const val TAP_MS = 7L * 24 * 60 * 60 * 1000

fun isFresh(atMs: Long, nowMs: Long): Boolean = nowMs - atMs in 0 until TAP_MS

// keptTaps: list is oldest first, showing the tags on the screen now.
fun <T> keptTaps(list: List<T>, showing: Set<String>, nowMs: Long, tag: (T) -> String?, atMs: (T) -> Long): List<T> {
  val (up, gone) = list.withIndex().partition { tag(it.value) in showing }
  return (up + gone.filter { isFresh(atMs(it.value), nowMs) }.takeLast(MAX_TAPS)).sortedBy { it.index }.map { it.value }
}

// blockedTags: of those, the ones to withdraw because the person is blocked
// now. One already seen cannot be recalled (§4.5).
fun blockedTags(shown: List<Shown>, blocked: Set<Long>): List<String> = shown.filter { it.person in blocked }.map { it.tag }
