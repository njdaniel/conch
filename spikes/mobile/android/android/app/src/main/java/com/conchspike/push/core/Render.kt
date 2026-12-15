package com.conchspike.push.core

// What a summary becomes on the phone (#2866; docs/design/mobile-notifications
// .md §4.3 step 3, §6.3, §6.5): one OS notification per summary, with the
// minimal preview of M3's contract.
//
// - The title is where it was said (#channel, or "Direct message") and the
//   line is what it is and who said it. Message text appears only when the
//   server sent some, which it does only when the credential's preview switch
//   is on (off by default). What the lock screen shows depends on Android's
//   "sensitive notifications" setting: with it hidden, the public version,
//   "Conch" / "New activity"; otherwise this summary (§4.4).
// - Every string is the server's answer to an authenticated fetch, never the
//   push. It is still cut to a bound and stripped of control and direction
//   characters, so a name cannot reorder or hide the line around it.
// - The tap target is built here, locally, from the summary: the profile and
//   where to go. Nothing in it came from the push but the registration id,
//   which only started the sweep.

const val MAX_NAME_CHARS = 64

data class TapTarget(val profile: String, val context: Context, val messageId: Long)

data class Rendered(
  // Stable per (profile, context, message): a second wake for the same
  // message replaces the notification instead of adding one.
  val key: String,
  val title: String,
  val line: String,
  val tap: TapTarget,
)

// clean drops control, format (bidi overrides, zero-width) and other
// invisible characters, folds whitespace runs and cuts to max code points.
fun clean(s: String, max: Int): String {
  val b = StringBuilder()
  var space = false
  var n = 0
  var i = 0
  while (i < s.length && n < max) {
    val cp = s.codePointAt(i)
    i += Character.charCount(cp)
    val type = Character.getType(cp)
    if (Character.isWhitespace(cp) || Character.isSpaceChar(cp)) {
      space = b.isNotEmpty()
      continue
    }
    if (type == Character.CONTROL.toInt() || type == Character.FORMAT.toInt() ||
      type == Character.PRIVATE_USE.toInt() || type == Character.SURROGATE.toInt() ||
      type == Character.UNASSIGNED.toInt()
    ) {
      continue
    }
    if (space) {
      b.append(' ')
      n++
      space = false
      if (n >= max) break
    }
    b.appendCodePoint(cp)
    n++
  }
  return b.toString()
}

fun keyOf(profile: String, ctx: Context, messageId: Long): String =
  when (ctx) {
    is Context.Channel -> "$profile|c${ctx.id}|$messageId"
    is Context.Direct -> "$profile|d${ctx.conversationId}|$messageId"
  }

// renderLine is the line under the title for a kind. Kinds this build does
// not know get the generic line, with no text: see Kinds for the #2240 hook.
fun renderLine(kind: String, author: String?): String {
  val from = if (author.isNullOrEmpty()) null else author
  return when (kind) {
    Kinds.MENTION -> if (from == null) "You were mentioned" else "$from mentioned you"
    Kinds.WHISPER -> if (from == null) "A whisper to you" else "$from whispered to you"
    Kinds.DIRECT -> if (from == null) "A direct message" else "Direct message from $from"
    Kinds.MESSAGE -> if (from == null) "A new message" else "New message from $from"
    // #2240 (missed calls) adds its branch here when the schema has it.
    else -> "New activity"
  }
}

private val KNOWN = setOf(Kinds.MESSAGE, Kinds.MENTION, Kinds.WHISPER, Kinds.DIRECT)

fun render(profile: String, s: Summary): Rendered {
  val title =
    when (val c = s.context) {
      is Context.Channel -> "#" + clean(c.name, MAX_NAME_CHARS).ifEmpty { "channel" }
      is Context.Direct -> "Direct message"
    }
  val author = s.authorName?.let { clean(it, MAX_NAME_CHARS) }
  var line = renderLine(s.kind, author)
  val text = s.text?.let { clean(it, MAX_TEXT_CHARS) }
  if (s.kind in KNOWN && !text.isNullOrEmpty()) line = "$line: $text"
  return Rendered(keyOf(profile, s.context, s.messageId), title, line, TapTarget(profile, s.context, s.messageId))
}
