package com.conchspike.push

import android.app.Activity
import android.content.Context
import android.content.pm.ApplicationInfo
import android.os.Handler
import android.os.Looper
import android.os.PowerManager
import com.conchspike.push.core.Answer
import com.conchspike.push.core.DrainEnd
import com.conchspike.push.core.EndpointStep
import com.conchspike.push.core.EnrolPort
import com.conchspike.push.core.Enrolled
import com.conchspike.push.core.FetchResult
import com.conchspike.push.core.Gate
import com.conchspike.push.core.Generic
import com.conchspike.push.core.LiveProfile
import com.conchspike.push.core.Recognition
import com.conchspike.push.core.Registered
import com.conchspike.push.core.Rendered
import com.conchspike.push.core.Reply
import com.conchspike.push.core.SeenCall
import com.conchspike.push.core.SweepGate
import com.conchspike.push.core.SweepPort
import com.conchspike.push.core.Told
import com.conchspike.push.core.answerOf
import com.conchspike.push.core.endpointStep
import com.conchspike.push.core.enrol
import com.conchspike.push.core.errorCode
import com.conchspike.push.core.fetchPending
import com.conchspike.push.core.mayKeep
import com.conchspike.push.core.originOk
import com.conchspike.push.core.parseOwnRegistrations
import com.conchspike.push.core.parseRegistration
import com.conchspike.push.core.prime
import com.conchspike.push.core.recogniseWake
import com.conchspike.push.core.registrationBody
import com.conchspike.push.core.retired
import com.conchspike.push.core.sweep
import com.conchspike.push.core.validEndpoint
import com.conchspike.push.core.validKeys
import com.conchspike.push.core.validRegistrationId
import java.net.URI
import java.util.UUID
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean
import org.unifiedpush.android.connector.FailedReason
import org.unifiedpush.android.connector.UnifiedPush
import org.unifiedpush.android.connector.data.PushEndpoint
import org.unifiedpush.android.connector.data.PushMessage

// The push path's lifecycle (#2866; docs/design/mobile-notifications.md §4.3,
// §5.3, §5.4, §6.4): turning notifications on and off, the distributor's
// events, the wake, and sign-out. Every step runs on one thread, in order,
// so the store never sees two writers.
//
// One profile at a time: the spike signs in to one server and account. The
// core (push/core) is written for many; the store holds one.
//
// A sign-in being turned on is held in memory only (pending, below), never
// in the store, until its first registration has answered 2xx and a whoami
// asked with the same bearer says it is a member's (core enrol; #2875
// revokes at promotion every credential that ever held a registration, so a
// bearer kept without one would survive a promotion). A process that dies
// before then keeps nothing; the person turns notifications on again.
//
// So the kept sign-in exists only once notifications are on, and while a
// kept one registers again (refresh: state pending, a bearer that has held a
// registration). Every terminal failure (no distributor, the distributor or
// the server refusing, the distributor dropping the app) deletes it, as
// sign-out and a 401 do; a failure while turning on keeps nothing to delete.
object PushController {
  private val executor = Executors.newSingleThreadScheduledExecutor()
  private val main = Handler(Looper.getMainLooper())
  private val gate = SweepGate()

  // The sign-in being turned on, not yet registered: memory only, read and
  // written on the push thread only. failure is the last turn-on's failure,
  // for status (state failed and its reason; no credential).
  private var pending: Profile? = null
  private var failure: String? = null

  // Told of a state change, for the app's settings screen (ConchPushModule).
  @Volatile var listener: ((state: String, reason: String?) -> Unit)? = null

  private const val INSTANCE_PREFIX = "conch-"
  private const val MESSAGE_FOR_DISTRIBUTOR = "Conch"
  private const val PRIME_ROUNDS = 4

  private fun emit(state: String, reason: String?) {
    listener?.invoke(state, reason)
  }

  private fun debuggable(ctx: Context): Boolean = (ctx.applicationInfo.flags and ApplicationInfo.FLAG_DEBUGGABLE) != 0

  private fun label(origin: String): String =
    try {
      URI(origin).host ?: "your server"
    } catch (e: Exception) {
      "your server"
    }

