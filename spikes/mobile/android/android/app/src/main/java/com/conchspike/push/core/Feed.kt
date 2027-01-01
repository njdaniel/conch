package com.conchspike.push.core

// The pending feed (#2866; docs/design/mobile-notifications.md §4.3): what
// the app fetches, with a profile's own credential, after a wake. The feed is
// GET /v2/notifications/pending (pkg/schema/notification_v2.go,
// ListPendingNotificationsResponseV2), so a direct message comes with its own
// context and is never mistaken for a channel.
//
// What the app needs of the answer is checked strictly: a page that breaks a
// rule of the schema is treated as a failed fetch, and nothing in it is shown.
// A key this build does not know is ignored, as everywhere the app reads the
// server (#3798): a newer server may add one, and refusing the page for it would
// leave only the generic line of a failed fetch (Sweep.kt) in place of each
// message's own notice, at every wake, because the cursor does not move past a
// page that failed. Nothing of such a key is shown or kept. Each profile drains
// its feed oldest first, persisting the cursor after every page it has
// rendered, and stops after MAX_PAGES_PER_WAKE pages (§4.3 step 3).

// pkg/schema: MaxPendingNotificationsPage, MaxNotificationTextChars,
// MaxDMCursorBytes.
const val MAX_PAGE = 20
const val MAX_TEXT_CHARS = 160
const val MAX_CURSOR_BYTES = 128
const val MAX_PAGES_PER_WAKE = 5

// pkg/schema: MinPrivateCallIDBytes, MaxPrivateCallIDBytes.
private const val MIN_CALL_ID_BYTES = 16
private const val MAX_CALL_ID_BYTES = 64
private const val MAX_SAFE = 9_007_199_254_740_991L

// Where a summary's message was said. A context this build does not know is
// not read (the summary is skipped): the app could not route a tap to it.
sealed interface Context {
  data class Channel(val id: Long, val name: String) : Context

  data class Direct(val conversationId: Long) : Context
}

// The kinds this build renders by name (pkg/schema NotificationKind). The
// server's vocabulary is closed and the client tolerates a new one: a kind
// not listed here is kept and rendered by renderLine's generic branch.
//
// Missed calls (#2240) are a list of their own on the page, missed_calls, and
// not a kind: see MissedCall (#3338).
object Kinds {
  const val MESSAGE = "message"
  const val MENTION = "mention"
  const val WHISPER = "whisper"
  const val DIRECT = "direct"
}

data class Summary(
  val context: Context,
  val messageId: Long,
  val kind: String,
  // Who wrote it: what the person's blocks are applied to (Told.kt).
  val authorId: Long,
  val authorName: String?,
  val text: String?,
)

// MissedCall is one conch.missed_call_notification.v1 (pkg/schema, #2240): a
// ring to this person that nobody answered in time. callId and revision name
// the attempt; they are what a repeat is known by.
data class MissedCall(
  val callId: String,
  val revision: Long,
  val conversationId: Long,
  val callerId: Long,
  val callerName: String?,
)

// missedCalls is empty for a server from before #2240, whose page has no such
// list.
data class Page(val summaries: List<Summary>, val cursor: String?, val more: Boolean, val missedCalls: List<MissedCall>)

private val KIND = Regex("[a-z][a-z0-9_]{0,31}")

private fun urlSafe(s: String): Boolean = s.all { it in 'a'..'z' || it in 'A'..'Z' || it in '0'..'9' || it == '_' || it == '-' }

fun validCursor(c: String): Boolean = c.isNotEmpty() && c.length <= MAX_CURSOR_BYTES && urlSafe(c)

fun validCallId(id: String): Boolean = id.length in MIN_CALL_ID_BYTES..MAX_CALL_ID_BYTES && urlSafe(id)

private fun positive(v: Long?): Long? = if (v != null && v in 1..MAX_SAFE) v else null

// readContext reads a MessageContext: a known kind and that kind's fields. Null
// for an unknown kind; throws Invalid for a malformed known one.
private fun readContext(o: JObj): Context? =
  when (o.str("kind")) {
    "channel" -> {
      val id = positive(o.long("channel_id")) ?: throw Invalid()
      val name = o.str("channel_name") ?: throw Invalid()
      if (name.isEmpty()) throw Invalid()
      Context.Channel(id, name)
    }
    "direct" -> {
      Context.Direct(positive(o.long("conversation_id")) ?: throw Invalid())
    }
    null -> throw Invalid()
    else -> null
  }

// readSummary reads one conch.notification_summary.v2. Null for a summary
// this build cannot route (an unknown context); throws Invalid for one that
// breaks the schema, which fails the whole page.
private fun readSummary(j: J): Summary? {
  val o = j as? JObj ?: throw Invalid()
  if (o.str("schema") != "conch.notification_summary.v2") throw Invalid()
  val ctxObj = o.obj("context") ?: throw Invalid()
  val ctx = readContext(ctxObj) ?: return null
  val messageId = positive(o.long("message_id")) ?: throw Invalid()
  val postedAt = o.str("posted_at") ?: throw Invalid()
  if (postedAt.isEmpty()) throw Invalid()
  val kind = o.str("kind") ?: throw Invalid()
  if (!KIND.matches(kind)) throw Invalid()
  // Of the kinds this build knows, direct is a direct message's, and the others
  // are a channel's. A kind it does not know may be either's.
  if (kind in KNOWN && (kind == Kinds.DIRECT) != (ctx is Context.Direct)) throw Invalid()
  val authorId = positive(o.long("author_id")) ?: throw Invalid()
  val author = optionalText(o, "author_name")
  val text =
    if (o.fields.containsKey("text")) {
      val t = o.str("text") ?: throw Invalid()
      if (t.codePointCount(0, t.length) > MAX_TEXT_CHARS) throw Invalid()
      t
    } else {
      null
    }
  return Summary(ctx, messageId, kind, authorId, author?.ifEmpty { null }, text?.ifEmpty { null })
}

