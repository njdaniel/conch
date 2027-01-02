package com.conchspike.push.core

// What a wake makes the app do (#2866; docs/design/mobile-notifications.md
// §4.3): recognise it, then for every live profile drain that profile's feed
// with that profile's own credential and render what it holds. The Android
// side (PushController) supplies the port: the HTTP, the store, the
// notification manager.
//
// Cross-account safety is structural: a profile's feed is fetched with its
// own credential only; its notifications carry its own key and tap target;
// and a wake never selects a profile (it only starts the sweep), so a wake
// for one account cannot make another's content appear under it.

data class LiveProfile(
  // The local key of a (server, account): never sent anywhere.
  val key: String,
  // The local label for the generic lines: the server's host.
  val label: String,
  val registrationId: String?,
  val cursor: String?,
  // NotificationPreferencesV1.quiet_when_unreachable, as last read.
  val quietWhenUnreachable: Boolean,
  // The preview switch and the blocked people, as the app last told them.
  val told: Told = Told(),
  // The missed calls already shown, or left out.
  val seenCalls: List<SeenCall> = emptyList(),
)

enum class Generic {
  // The fetch failed (offline, server down): "New activity on <label>",
  // unless quiet_when_unreachable (§6.3).
  UNREACHABLE,
  // Direct messages or missed calls came, and it is not known whom the person
  // has blocked: the same words. They name nobody, and opening the app makes
  // it known. Said whatever quiet_when_unreachable is, since the server was
  // reached and something is there.
  UNCHECKED,
  // Five pages and more to come: "More new messages on <label>" (§4.3).
  MORE,
}

interface SweepPort {
  fun fetch(profile: LiveProfile, after: String?): FetchResult

  fun post(profile: LiveProfile, rendered: Rendered)

  fun saveCursor(profile: LiveProfile, cursor: String)

  // The missed calls that are not to be shown again, in place of those kept.
  fun saveCalls(profile: LiveProfile, seen: List<SeenCall>)

  // A 401: the credential is gone. The profile is retired (tombstone, local
  // sign-out); nothing is shown for it.
  fun signedOut(profile: LiveProfile)

  fun generic(profile: LiveProfile, line: Generic)
}

// sweep drains one profile and renders its pages, but for what is from people
// the person has blocked: that leaves no trace, neither a notification of its
// own nor a generic line.
fun sweep(profile: LiveProfile, port: SweepPort): DrainEnd {
  val (preview, blocked) = profile.told
  var seen = profile.seenCalls
  var shown = 0
  var leftOut = false
  var unchecked = false
  // from posts what a person sent, if it may be shown.
  val from = { person: Long, rendered: Rendered ->
    when {
      blocked == null -> unchecked = true
      person in blocked -> leftOut = true
      else -> {
        port.post(profile, rendered)
        shown++
      }
    }
  }
  val drained =
    drain(
      profile.cursor,
      fetch = { after -> port.fetch(profile, after) },
      render = { page ->
        for (s in page.summaries) {
          val rendered = render(profile.key, s)
          if (s.context is Context.Direct) {
            from(s.authorId, rendered)
          } else {
            port.post(profile, rendered)
            shown++
          }
        }
        val calls = page.missedCalls.filter { !isSeen(seen, it) }
        for (c in calls) from(c.callerId, renderCall(profile.key, c, preview == true))
        // Shown first, kept after: an end of the process between the two shows
        // the call again under its key, and never loses it.
        if (calls.isNotEmpty()) {
          seen = remembered(seen, calls)
          port.saveCalls(profile, seen)
        }
      },
      save = { c -> port.saveCursor(profile, c) },
    )
  when (drained.end) {
    DrainEnd.DONE -> if (unchecked) port.generic(profile, Generic.UNCHECKED)
    // Five pages of nothing but blocked people: "more new messages" would tell
    // that something was left out. The cursor is past them, and the next wake
    // goes on from there.
    DrainEnd.CAPPED -> if (shown > 0 || unchecked || !leftOut) port.generic(profile, Generic.MORE)
    DrainEnd.UNAUTHORIZED -> port.signedOut(profile)
    DrainEnd.FAILED ->
      if (!profile.quietWhenUnreachable) {
        port.generic(profile, Generic.UNREACHABLE)
      } else if (unchecked) {
        port.generic(profile, Generic.UNCHECKED)
      }
  }
  return drained.end
}

// onWake handles one push. It answers how the wake was recognised, or null
// when the push was not a well-formed wake at all; in both the UNKNOWN and
// the null case nothing is fetched and nothing is shown.
fun onWake(
  content: ByteArray,
  decrypted: Boolean,
  profiles: List<LiveProfile>,
  tombstones: List<Tombstone>,
  nowMs: Long,
  port: SweepPort,
): Recognition? {
  val seen = recogniseWake(content, decrypted, profiles, tombstones, nowMs) ?: return null
  if (seen == Recognition.UNKNOWN) return seen
  for (p in profiles) sweep(p, port)
  return seen
}

// recogniseWake is onWake's first half: the wake's id against the store, or
// null when the push is not a well-formed wake.
fun recogniseWake(
  content: ByteArray,
  decrypted: Boolean,
  profiles: List<LiveProfile>,
  tombstones: List<Tombstone>,
  nowMs: Long,
): Recognition? {
  val id = parseWake(content, decrypted) ?: return null
  return recognise(id, profiles.mapNotNull { it.registrationId }, tombstones, nowMs)
}

// The least time between two sweeps. A burst of wakes (a busy channel, or
// someone replaying a stolen endpoint) costs at most one sweep per interval:
// a wake inside it defers one more sweep to the interval's end, and further
// wakes before then are folded into that one.
const val SWEEP_INTERVAL_MS = 5_000L

sealed interface Gate {
  object Run : Gate

  data class Defer(val delayMs: Long) : Gate

  object Fold : Gate
}

class SweepGate(private val intervalMs: Long = SWEEP_INTERVAL_MS) {
  private var lastRunMs: Long? = null
  private var deferred = false

  // admit decides what one recognised wake does now.
  @Synchronized
  fun admit(nowMs: Long): Gate {
    if (deferred) return Gate.Fold
    val last = lastRunMs
    if (last == null || nowMs - last >= intervalMs || nowMs < last) {
      lastRunMs = nowMs
      return Gate.Run
    }
    deferred = true
    return Gate.Defer(last + intervalMs - nowMs)
  }

  // ranDeferred records that the deferred sweep ran.
  @Synchronized
  fun ranDeferred(nowMs: Long) {
    deferred = false
    lastRunMs = nowMs
  }
}

// prime moves a profile's cursor to the end of its feed without showing
// anything, when notifications are turned on: what was already unread before
// then is the app's to show on open, not a burst of old alerts.
fun prime(profile: LiveProfile, port: SweepPort): DrainEnd =
  drain(
    profile.cursor,
    fetch = { after -> port.fetch(profile, after) },
    render = { },
    save = { c -> port.saveCursor(profile, c) },
  ).end