  // run does task on the push thread. finally, when given, always runs after
  // it, even when the task throws: a caller waiting on a promise is answered.
  fun run(finally: (() -> Unit)? = null, task: () -> Unit) {
    executor.execute {
      try {
        task()
      } catch (e: Exception) {
        // Never let one bad event stop the thread; nothing here is logged
        // with a URL or a credential.
        android.util.Log.w("ConchPush", "push task failed: ${e.javaClass.simpleName}")
      } finally {
        finally?.invoke()
      }
    }
  }

  // ---- turning notifications on

  // enable holds the sign-in in memory (pending), picks the distributor and
  // asks it for an endpoint; the registration with conchd, the whoami check
  // and only then the store's write follow in onNewEndpoint (enrolPending).
  // done gets, once, "pending", "no_distributor", "refused_role" or
  // "refused".
  //
  // role is from a whoami JavaScript made just before: a missing or
  // non-member role is refused here, before anything is asked of the
  // distributor. It is checked again after the registration, with the
  // bearer itself (core enrol), and PushStore.save checks it a third time.
  fun enable(
    ctx: Context,
    activity: Activity?,
    origin: String,
    bearer: String,
    principalId: Long,
    name: String,
    role: String?,
    vapid: String,
    quiet: Boolean,
    told: Told,
    done: (String) -> Unit,
  ) {
    val answered = AtomicBoolean(false)
    val answer = { a: String -> if (answered.compareAndSet(false, true)) done(a) }
    // Set once the main thread owns the answer; until then a throw answers
    // "refused" from the run's finally.
    val handedOff = AtomicBoolean(false)
    run(finally = { if (!handedOff.get()) answer("refused") }) {
      val app = ctx.applicationContext
      val store = PushStore(app)
      if (!mayKeep(role)) {
        answer("refused_role")
        return@run
      }
      if (!originOk(origin, debuggable(app)) || bearer.isEmpty()) {
        answer("refused")
        return@run
      }
      // A kept sign-in, for this account or another, is retired first, its
      // registration deleted with its own bearer: the new bearer goes through
      // the whole first registration, and another account's registration
      // never wakes this phone for the new one. An earlier turn-on still
      // waiting is dropped.
      store.profile()?.let { retire(app, store, it, deleteRemote = true) }
      dropPending(app)
      failure = null
      val fresh =
        Profile(
          key = UUID.randomUUID().toString(),
          instance = INSTANCE_PREFIX + UUID.randomUUID().toString(),
          origin = origin,
          principalId = principalId,
          name = name,
          role = role ?: "",
          bearer = bearer,
          registrationId = null,
          fingerprint = null,
          cursor = null,
          quiet = quiet,
          vapid = vapid,
          state = "pending",
          reason = null,
          told = told,
        )
      // Memory only: nothing is written until enrolPending keeps it.
      pending = fresh
      // From here the answer comes from the main thread.
      handedOff.set(true)
      main.post {
        val register = {
          try {
            UnifiedPush.register(app, fresh.instance, MESSAGE_FOR_DISTRIBUTOR, vapid)
            answer("pending")
          } catch (e: Exception) {
            run { pendingFailed(app, fresh, "vapid") }
            answer("refused")
          }
        }
        val none = {
          run { pendingFailed(app, fresh, "no_distributor") }
          answer("no_distributor")
        }
        try {
          if (activity != null) {
            UnifiedPush.tryUseCurrentOrDefaultDistributor(activity) { ok -> if (ok) register() else none() }
          } else {
            val current = UnifiedPush.getAckDistributor(app)
            val all = UnifiedPush.getDistributors(app).filter { it != app.packageName }
            when {
              current != null -> register()
              all.size == 1 -> {
                UnifiedPush.saveDistributor(app, all[0])
                register()
              }
              else -> none()
            }
          }
        } catch (e: Exception) {
          none()
        }
      }
    }
  }

  // primeCursor moves the cursor past what is already pending, showing
  // nothing: turning notifications on is not a burst of old alerts. It runs
  // on the kept profile, right after enrolPending keeps it.
  private fun primeCursor(ctx: Context, store: PushStore) {
    repeat(PRIME_ROUNDS) {
      val p = store.profile() ?: return
      val end = prime(live(p), Port(ctx, store, show = false))
      if (end != DrainEnd.CAPPED) return
    }
  }

