package com.conchspike.push

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import com.conchspike.MainActivity
import com.conchspike.push.core.Context as Where
import com.conchspike.push.core.Generic
import com.conchspike.push.core.Public
import com.conchspike.push.core.Rendered
import com.conchspike.push.core.Shown
import com.conchspike.push.core.blockedTags
import com.conchspike.push.core.staleTags

// The OS notifications of the push path (#2866). One per summary and one per
// missed call (#3338), keyed by what it is (core Rendered.key) so a second wake
// for the same one replaces it; grouped by profile; VISIBILITY_PRIVATE with a
// public version. What the lock screen shows depends on Android's "sensitive
// notifications" setting: with it hidden, the public version, "Conch" and "New
// activity", "New message" or "Missed call"; otherwise the summary, e.g. "#ops:
// ann mentioned you" (design §4.4).
//
// A tap opens MainActivity with one extra: a random token PushStore maps to
// the tap target. The intent names no server, channel or message, so another
// app that starts MainActivity with extras of its own can route nothing; the
// app authorizes afresh before it opens anything (App.tsx, logic/push.ts).
class Notifier(private val context: Context, private val store: PushStore) {
  private val manager = context.getSystemService(NotificationManager::class.java)

  private fun channels() {
    manager.createNotificationChannel(
      NotificationChannel(MESSAGES, "Mentions and messages", NotificationManager.IMPORTANCE_HIGH).apply {
        description = "Mentions, whispers, direct messages and missed calls while Conch is closed."
        lockscreenVisibility = Notification.VISIBILITY_PRIVATE
      },
    )
    manager.createNotificationChannel(
      NotificationChannel(STATUS, "Catch-up", NotificationManager.IMPORTANCE_DEFAULT).apply {
        description = "When Conch could not check for new messages, or there are more than it shows."
        lockscreenVisibility = Notification.VISIBILITY_PRIVATE
      },
    )
  }

  private fun showing(): Set<String> = manager.activeNotifications.mapNotNull { it.tag }.toSet()

  fun allowed(): Boolean = manager.areNotificationsEnabled()

  private fun publicVersion(channel: String, public: Public): Notification =
    Notification.Builder(context, channel)
      .setSmallIcon(android.R.drawable.stat_notify_chat)
      .setContentTitle("Conch")
      .setContentText(public.line)
      .build()

  private fun tapIntent(token: String?, request: Int): PendingIntent {
    val intent =
      Intent(context, MainActivity::class.java).apply {
        action = ACTION_TAP
        addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP)
        if (token != null) putExtra(EXTRA_TAP, token)
        // Each notification its own PendingIntent: with FLAG_UPDATE_CURRENT,
        // two whose request codes collided would otherwise share one, and
        // the later token would replace the earlier.
        identifier = token ?: "generic-$request"
      }
    return PendingIntent.getActivity(context, request, intent, PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT)
  }

  fun post(profile: Profile, r: Rendered, nowMs: Long) {
    if (!allowed()) return
    channels()
    val (kind, id) =
      when (val w = r.tap.context) {
        is Where.Channel -> "channel" to w.id
        is Where.Direct -> "direct" to w.conversationId
      }
    val token = store.addTap(StoredTap(profile.key, profile.origin, profile.principalId, kind, id, r.tap.messageId, nowMs, r.key, r.tap.person), showing(), nowMs)
    val call = r.publicVersion == Public.MISSED_CALL
    val n =
      Notification.Builder(context, MESSAGES)
        .setSmallIcon(android.R.drawable.stat_notify_chat)
        .setContentTitle(r.title)
        .setContentText(r.line.ifEmpty { null })
        .setCategory(if (call) Notification.CATEGORY_MISSED_CALL else Notification.CATEGORY_MESSAGE)
        .setVisibility(Notification.VISIBILITY_PRIVATE)
        .setPublicVersion(publicVersion(MESSAGES, r.publicVersion))
        .setGroup(profile.key)
        // The same call shown again makes no second sound.
        .setOnlyAlertOnce(call)
        .setAutoCancel(true)
        .setContentIntent(tapIntent(token, r.key.hashCode()))
        .build()
    manager.notify(r.key, 0, n)
  }

  // generic is the line for a failed fetch or a capped drain, under the
  // profile's local label (the server's host as typed): never from a push.
  fun generic(profile: Profile, label: String, line: Generic) {
    if (!allowed()) return
    channels()
    val text =
      when (line) {
        Generic.UNREACHABLE, Generic.UNCHECKED -> "New activity on $label. Open Conch to see it."
        Generic.MORE -> "More new messages on $label. Open Conch to see them."
      }
    val n =
      Notification.Builder(context, STATUS)
        .setSmallIcon(android.R.drawable.stat_notify_chat)
        .setContentTitle("Conch")
        .setContentText(text)
        .setVisibility(Notification.VISIBILITY_PRIVATE)
        .setPublicVersion(publicVersion(STATUS, Public.ACTIVITY))
        .setGroup(profile.key)
        .setAutoCancel(true)
        .setContentIntent(tapIntent(null, (profile.key + line.name).hashCode()))
        .build()
    manager.notify("${profile.key}|${line.name}", 0, n)
  }

  // cancelProfile withdraws every notification of a profile still shown: at
  // sign-out, at a 401, when notifications are turned off. One already seen
  // cannot be recalled (§4.5).
  fun cancelProfile(profileKey: String) {
    for (sbn in manager.activeNotifications) {
      if (sbn.tag?.startsWith("$profileKey|") == true) manager.cancel(sbn.tag, sbn.id)
    }
  }

  // reconcile withdraws the profile's notifications for channels no longer in
  // the fresh channel list (§4.5), at open.
  fun reconcile(profileKey: String, visibleChannels: Set<Long>) {
    val shown = manager.activeNotifications.mapNotNull { sbn -> sbn.tag?.let { it to sbn.id } }
    val stale = staleTags(shown.map { it.first }, profileKey, visibleChannels).toSet()
    for ((tag, id) in shown) if (tag in stale) manager.cancel(tag, id)
  }

  // withdrawBlocked withdraws the direct messages and missed calls of people
  // the person has blocked now, and forgets where they pointed (#3338). One
  // posted by a build from before #3338 has no person kept and stays.
  fun withdrawBlocked(blocked: Set<Long>) {
    val tags = blockedTags(store.shown(), blocked).toSet()
    if (tags.isEmpty()) return
    for (tag in tags) manager.cancel(tag, 0)
    store.dropTaps(tags)
  }

  companion object {
    const val MESSAGES = "conch.messages"
    const val STATUS = "conch.status"
    const val ACTION_TAP = "com.conchspike.push.TAP"
    const val EXTRA_TAP = "conch.tap"
  }
}
