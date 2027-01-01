package com.conchspike.push

import com.conchspike.push.core.Told
import com.facebook.react.bridge.Arguments
import com.facebook.react.bridge.Promise
import com.facebook.react.bridge.ReactApplicationContext
import com.facebook.react.bridge.ReactContextBaseJavaModule
import com.facebook.react.bridge.ReactMethod
import com.facebook.react.bridge.ReadableArray
import com.facebook.react.bridge.ReadableMap
import com.facebook.react.modules.core.DeviceEventManagerModule

/**
 * The push path's JavaScript side (#2866), as NativeModules.ConchPush
 * (src/app/push.ts): turning notifications on and off, sign-out, the kept
 * sign-in, and the tap that opened the app.
 *
 * Events go to JavaScript as "ConchPushEvent": {type: "state", state, reason}
 * when the registration changes, {type: "tap"} when a notification was tapped
 * while the app ran. Nothing here sends a credential anywhere but conchd's
 * Authorization header (ConchHttp), and no event carries one.
 */
class ConchPushModule(private val context: ReactApplicationContext) : ReactContextBaseJavaModule(context) {
  override fun getName() = NAME

  override fun initialize() {
    super.initialize()
    PushController.listener = { state, reason ->
      emit(
        Arguments.createMap().apply {
          putString("type", "state")
          putString("state", state)
          putString("reason", reason)
        },
      )
    }
    PushTaps.listener = {
      emit(Arguments.createMap().apply { putString("type", "tap") })
    }
  }

  override fun invalidate() {
    PushController.listener = null
    PushTaps.listener = null
    super.invalidate()
  }

  private fun emit(map: com.facebook.react.bridge.WritableMap) {
    if (!context.hasActiveReactInstance()) return
    context.getJSModule(DeviceEventManagerModule.RCTDeviceEventEmitter::class.java).emit(EVENT, map)
  }

  // How many UnifiedPush distributors (ntfy, …) are installed.
  @ReactMethod
  fun distributors(promise: Promise) {
    promise.resolve(PushController.distributors(context))
  }

  // Whether the OS lets this app post notifications (the permission, and
  // the app's switch in Settings).
  @ReactMethod
  fun notificationsAllowed(promise: Promise) {
    promise.resolve(Notifier(context, PushStore(context)).allowed())
  }

  // The registration's state: off (nothing kept), pending (a turn-on held in
  // memory, or a kept sign-in registering again), on, failed
  // (PushController.status).
  @ReactMethod
  fun status(promise: Promise) {
    PushController.status(context) { state, reason ->
      promise.resolve(
        Arguments.createMap().apply {
          putString("state", state)
          putString("reason", reason)
        },
      )
    }
  }

  // role is from the whoami JavaScript made just before; only "member" is
  // kept, and only after the registration's 2xx and a second whoami with the
  // bearer itself (PushController.enable, core enrol).
  @ReactMethod
  fun enable(
    origin: String,
    bearer: String,
    principalId: Double,
    name: String,
    role: String?,
    vapid: String,
    quiet: Boolean,
    told: ReadableMap,
    promise: Promise,
  ) {
    val id = principalId.toLong()
    if (id.toDouble() != principalId || id <= 0) {
      promise.resolve("refused")
      return
    }
    PushController.enable(context, context.currentActivity, origin, bearer, id, name, role, vapid, quiet, Told(previewOf(told), blockedOf(told))) { promise.resolve(it) }
  }

  // Notifications off, or sign-out: the server's registration is deleted with
  // the credential that still works, then everything local goes.
  @ReactMethod
  fun disable(promise: Promise) {
    PushController.signOut(context) { promise.resolve(null) }
  }

  // The credential is already dead: local state only.
  @ReactMethod
  fun forget(promise: Promise) {
    PushController.forget(context) { promise.resolve(null) }
  }

  @ReactMethod
  fun refresh(promise: Promise) {
    PushController.refresh(context)
    promise.resolve(null)
  }