  private fun setState(store: PushStore, state: String, reason: String?) {
    val p = store.profile() ?: return
    store.save(p.copy(state = state, reason = reason))
    emit(state, reason)
  }

  // terminal: notifications cannot work without the person acting, so the
  // kept sign-in goes, and the server's registration with it.
  private fun terminal(ctx: Context, store: PushStore, reason: String) {
    store.profile()?.let { retire(ctx, store, it, deleteRemote = true) }
    emit("failed", reason)
  }

  // dropPending forgets a turn-on still waiting, and tells the distributor to
  // drop its instance. It holds no registration (enrolPending either keeps it
  // or deletes the one it made), so there is nothing on the server to end.
  private fun dropPending(ctx: Context) {
    val p = pending ?: return
    pending = null
    try {
      UnifiedPush.unregister(ctx, p.instance)
    } catch (e: Exception) {
      // No distributor left to tell: nothing to undo.
    }
  }

  // pendingFailed ends the turn-on p, if it is still the one waiting: nothing
  // was kept, so nothing is deleted from the store.
  private fun pendingFailed(ctx: Context, p: Profile, reason: String) {
    if (pending?.instance != p.instance) return
    dropPending(ctx)
    failure = reason
    emit("failed", reason)
  }

  // ---- the distributor's events (ConchPushService)

  fun onNewEndpoint(ctx: Context, endpoint: PushEndpoint, instance: String) = run {
    val app = ctx.applicationContext
    val store = PushStore(app)
    val waiting = pending
    if (waiting != null && waiting.instance == instance) {
      enrolPending(app, store, waiting, endpoint)
      return@run
    }
    // A kept profile: its bearer has held a registration already, so the
    // server ends it at a promotion; a rotation or a registration made again
    // (refresh) uses it as kept.
    val p = store.profile()
    if (p == null || p.instance != instance) {
      // An instance this phone no longer uses: let the distributor drop it.
      UnifiedPush.unregister(app, instance)
      return@run
    }
    val keys = endpoint.pubKeySet
    if (keys == null || !validEndpoint(endpoint.url) || !validKeys(keys.pubKey, keys.auth)) {
      terminal(app, store, "endpoint_refused")
      return@run
    }
    val body = registrationBody(app.packageName, endpoint.url, keys.pubKey, keys.auth)
    var reply: HttpReply? = null
    var answer: Answer
    val step = endpointStep(p.registrationId)
    if (step is EndpointStep.Put) {
      // The endpoint rotated: the same registration gets the new target.
      reply = ConchHttp.call(p.origin, "PUT", "/v1/push/registrations/${step.id}", p.bearer, body)
      answer = answerOf(reply?.status, errorCode(reply?.body))
      if (answer == Answer.GONE) {
        store.saveTombstones(retired(store.tombstones(now()), step.id, now()))
        reply = null
      }
    } else {
      answer = Answer.GONE
    }
    if (reply == null && answer == Answer.GONE) {
      reply = ConchHttp.call(p.origin, "POST", "/v1/push/registrations", p.bearer, body)
      answer = answerOf(reply?.status, errorCode(reply?.body))
    }
    when (answer) {
      Answer.OK -> {
        val reg = reply?.body?.let(::parseRegistration)
        if (reg == null) {
          setState(store, "failed", "retry")
        } else {
          val cur = store.profile() ?: return@run
          if (cur.registrationId != null && cur.registrationId != reg.id) {
            store.saveTombstones(retired(store.tombstones(now()), cur.registrationId, now()))
          }
          store.save(cur.copy(registrationId = reg.id, fingerprint = reg.fingerprint, state = "on", reason = null))
          emit("on", null)
        }
      }
      Answer.SIGNED_OUT -> signedOut(app, store)
      Answer.REFUSED -> terminal(app, store, errorCode(reply?.body) ?: "refused")
      Answer.RETRY, Answer.GONE -> setState(store, "failed", "retry")
    }
  }