private fun optionalText(o: JObj, key: String): String? = if (o.fields.containsKey(key)) o.str(key) ?: throw Invalid() else null

// readMissedCall reads one conch.missed_call_notification.v1, by the rules of
// pkg/schema's Validate; throws Invalid for one that breaks them.
private fun readMissedCall(j: J): MissedCall {
  val o = j as? JObj ?: throw Invalid()
  if (o.str("schema") != "conch.missed_call_notification.v1") throw Invalid()
  val callId = o.str("call_id")?.takeIf(::validCallId) ?: throw Invalid()
  val revision = positive(o.long("revision")) ?: throw Invalid()
  // A missed attempt rang first.
  if (revision < 2) throw Invalid()
  val conversationId = positive(o.long("conversation_id")) ?: throw Invalid()
  val callerId = positive(o.long("caller_id")) ?: throw Invalid()
  if (o.str("missed_at").isNullOrEmpty()) throw Invalid()
  return MissedCall(callId, revision, conversationId, callerId, optionalText(o, "caller_name")?.ifEmpty { null })
}

private class Invalid : Exception()

// parsePage reads a ListPendingNotificationsResponseV2, or answers null for a
// document that breaks its rules (pkg/schema's Validate, but for the
// posted_at order, which changes nothing the app shows).
fun parsePage(body: String): Page? {
  val o = Json.parse(body) as? JObj ?: return null
  val items = o.arr("summaries")?.items ?: return null
  // An older server's page has no such list, and a newer one leaves it out
  // when there are none.
  val calls = if (o.fields.containsKey("missed_calls")) o.arr("missed_calls")?.items ?: return null else emptyList()
  if (items.size + calls.size > MAX_PAGE) return null
  val more = o.bool("more") ?: return null
  val cursor =
    if (o.fields.containsKey("cursor")) {
      o.str("cursor") ?: return null
    } else {
      null
    }
  if (cursor != null && !validCursor(cursor)) return null
  if ((items.isNotEmpty() || calls.isNotEmpty() || more) && cursor == null) return null
  val summaries: List<Summary>
  val missedCalls: List<MissedCall>
  try {
    summaries = items.mapNotNull { readSummary(it) }
    missedCalls = calls.map { readMissedCall(it) }
  } catch (e: Invalid) {
    return null
  }
  val keys = summaries.map { Pair(it.context, it.messageId) }
  if (keys.toSet().size != keys.size) return null
  if (missedCalls.distinctBy { it.callId }.size != missedCalls.size) return null
  return Page(summaries, cursor, more, missedCalls)
}

sealed interface FetchResult {
  data class Ok(val page: Page) : FetchResult

  // The credential is gone (401): the profile is signed out.
  object Unauthorized : FetchResult

  // No answer, a 5xx, a 429, a document that is not a page.
  object Failed : FetchResult
}

// What a wake may ask of the server, and the only thing it asks: the pending
// feed, by GET. The server lets that read renew no sign-in
// (internal/server/auth.go wakeReadRoutes, #2876), so nobody who can write to
// a person, or ring them, can keep a lost phone signed in. The person's
// blocks and preview switch are not asked for here but kept (Told.kt).
const val PENDING_PATH = "/v2/notifications/pending"

// fetchPending asks for the page after the cursor. get makes one GET request
// with the profile's own credential; null when there was no answer.
fun fetchPending(after: String?, get: (path: String) -> Reply?): FetchResult {
  val query = if (after != null && validCursor(after)) "?after=$after" else ""
  val reply = get(PENDING_PATH + query) ?: return FetchResult.Failed
  return when (reply.status) {
    401 -> FetchResult.Unauthorized
    200 -> reply.body?.let(::parsePage)?.let { FetchResult.Ok(it) } ?: FetchResult.Failed
    else -> FetchResult.Failed
  }
}

enum class DrainEnd {
  // The feed is drained: more was false.
  DONE,
  // MAX_PAGES_PER_WAKE pages and more is still true (§4.3 step 3).
  CAPPED,
  UNAUTHORIZED,
  FAILED,
}

data class Drained(val end: DrainEnd, val pages: Int)

// drain asks for pages from cursor until the feed says there is no more, or
// MAX_PAGES_PER_WAKE pages. Each page is handed to render, and only then is
// its cursor saved: a page that was not shown never moves the cursor, so
// nothing older is skipped. A page whose cursor is not past the last one (and
// says more) ends the drain as failed rather than loop.
fun drain(
  cursor: String?,
  fetch: (after: String?) -> FetchResult,
  render: (Page) -> Unit,
  save: (cursor: String) -> Unit,
): Drained {
  var after = cursor
  var pages = 0
  while (pages < MAX_PAGES_PER_WAKE) {
    when (val r = fetch(after)) {
      FetchResult.Unauthorized -> return Drained(DrainEnd.UNAUTHORIZED, pages)
      FetchResult.Failed -> return Drained(DrainEnd.FAILED, pages)
      is FetchResult.Ok -> {
        val page = r.page
        pages++
        render(page)
        val next = page.cursor
        if (next != null && next != after) save(next)
        if (!page.more) return Drained(DrainEnd.DONE, pages)
        if (next == null || next == after) return Drained(DrainEnd.FAILED, pages)
        after = next
      }
    }
  }
  return Drained(DrainEnd.CAPPED, pages)
}
