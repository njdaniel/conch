package com.conchspike.push.core

// The first registration of a sign-in not yet kept (#2866; #2875's security
// review). The server revokes, at a promotion to operator, every credential
// that has ever held a push registration; a credential that was kept on the
// phone but never registered would survive the promotion still able to act as
// an operator. So the phone keeps a bearer only once it holds a registration
// and a fresh whoami, asked with that same bearer after the registration's
// 2xx, says it is a member's:
//
//   0. GET  /v1/push/registrations/mine  the bearer's orphans, each DELETEd
//   1. POST /v1/push/registrations     with the bearer held in memory only
//   2. GET  /v1/whoami                 the same bearer; member, same principal
//   3. keep                            only now is the bearer persisted
//
// Step 0 is best effort: a turn-on that died after the server's 2xx, or a
// withdrawal whose DELETE failed, leaves a registration on the credential,
// and the server caps them per credential. Any whoami answer but a member's
// deletes the registration just made and keeps nothing, and so does a keep
// that throws (the Keystore failing, say); a refused or failed registration
// keeps nothing. Nothing here touches the store: the port's keep does, and
// only from step 3.

// Reply is an HTTP answer: the status and the body. Null where a port returns
// one means there was no answer.
data class Reply(val status: Int, val body: String?)

// What enrol asks of the platform, every request with the bearer being
// enrolled (never a stored one).
interface EnrolPort {
  // GET /v1/push/registrations/mine.
  fun mine(): Reply?

  // POST /v1/push/registrations with the registration body.
  fun register(): Reply?

  // GET /v1/whoami.
  fun whoami(): Reply?

  // DELETE /v1/push/registrations/{id}; best effort, the answer is not read.
  fun delete(id: String)

  // Persist the sign-in with its registration: the only write enrol makes.
  // A throw means nothing was kept; enrol then deletes the registration.
  fun keep(reg: Registered)
}

sealed interface Enrolled {
  // Registered, a member's: kept.
  data class Kept(val reg: Registered) : Enrolled

  // Registered, but whoami did not answer a member of this principal (or did
  // not answer at all): the registration was deleted and nothing kept.
  // Also a keep that threw. reason: "refused_role", "signed_out", "retry"
  // or "store".
  data class Withdrawn(val reason: String) : Enrolled

  // The registration route answered 401: the credential is dead.
  object SignedOut : Enrolled

  // The registration route refused for good; reason is its error code.
  data class Refused(val reason: String) : Enrolled

  // No answer, a 5xx or 429, or a 2xx that is not a registration.
  object Retry : Enrolled
}

// whoamiKeeps: a whoami answer is a member's, for this principal. Anything
// else, an unreadable answer included, is not.
fun whoamiKeeps(reply: Reply?, principalId: Long): Boolean {
  if (reply == null || reply.status != 200) return false
  val o = Json.parse(reply.body ?: return false) as? JObj ?: return false
  return o.long("id") == principalId && mayKeep(o.str("role"))
}

fun enrol(port: EnrolPort, principalId: Long): Enrolled {
  // Orphans first, so they never hold the cap against this registration.
  val mine = port.mine()
  if (mine != null && mine.status == 200) {
    mine.body?.let(::parseOwnRegistrations)?.forEach { port.delete(it.id) }
  }
  val reply = port.register()
  return when (answerOf(reply?.status, errorCode(reply?.body))) {
    Answer.OK -> {
      // A 2xx that is not a registration names no id to delete; the bearer is
      // not kept, so nothing on the phone outlives it.
      val reg = reply?.body?.let(::parseRegistration) ?: return Enrolled.Retry
      val who = port.whoami()
      if (whoamiKeeps(who, principalId)) {
        try {
          port.keep(reg)
          Enrolled.Kept(reg)
        } catch (e: Exception) {
          port.delete(reg.id)
          Enrolled.Withdrawn("store")
        }
      } else {
        port.delete(reg.id)
        Enrolled.Withdrawn(
          when {
            who == null || who.status == 429 || who.status >= 500 -> "retry"
            who.status == 401 -> "signed_out"
            else -> "refused_role"
          },
        )
      }
    }
    Answer.SIGNED_OUT -> Enrolled.SignedOut
    Answer.REFUSED -> Enrolled.Refused(errorCode(reply?.body) ?: "refused")
    Answer.RETRY, Answer.GONE -> Enrolled.Retry
  }
}