  // enrolPending makes the first registration of the turn-on p (core enrol):
  // the bearer's orphaned registrations deleted, the registration with the
  // in-memory bearer, then whoami with it, and only for a member the store's
  // write. Every other outcome keeps nothing; a registration made for a
  // non-member, or whose save threw, is deleted.
  private fun enrolPending(app: Context, store: PushStore, p: Profile, endpoint: PushEndpoint) {
    val keys = endpoint.pubKeySet
    if (keys == null || !validEndpoint(endpoint.url) || !validKeys(keys.pubKey, keys.auth)) {
      pendingFailed(app, p, "endpoint_refused")
      return
    }
    val body = registrationBody(app.packageName, endpoint.url, keys.pubKey, keys.auth)
    val port =
      object : EnrolPort {
        override fun mine(): Reply? = ConchHttp.call(p.origin, "GET", "/v1/push/registrations/mine", p.bearer)?.let { Reply(it.status, it.body) }

        override fun register(): Reply? = ConchHttp.call(p.origin, "POST", "/v1/push/registrations", p.bearer, body)?.let { Reply(it.status, it.body) }

        override fun whoami(): Reply? = ConchHttp.call(p.origin, "GET", "/v1/whoami", p.bearer)?.let { Reply(it.status, it.body) }

        override fun delete(id: String) {
          if (validRegistrationId(id)) ConchHttp.call(p.origin, "DELETE", "/v1/push/registrations/$id", p.bearer)
        }

        // pending is cleared only once the save has succeeded: a save that
        // throws leaves it for pendingFailed, after enrol deletes the
        // registration.
        override fun keep(reg: Registered) {
          store.save(p.copy(registrationId = reg.id, fingerprint = reg.fingerprint, state = "on", reason = null))
          pending = null
        }
      }
    when (val out = enrol(port, p.principalId)) {
      is Enrolled.Kept -> {
        primeCursor(app, store)
        emit("on", null)
      }
      Enrolled.SignedOut -> {
        dropPending(app)
        emit("signed_out", null)
      }
      is Enrolled.Withdrawn ->
        if (out.reason == "signed_out") {
          dropPending(app)
          emit("signed_out", null)
        } else {
          pendingFailed(app, p, out.reason)
        }
      is Enrolled.Refused -> pendingFailed(app, p, out.reason)
      Enrolled.Retry -> pendingFailed(app, p, "retry")
    }
  }

  fun onRegistrationFailed(ctx: Context, reason: FailedReason, instance: String) = run {
    val app = ctx.applicationContext
    val store = PushStore(app)
    val name = "distributor_" + reason.name.lowercase()
    val waiting = pending
    if (waiting != null && waiting.instance == instance) {
      // Turning on: nothing was kept, whatever the reason.
      pendingFailed(app, waiting, name)
      return@run
    }
    if (store.profile()?.instance != instance) return@run
    when (reason) {
      // The person must act (in ntfy), or the app was refused: terminal.
      FailedReason.ACTION_REQUIRED, FailedReason.VAPID_REQUIRED -> terminal(app, store, name)
      // No network, or an error worth another try at the next open.
      else -> setState(store, "failed", name)
    }
  }

  fun onUnregistered(ctx: Context, instance: String) = run {
    val app = ctx.applicationContext
    val store = PushStore(app)
    val waiting = pending
    if (waiting != null && waiting.instance == instance) {
      pendingFailed(app, waiting, "distributor_unregistered")
      return@run
    }
    val p = store.profile() ?: return@run
    if (p.instance != instance) return@run
    // The distributor dropped the app (ntfy uninstalled, or the person
    // removed the subscription): terminal.
    terminal(app, store, "distributor_unregistered")
  }

  // ---- the wake