  // The sign-in kept while notifications are on or being turned on, for the
  // app to restore at launch; null when nothing is kept, and a kept failure
  // is ended rather than restored (PushController.storedSession).
  @ReactMethod
  fun storedSession(promise: Promise) {
    PushController.storedSession(context) { p ->
      if (p == null) {
        promise.resolve(null)
      } else {
        promise.resolve(
          Arguments.createMap().apply {
            putString("origin", p.origin)
            putString("bearer", p.bearer)
            putDouble("principalId", p.principalId.toDouble())
            putString("name", p.name)
          },
        )
      }
    }
  }

  // At open, after a fresh channel list: withdraw the notifications of
  // channels no longer in it, for the session's own profile only.
  @ReactMethod
  fun reconcile(origin: String, principalId: Double, channelIds: ReadableArray, promise: Promise) {
    val id = principalId.toLong()
    val visible = HashSet<Long>()
    for (i in 0 until channelIds.size()) {
      val v = channelIds.getDouble(i)
      if (v == Math.floor(v) && v > 0) visible.add(v.toLong())
    }
    if (id.toDouble() == principalId && id > 0) PushController.reconcile(context, origin, id, visible)
    promise.resolve(null)
  }

  // What the app knows about the person, whenever it learns it: {preview,
  // blocked}, either absent when it is not what changed (#3338,
  // PushController.tell). For the session's own profile only.
  @ReactMethod
  fun tell(origin: String, principalId: Double, told: ReadableMap, promise: Promise) {
    val id = principalId.toLong()
    if (id.toDouble() == principalId && id > 0) PushController.tell(context, origin, id, previewOf(told), blockedOf(told))
    promise.resolve(null)
  }

  private fun previewOf(told: ReadableMap): Boolean? = if (told.hasKey("preview") && !told.isNull("preview")) told.getBoolean("preview") else null

  private fun blockedOf(told: ReadableMap): Set<Long>? {
    val ids = if (told.hasKey("blocked") && !told.isNull("blocked")) told.getArray("blocked") else null
    return ids?.let { a -> (0 until a.size()).map { a.getDouble(it).toLong() }.toSet() }
  }

  // The tap that opened or resumed the app, once: where it points and whose
  // it is. The token came from MainActivity's intent and is looked up here;
  // an unknown, used or expired token answers null.
  @ReactMethod
  fun takeTap(promise: Promise) {
    val token = PushTaps.take()
    if (token == null) {
      promise.resolve(null)
      return
    }
    var t: StoredTap? = null
    PushController.run(finally = {
      val t = t
      if (t == null) {
        promise.resolve(null)
      } else {
        promise.resolve(
          Arguments.createMap().apply {
            putString("origin", t.origin)
            putDouble("principalId", t.principalId.toDouble())
            putString("kind", t.kind)
            putDouble("contextId", t.contextId.toDouble())
            // Absent for a missed call.
            t.messageId?.let { putDouble("messageId", it.toDouble()) }
          },
        )
      }
    }) { t = PushStore(context).takeTap(token, System.currentTimeMillis()) }
  }

  // Required by NativeEventEmitter.
  @ReactMethod
  fun addListener(@Suppress("UNUSED_PARAMETER") eventName: String) = Unit

  @ReactMethod
  fun removeListeners(@Suppress("UNUSED_PARAMETER") count: Double) = Unit

  companion object {
    const val NAME = "ConchPush"
    const val EVENT = "ConchPushEvent"
  }
}

// The token of the last notification tap, from MainActivity, until
// JavaScript takes it. Only a token: the target stays in PushStore.
object PushTaps {
  @Volatile var listener: (() -> Unit)? = null

  private var pending: String? = null

  @Synchronized
  fun set(token: String) {
    // Only the form of a token PushStore makes; anything else is ignored.
    if (token.length != 22 || !token.all { it in 'A'..'Z' || it in 'a'..'z' || it in '0'..'9' || it == '-' || it == '_' }) return
    pending = token
    listener?.invoke()
  }

  @Synchronized
  fun take(): String? {
    val t = pending
    pending = null
    return t
  }
}