  fun onMessage(ctx: Context, message: PushMessage, @Suppress("UNUSED_PARAMETER") instance: String) {
    val app = ctx.applicationContext
    val power = app.getSystemService(PowerManager::class.java)
    val lock = power.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "conch:wake").apply { acquire(60_000) }
    run(finally = { if (lock.isHeld) lock.release() }) {
      val store = PushStore(app)
      val p = store.profile()
      val profiles = if (p == null) emptyList() else listOf(live(p))
      // The instance is not trusted to pick a profile: the wake's id is
      // recognised against the store, and a recognised wake sweeps them all.
      val seen = recogniseWake(message.content, message.decrypted, profiles, store.tombstones(now()), now())
      if (seen == null || seen == Recognition.UNKNOWN) return@run
      when (val g = gate.admit(now())) {
        Gate.Run -> sweepAll(app)
        Gate.Fold -> Unit
        is Gate.Defer -> {
          val deferredLock = power.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, "conch:wake-deferred").apply { acquire(g.delayMs + 60_000) }
          executor.schedule({
            try {
              gate.ranDeferred(now())
              sweepAll(app)
            } catch (e: Exception) {
              android.util.Log.w("ConchPush", "push task failed: ${e.javaClass.simpleName}")
            } finally {
              if (deferredLock.isHeld) deferredLock.release()
            }
          }, g.delayMs, TimeUnit.MILLISECONDS)
        }
      }
    }
  }

  private fun sweepAll(ctx: Context) {
    val store = PushStore(ctx)
    val p = store.profile() ?: return
    sweep(live(p), Port(ctx, store, show = true))
  }

  private fun live(p: Profile) = LiveProfile(p.key, label(p.origin), p.registrationId, p.cursor, p.quiet, p.told, p.seenCalls)

  // The core's port: the feed with the stored credential, the notifier, the
  // store. show=false is prime.
  private class Port(val ctx: Context, val store: PushStore, val show: Boolean) : SweepPort {
    private val notifier = Notifier(ctx, store)

    private fun current(profile: LiveProfile): Profile? = store.profile()?.takeIf { it.key == profile.key }

    override fun fetch(profile: LiveProfile, after: String?): FetchResult {
      val p = current(profile) ?: return FetchResult.Failed
      return fetchPending(after) { path -> ConchHttp.call(p.origin, "GET", path, p.bearer)?.let { Reply(it.status, it.body) } }
    }

    override fun post(profile: LiveProfile, rendered: Rendered) {
      val p = current(profile) ?: return
      if (show) notifier.post(p, rendered, now())
    }

    override fun saveCursor(profile: LiveProfile, cursor: String) {
      val p = current(profile) ?: return
      store.save(p.copy(cursor = cursor))
    }

    override fun saveCalls(profile: LiveProfile, seen: List<SeenCall>) {
      val p = current(profile) ?: return
      store.save(p.copy(seenCalls = seen))
    }

    override fun signedOut(profile: LiveProfile) {
      if (current(profile) != null) signedOut(ctx, store)
    }

    override fun generic(profile: LiveProfile, line: Generic) {
      val p = current(profile) ?: return
      if (show) notifier.generic(p, profile.label, line)
    }
  }

  // ---- ending

  // signOut, before the app revokes its credential: everything local goes
  // first, then the server's registration is deleted while the credential
  // still works (§5.4). A turn-on still waiting is dropped. done always runs.
  fun signOut(ctx: Context, done: () -> Unit) =
    run(finally = done) {
      val app = ctx.applicationContext
      val store = PushStore(app)
      dropPending(app)
      failure = null
      store.profile()?.let { retire(app, store, it, deleteRemote = true) }
      emit("off", null)
    }

  // forget: the credential is already dead (a 401 the app saw), or is not to
  // be kept: the local state goes, with no request. done always runs.
  fun forget(ctx: Context, done: () -> Unit) =
    run(finally = done) {
      val app = ctx.applicationContext
      val store = PushStore(app)
      dropPending(app)
      failure = null
      store.profile()?.let { retire(app, store, it, deleteRemote = false) }
    }

  // status answers the state for the settings screen: the kept profile's,
  // else pending while a turn-on waits, else the last turn-on's failure,
  // else off. done always runs.
  fun status(ctx: Context, done: (state: String, reason: String?) -> Unit) {
    var state = "off"
    var reason: String? = null
    run(finally = { done(state, reason) }) {
      val p = PushStore(ctx.applicationContext).profile()
      when {
        p != null -> {
          state = p.state
          reason = p.reason
        }
        pending != null -> state = "pending"
        failure != null -> {
          state = "failed"
          reason = failure
        }
      }
    }
  }

  private fun signedOut(ctx: Context, store: PushStore) {
    store.profile()?.let { retire(ctx, store, it, deleteRemote = false) }
    emit("signed_out", null)
  }

  // retire ends a profile. The local state goes first (the tombstone, then the
  // kept sign-in and tap targets), so nothing that fails afterwards can leave
  // the credential on the phone; then the notifications, the distributor's
  // registration and, with the in-memory copy of the credential, the
  // server's.
  private fun retire(ctx: Context, store: PushStore, p: Profile, deleteRemote: Boolean) {
    store.saveTombstones(retired(store.tombstones(now()), p.registrationId, now()))
    store.clearProfile()
    try {
      Notifier(ctx, store).cancelProfile(p.key)
    } catch (e: Exception) {
      // Nothing shown to withdraw.
    }
    try {
      UnifiedPush.unregister(ctx, p.instance)
    } catch (e: Exception) {
      // No distributor left to tell: nothing to undo.
    }
    val id = p.registrationId
    if (deleteRemote && id != null && validRegistrationId(id)) {
      ConchHttp.call(p.origin, "DELETE", "/v1/push/registrations/$id", p.bearer)
    }
  }

  // ---- on open

  // storedSession answers the kept sign-in for the app to restore, only from
  // the states pending and on. Any other (a failure kept from an earlier
  // run) is ended here, and nothing is restored.
  fun storedSession(ctx: Context, done: (Profile?) -> Unit) {
    var out: Profile? = null
    run(finally = { done(out) }) {
      val app = ctx.applicationContext
      val store = PushStore(app)
      val p = store.profile() ?: return@run
      if (p.state == "on" || p.state == "pending") {
        out = p
      } else {
        retire(app, store, p, deleteRemote = true)
      }
    }
  }

  // reconcile withdraws the notifications of channels the fresh list no
  // longer has (§4.5), for the kept profile only when it is the session's.
  fun reconcile(ctx: Context, origin: String, principalId: Long, visible: Set<Long>) = run {
    val app = ctx.applicationContext
    val store = PushStore(app)
    val p = store.profile() ?: return@run
    if (p.origin != origin.trimEnd('/') || p.principalId != principalId) return@run
    Notifier(app, store).reconcile(p.key, visible)
  }

  // tell takes what the app knows about the person (#3338, core/Told.kt), for
  // the kept profile, or the one being turned on, only when it is the
  // session's; null leaves what is held. It asks the server nothing. Shown
  // notifications from people blocked now are withdrawn.
  fun tell(ctx: Context, origin: String, principalId: Long, preview: Boolean?, blocked: Set<Long>?) = run {
    val app = ctx.applicationContext
    val store = PushStore(app)
    val mine = { p: Profile -> p.origin == origin.trimEnd('/') && p.principalId == principalId }
    pending?.takeIf(mine)?.let { pending = it.copy(told = it.told.with(preview, blocked)) }
    val p = store.profile()?.takeIf(mine) ?: return@run
    val told = p.told.with(preview, blocked)
    if (told != p.told) store.save(p.copy(told = told))
    if (blocked != null) Notifier(app, store).withdrawBlocked(blocked)
  }

  // refresh runs when the app comes to the front with notifications on: a
  // permission turned off in Settings ends the registration (§6.4); a
  // registration the server no longer holds is made again.
  fun refresh(ctx: Context) = run {
    val app = ctx.applicationContext
    val store = PushStore(app)
    val p = store.profile() ?: return@run
    if (!Notifier(app, store).allowed()) {
      retire(app, store, p, deleteRemote = true)
      emit("denied", null)
      return@run
    }
    val id = p.registrationId ?: return@run
    val reply = ConchHttp.call(p.origin, "GET", "/v1/push/registrations/mine", p.bearer) ?: return@run
    when (answerOf(reply.status, errorCode(reply.body))) {
      Answer.SIGNED_OUT -> signedOut(app, store)
      Answer.OK -> {
        val mine = reply.body?.let(::parseOwnRegistrations) ?: return@run
        if (mine.none { it.id == id && it.fingerprint == p.fingerprint }) {
          // Ended on the server (stale, a lost VAPID key) or changed:
          // register again; onNewEndpoint POSTs.
          store.saveTombstones(retired(store.tombstones(now()), id, now()))
          store.save(p.copy(registrationId = null, fingerprint = null, state = "pending"))
          main.post { UnifiedPush.register(app, p.instance, MESSAGE_FOR_DISTRIBUTOR, p.vapid) }
        }
      }
      else -> Unit
    }
  }

  fun distributors(ctx: Context): Int = UnifiedPush.getDistributors(ctx.applicationContext).count { it != ctx.packageName }

  private fun now(): Long = System.currentTimeMillis()
}
