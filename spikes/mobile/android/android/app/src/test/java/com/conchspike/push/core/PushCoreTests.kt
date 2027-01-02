package com.conchspike.push.core

import java.io.File
import kotlin.system.exitProcess

// The push core's JVM tests (#2866). They run with `./gradlew pushCoreTest`
// (app/build.gradle), on the build machine, with no device, network or test
// framework: a JUnit dependency would be a new dependency, so this file is
// its own small runner. Each case is a name and a block; a failed check
// throws, the runner counts it and the task fails.

private var failures = 0
private var passed = 0

private fun case(name: String, body: () -> Unit) {
  try {
    body()
    passed++
  } catch (e: Throwable) {
    failures++
    println("FAIL: $name: ${e.message ?: e}")
  }
}

private fun eq(want: Any?, got: Any?, what: String = "") {
  if (want != got) throw AssertionError("$what: want <$want>, got <$got>")
}

private fun yes(v: Boolean, what: String) {
  if (!v) throw AssertionError(what)
}

// A registration id as the server makes one: 32 random bytes, base64url.
private const val ID_A = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
private const val ID_B = "HyAhIiMkJSYnKCkqKywtLi8wMTIzNDU2Nzg5Ojs8PT4"
private const val ID_C = "Pj9AQUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVpbXF0"

private fun wake(id: String) = """{"schema":"conch.push_wake.v1","registration":"$id"}""".toByteArray()

private fun channelSummary(message: Long, kind: String = "mention", extra: String = "") =
  """{"schema":"conch.notification_summary.v2","context":{"kind":"channel","channel_id":7,"channel_name":"ops"},""" +
    """"message_id":$message,"posted_at":"2026-12-14T10:00:00Z","kind":"$kind","author_id":3,"author_name":"ann"$extra}"""

private fun directSummary(message: Long, author: Long = 3, extra: String = "") =
  """{"schema":"conch.notification_summary.v2","context":{"kind":"direct","conversation_id":12},""" +
    """"message_id":$message,"posted_at":"2026-12-14T10:00:00Z","kind":"direct","author_id":$author,"author_name":"ann"$extra}"""

// The attempt ids the tests use: 22 characters, as the server makes them.
private fun callId(n: Long) = "call_" + n.toString().padStart(17, '0')

private fun missedCall(n: Long, caller: Long = 3, revision: Long = 2, name: String? = "ann") =
  """{"schema":"conch.missed_call_notification.v1","call_id":"${callId(n)}","revision":$revision,"conversation_id":12,"caller_id":$caller,""" +
    (if (name == null) "" else """"caller_name":"$name",""") + """"missed_at":"2026-12-14T10:00:00Z"}"""

private fun page(summaries: List<String>, cursor: String?, more: Boolean, calls: List<String> = emptyList()): String {
  val c = if (cursor == null) "" else ""","cursor":"$cursor""""
  val m = if (calls.isEmpty()) "" else ""","missed_calls":[${calls.joinToString(",")}]"""
  return """{"summaries":[${summaries.joinToString(",")}]$m$c,"more":$more}"""
}

// A fake port: each profile's feed is a list of pages; what was posted, saved
// and signed out is recorded, with the credential (the profile key) of every
// fetch.
private class FakePort(val feeds: Map<String, List<FetchResult>>) : SweepPort {
  val fetches = mutableListOf<Pair<String, String?>>()
  val posted = mutableListOf<Pair<String, Rendered>>()
  val saved = mutableListOf<Pair<String, String>>()
  val signedOut = mutableListOf<String>()
  val generic = mutableListOf<Pair<String, Generic>>()
  val calls = mutableListOf<List<SeenCall>>()
  private val served = mutableMapOf<String, Int>()

  override fun fetch(profile: LiveProfile, after: String?): FetchResult {
    fetches += profile.key to after
    val n = served.getOrDefault(profile.key, 0)
    served[profile.key] = n + 1
    return feeds[profile.key]?.getOrNull(n) ?: FetchResult.Failed
  }

  override fun post(profile: LiveProfile, rendered: Rendered) {
    posted += profile.key to rendered
  }

  override fun saveCursor(profile: LiveProfile, cursor: String) {
    saved += profile.key to cursor
  }

  override fun saveCalls(profile: LiveProfile, seen: List<SeenCall>) {
    calls += seen
  }

  override fun signedOut(profile: LiveProfile) {
    signedOut += profile.key
  }

  override fun generic(profile: LiveProfile, line: Generic) {
    generic += profile.key to line
  }
}

// A fake enrol port: the answers it gives, and every call in order, the
// store's write ("keep") among them.
private class FakeEnrol(
  val registered: Reply?,
  val who: Reply?,
  val held: Reply? = Reply(200, """{"registrations":[]}"""),
  val keepThrows: Boolean = false,
) : EnrolPort {
  val calls = mutableListOf<String>()
  var kept: Registered? = null

  override fun mine(): Reply? {
    calls += "mine"
    return held
  }

  override fun register(): Reply? {
    calls += "register"
    return registered
  }

  override fun whoami(): Reply? {
    calls += "whoami"
    return who
  }

  override fun delete(id: String) {
    calls += "delete $id"
  }

  override fun keep(reg: Registered) {
    calls += "keep"
    if (keepThrows) throw IllegalStateException("keystore")
    kept = reg
  }
}

private const val FP = "0123456789abcdef"

private fun registration(id: String) =
  Reply(201, """{"id":"$id","transport":"webpush","platform":"android","target_fingerprint":"$FP"}""")

private fun ownRegistration(id: String) = """{"id":"$id","transport":"webpush","platform":"android","target_fingerprint":"$FP"}"""

private fun who(id: Long, role: String) = Reply(200, """{"id":$id,"kind":"human","name":"ann","role":"$role"}""")

private fun ok(body: String) = FetchResult.Ok(parsePage(body) ?: throw AssertionError("fixture page did not parse: $body"))

private fun profile(key: String, id: String?, quiet: Boolean = false, told: Told = Told(false, emptySet())) =
  LiveProfile(key, "$key.example", id, null, quiet, told)

// sweptWith is one wake over a feed of pages, with what the app told.
private fun sweptWith(told: Told, vararg pages: String, quiet: Boolean = false, seen: List<SeenCall> = emptyList()): FakePort {
  val port = FakePort(mapOf("a" to pages.map(::ok)))
  sweep(profile("a", ID_A, quiet, told).copy(seenCalls = seen), port)
  return port
}

// A phone and its server, for wakes, pages, blocks, switches, restarts and taps
// in any order. The server's feed is a list of entries, and its cursor is a
// position in it. What the phone keeps goes through its JSON at every wake, as
// with a process that had ended.
private class Entry(val json: String, val call: Boolean, val person: Long, val key: String)

private class End : Exception()

private class Phone(val random: java.util.Random) : SweepPort {
  val feed = mutableListOf<Entry>()
  val paths = mutableListOf<String>()
  val posts = mutableMapOf<String, Int>()
  val shade = mutableMapOf<String, Rendered>()
  val generic = mutableListOf<Generic>()
  var blocked = emptySet<Long>()
  var preview = false
  var failures = 0
  private var told = toldJson(Told(false, emptySet()))
  private var calls = "[]"
  private var cursor: String? = null

  private fun held() = readTold(Json.parse(told) as JObj)

  fun wake() {
    val p = profile("a", ID_A, told = held()).copy(cursor = cursor, seenCalls = readSeen(Json.parse(calls) as JArr))
    try {
      sweep(p, this)
    } catch (e: End) {
      // The process ended before the cursor was kept.
    }
  }

  // tell is the app, open, handing over what it knows.
  fun tell() {
    told = toldJson(held().with(preview, blocked))
    for (tag in blockedTags(shade.values.mapNotNull { r -> r.tap.person?.let { Shown(r.key, it) } }, blocked)) shade.remove(tag)
  }

  override fun fetch(profile: LiveProfile, after: String?): FetchResult =
    fetchPending(after) { path ->
      paths += path
      if (random.nextInt(8) == 0) {
        failures++
        null
      } else {
        val from = path.substringAfter("?after=p", "0").toInt()
        val to = minOf(feed.size, from + 1 + random.nextInt(3))
        val part = feed.subList(from, to)
        Reply(200, page(part.filter { !it.call }.map { it.json }, "p$to", to < feed.size, part.filter { it.call }.map { it.json }))
      }
    }

  override fun post(profile: LiveProfile, rendered: Rendered) {
    val person = rendered.tap.person!!
    yes(person !in held().blocked!!, "nothing from a blocked person")
    eq(rendered.publicVersion == Public.MISSED_CALL && held().preview == true, rendered.line.startsWith("From "), "a caller is named with preview on only")
    yes(!rendered.publicVersion.line.contains("ann"), "the public version names nobody")
    posts.merge(rendered.key, 1, Int::plus)
    shade[rendered.key] = rendered
  }

  override fun saveCursor(profile: LiveProfile, cursor: String) {
    if (random.nextInt(8) == 0) throw End()
    this.cursor = cursor
  }

  override fun saveCalls(profile: LiveProfile, seen: List<SeenCall>) {
    calls = seenJson(seen)
  }

  override fun signedOut(profile: LiveProfile) = throw AssertionError("signed out")

  override fun generic(profile: LiveProfile, line: Generic) {
    generic += line
  }

  fun drained() = cursor == "p${feed.size}"
}

fun main() {
  // ---- JSON
  case("json reads a document") {
    val o = Json.parse("""{"a":[1,true,null,"x\u00e9"],"b":{"c":-2}}""") as JObj
    eq("xé", ((o.arr("a")!!.items[3]) as JStr).value)
    eq(-2L, o.obj("b")!!.long("c"))
  }
  case("json refuses a duplicate key, trailing bytes, deep nesting and lone surrogates") {
    eq(null, Json.parse("""{"a":1,"a":2}"""))
    eq(null, Json.parse("""{"a":1} x"""))
    eq(null, Json.parse("[".repeat(40) + "]".repeat(40)))
    eq(null, Json.parse("\"\\ud800\""))
    eq(null, Json.parse("{'a':1}"))
    eq(null, Json.parse("01"))
    eq(null, Json.parse(""))
  }
  case("json integers are safe integers only") {
    eq(9_007_199_254_740_991L, JNum("9007199254740991").long)
    eq(null, JNum("9007199254740992").long)
    eq(null, JNum("1.0").long)
    eq(null, JNum("1e3").long)
  }
  case("json quote escapes everything outside printable ASCII") {
    eq("\"a\\\"b\\\\c\\n\\u00e9\\u202e\"", Json.quote("a\"b\\c\né\u202e"))
  }

  // ---- the wake
  case("a well-formed, decrypted wake gives its registration id") {
    eq(ID_A, parseWake(wake(ID_A), decrypted = true))
  }
  case("a wake the connector could not decrypt is dropped") {
    eq(null, parseWake(wake(ID_A), decrypted = false))
  }
  case("a tampered wake is dropped whole") {
    val tampered =
      listOf(
        """{"schema":"conch.push_wake.v1","registration":"$ID_A","text":"hello"}""",
        """{"schema":"conch.push_wake.v1","registration":"$ID_A","channel":"ops"}""",
        """{"schema":"conch.push_wake.v2","registration":"$ID_A"}""",
        """{"registration":"$ID_A"}""",
        """{"schema":"conch.push_wake.v1","registration":"$ID_A=="}""",
        """{"schema":"conch.push_wake.v1","registration":"AAECAwQFBgcICQoLDA0ODw"}""".replace("Dw", "D"),
        """{"schema":"conch.push_wake.v1","registration":"short"}""",
        """{"schema":"conch.push_wake.v1","registration":42}""",
        """{"schema":"conch.push_wake.v1","registration":"$ID_A","registration":"$ID_B"}""",
        """["conch.push_wake.v1","$ID_A"]""",
        "Conch: new mention from ann in #ops",
      )
    for (t in tampered) eq(null, parseWake(t.toByteArray(), decrypted = true), t)
  }
  case("an oversized or non-UTF-8 wake is dropped") {
    val big = """{"schema":"conch.push_wake.v1","registration":"$ID_A"}""" + " ".repeat(MAX_WAKE_BYTES)
    eq(null, parseWake(big.toByteArray(), true))
    eq(null, parseWake(byteArrayOf(0xff.toByte(), 0xfe.toByte()), true))
    eq(null, parseWake(ByteArray(0), true))
  }
  case("registration ids follow the server's strict base64url") {
    yes(validRegistrationId(ID_A), "a server id")
    yes(!validRegistrationId("AAECAwQFBgcICQoLDA0ODw=="), "padding")
    yes(!validRegistrationId("AAECAwQFBgcICQoLDA0ODx"), "non-canonical last character")
    yes(!validRegistrationId("AAECAwQFBgcICQoLDA0O"), "fewer than 16 bytes")
    yes(!validRegistrationId("A".repeat(87)), "too long")
    yes(!validRegistrationId("AAECAwQFBgcICQoLDA0OD+8"), "standard alphabet")
  }

  // ---- recognition and tombstones
  case("a wake is live, a tombstone within 30 days, or unknown") {
    val now = 100L * 24 * 60 * 60 * 1000
    val stones = listOf(Tombstone(ID_B, now - 1000), Tombstone(ID_C, now - TOMBSTONE_MS))
    eq(Recognition.LIVE, recognise(ID_A, listOf(ID_A), stones, now))
    eq(Recognition.TOMBSTONE, recognise(ID_B, listOf(ID_A), stones, now))
    eq(Recognition.UNKNOWN, recognise(ID_C, listOf(ID_A), stones, now), "an expired tombstone")
    eq(Recognition.UNKNOWN, recognise(ID_C, emptyList(), emptyList(), now))
  }
  case("tombstones are pruned at 30 days and bounded") {
    val now = 100L * 24 * 60 * 60 * 1000
    var stones = emptyList<Tombstone>()
    stones = retired(stones, ID_A, now - TOMBSTONE_MS)
    stones = retired(stones, ID_B, now)
    eq(listOf(ID_B), stones.map { it.id })
    eq(stones, retired(stones, "not-an-id", now))
    eq(stones, retired(stones, null, now))
  }

  // ---- the feed
  case("a v2 page is read, with channel and direct contexts") {
    val p = parsePage(page(listOf(channelSummary(5), directSummary(6)), "c1", false))!!
    eq(2, p.summaries.size)
    eq(Context.Channel(7, "ops"), p.summaries[0].context)
    eq(Context.Direct(12), p.summaries[1].context)
    eq("c1", p.cursor)
  }
  case("a page that breaks the schema is refused whole") {
    val bad =
      listOf(
        page(listOf(channelSummary(5)), null, false),
        page(emptyList(), null, true),
        page(listOf(channelSummary(5)), "bad cursor!", false),
        page(listOf(channelSummary(5), channelSummary(5)), "c1", false),
        page(listOf(channelSummary(5, kind = "direct")), "c1", false),
        page(listOf(channelSummary(5, extra = ",\"text\":\"${"x".repeat(161)}\"")), "c1", false),
        page(List(21) { channelSummary(it + 1L) }, "c1", false),
        """{"summaries":null,"more":false}""",
        """{"more":false}""",
        page(listOf(channelSummary(5).replace("\"author_id\":3,", "")), "c1", false),
        page(listOf(channelSummary(5).replace("\"channel_id\":7,", "")), "c1", false),
        page(listOf(directSummary(6).replace(",\"conversation_id\":12", "")), "c1", false),
      )
    for (b in bad) eq(null, parsePage(b), b)
  }
  case("a key this build does not know, at any level, is ignored and shown nowhere (#3798)") {
    val url = "\"url\":\"https://evil.example\""
    val plain = page(listOf(channelSummary(5), directSummary(6)), "c1", false)
    // Every object of the page gets the key.
    val more = plain.replace("{", "{$url,")
    eq(5, more.split(url).size - 1)
    eq(parsePage(plain)!!, parsePage(more))
  }
  case("the server's page with a missed call moves the cursor and shows its message (#3798)") {
    val body = File("../../../../../pkg/schema/testdata/list-pending-notifications-response-v2-missed-call.json").readText()
    yes(body.contains("\"missed_calls\""), "the fixture has the list this build does not show")
    val saved = mutableListOf<String>()
    var shown = 0
    eq(DrainEnd.DONE, drain(null, { ok(body) }, { shown += it.summaries.size }, { saved += it }).end)
    eq(1, shown)
    eq(listOf("pf_Wn4-7RkQ"), saved)
  }
  case("a kind this build does not know is kept in a direct message too, and a known one still has to fit (#3798)") {
    fun direct(kind: String) = page(listOf(directSummary(6).replace("\"kind\":\"direct\",\"author_id\"", "\"kind\":\"$kind\",\"author_id\"")), "c1", false)
    val s = parsePage(direct("poll"))!!.summaries.single()
    eq("poll", s.kind)
    eq("New activity", render("k", s).line)
    for (k in listOf("message", "mention", "whisper")) eq(null, parsePage(direct(k)), k)
  }
  case("an unknown context is skipped and an unknown kind kept (the #2240 hook)") {
    val future =
      """{"schema":"conch.notification_summary.v2","context":{"kind":"call","call_id":9},"message_id":1,""" +
        """"posted_at":"2026-12-14T10:00:00Z","kind":"missed_call","author_id":3}"""
    val p = parsePage(page(listOf(future, channelSummary(5, kind = "missed_call")), "c1", false))!!
    eq(1, p.summaries.size)
    eq("missed_call", p.summaries[0].kind)
    eq("New activity", render("k", p.summaries[0]).line)
  }
  case("drain persists each cursor after its page is rendered, and stops at five pages") {
    val order = mutableListOf<String>()
    val pages = (1..7).map { ok(page(listOf(channelSummary(it.toLong())), "c$it", true)) }
    var n = 0
    val d = drain(null, { pages[n++] }, { order += "render ${it.cursor}" }, { order += "save $it" })
    eq(DrainEnd.CAPPED, d.end)
    eq(5, d.pages)
    eq(listOf("render c1", "save c1", "render c2", "save c2", "render c3", "save c3", "render c4", "save c4", "render c5", "save c5"), order)
  }
  case("drain stops on a 401, a failure, or a cursor that does not move") {
    eq(DrainEnd.UNAUTHORIZED, drain(null, { FetchResult.Unauthorized }, {}, {}).end)
    eq(DrainEnd.FAILED, drain(null, { FetchResult.Failed }, {}, {}).end)
    val stuck = ok(page(emptyList(), "c1", true))
    eq(DrainEnd.FAILED, drain("c1", { stuck }, {}, {}).end)
  }

  // ---- the sweep
  case("an unknown wake fetches nothing and shows nothing") {
    val port = FakePort(mapOf("a" to listOf(ok(page(listOf(channelSummary(5)), "c1", false)))))
    eq(Recognition.UNKNOWN, onWake(wake(ID_C), true, listOf(profile("a", ID_A)), emptyList(), 0, port))
    eq(0, port.fetches.size)
    eq(0, port.posted.size)
  }
  case("a tampered or undecrypted wake fetches nothing") {
    val port = FakePort(emptyMap())
    eq(null, onWake(wake(ID_A), false, listOf(profile("a", ID_A)), emptyList(), 0, port))
    eq(null, onWake("""{"schema":"conch.push_wake.v1","registration":"$ID_A","text":"x"}""".toByteArray(), true, listOf(profile("a", ID_A)), emptyList(), 0, port))
    eq(0, port.fetches.size)
  }
  case("a wake sweeps every live profile, each with its own credential and key") {
    val port =
      FakePort(
        mapOf(
          "a" to listOf(ok(page(listOf(channelSummary(5)), "ca", false))),
          "b" to listOf(ok(page(listOf(directSummary(9)), "cb", false))),
        ),
      )
    eq(Recognition.LIVE, onWake(wake(ID_B), true, listOf(profile("a", ID_A), profile("b", ID_B)), emptyList(), 0, port))
    eq(listOf("a" to null, "b" to null), port.fetches)
    eq(listOf("a", "b"), port.posted.map { it.first })
    // Every notification carries the profile it was fetched for, and nothing else.
    for ((key, r) in port.posted) {
      eq(key, r.tap.profile)
      yes(r.key.startsWith("$key|"), "the key is the profile's")
    }
    eq(listOf("a" to "ca", "b" to "cb"), port.saved)
  }
  case("a tombstoned wake still sweeps the live profiles") {
    val port = FakePort(mapOf("a" to listOf(ok(page(listOf(channelSummary(5)), "ca", false)))))
    eq(Recognition.TOMBSTONE, onWake(wake(ID_B), true, listOf(profile("a", ID_A)), listOf(Tombstone(ID_B, 0)), 1000, port))
    eq(1, port.posted.size)
  }
  case("a revoked credential (401) signs the profile out and shows nothing") {
    val port = FakePort(mapOf("a" to listOf(FetchResult.Unauthorized)))
    onWake(wake(ID_A), true, listOf(profile("a", ID_A)), emptyList(), 0, port)
    eq(listOf("a"), port.signedOut)
    eq(0, port.posted.size)
    eq(0, port.generic.size)
  }
  case("a stale wake (empty feed) shows nothing") {
    val port = FakePort(mapOf("a" to listOf(ok(page(emptyList(), null, false)))))
    onWake(wake(ID_A), true, listOf(profile("a", ID_A)), emptyList(), 0, port)
    eq(0, port.posted.size)
    eq(0, port.generic.size)
  }
  case("an older server's page, without missed_calls, is read and shown as before (#3338)") {
    eq(emptyList<MissedCall>(), parsePage(page(listOf(directSummary(6)), "c1", false))!!.missedCalls)
    val port = sweptWith(Told(false, emptySet()), page(listOf(directSummary(6)), "c1", false))
    eq(listOf("Direct message from ann"), port.posted.map { it.second.line })
    eq(0, port.generic.size)
    eq(0, port.calls.size)
  }
  case("a page's missed calls are read, and one that breaks the schema refuses the page (#3338)") {
    val body = File("../../../../../pkg/schema/testdata/list-pending-notifications-response-v2-missed-call.json").readText()
    eq(listOf(MissedCall("k3Vd9QmTz0Lp7XwR2aNcYb", 2, 12, 5, "Grace")), parsePage(body)!!.missedCalls)
    eq(null, parsePage(page(emptyList(), "c1", false, listOf(missedCall(1, name = null))))!!.missedCalls.single().callerName)
    val good = page(emptyList(), "c1", false, listOf(missedCall(1)))
    yes(parsePage(good) != null, "the good one")
    val bad =
      listOf(
        good.replace("notification.v1", "notification.v2"),
        good.replace(callId(1), "short"),
        good.replace(callId(1), callId(1) + "|x"),
        good.replace("\"revision\":2", "\"revision\":1"),
        good.replace("\"conversation_id\":12,", ""),
        good.replace("\"caller_id\":3,", ""),
        good.replace("\"caller_name\":\"ann\"", "\"caller_name\":7"),
        good.replace(",\"missed_at\":\"2026-12-14T10:00:00Z\"", ""),
        good.replace(",\"cursor\":\"c1\"", ""),
        """{"summaries":[],"missed_calls":{},"cursor":"c1","more":false}""",
        page(emptyList(), "c1", false, listOf(missedCall(1), missedCall(1, revision = 3))),
        page(List(11) { channelSummary(it + 1L) }, "c1", false, List(10) { missedCall(it + 1L) }),
      )
    for (b in bad) eq(null, parsePage(b), b)
  }
  case("a missed call names its caller with the preview switch on only; unknown is off (A5)") {
    for ((preview, line) in listOf(true to "From ann", false to "", null to "")) {
      val r = sweptWith(Told(preview, emptySet()), page(emptyList(), "c1", false, listOf(missedCall(1)))).posted.single().second
      eq("Missed call" to line, r.title to r.line, "preview $preview")
      eq(TapTarget("a", Context.Direct(12), null, 3), r.tap, "its tap")
    }
    // Someone with no name any more, or one that is nothing but hidden characters.
    for (name in listOf(null, "\\u202e\\u200b")) eq("", sweptWith(Told(true, emptySet()), page(emptyList(), "c1", false, listOf(missedCall(1, name = name)))).posted.single().second.line)
  }
  case("the public version names nobody and no place (#3338)") {
    val port = sweptWith(Told(true, emptySet()), page(listOf(channelSummary(5), directSummary(6, extra = ",\"text\":\"hi\"")), "c1", false, listOf(missedCall(1))))
    eq(listOf("New activity", "New message", "Missed call"), port.posted.map { it.second.publicVersion.line })
  }
  case("a notification's key, which Android logs, holds no conversation and no person (#3338)") {
    val port = sweptWith(Told(true, emptySet()), page(listOf(directSummary(6)), "c1", false, listOf(missedCall(1))))
    eq(listOf("a|d|6", "a|call|${callId(1)}"), port.posted.map { it.second.key })
  }
  case("one notification for each attempt: a page read again, a later wake, a restart (#3338)") {
    val told = Told(false, emptySet())
    val first = sweptWith(told, page(emptyList(), "c1", true, listOf(missedCall(1))), page(emptyList(), "c2", false, listOf(missedCall(1), missedCall(2))))
    eq(listOf(callId(1), callId(2)), first.posted.map { it.second.key.substringAfterLast('|') })
    val kept = readSeen(Json.parse(seenJson(first.calls.last())) as JArr)
    val again = sweptWith(told, page(emptyList(), "c2", false, listOf(missedCall(1), missedCall(2))), seen = kept)
    eq(0, again.posted.size)
    eq(0, again.generic.size)
    // A later revision of the attempt replaces its notification.
    val later = sweptWith(told, page(emptyList(), "c3", false, listOf(missedCall(1, revision = 3))), seen = kept)
    eq(listOf(first.posted[0].second.key), later.posted.map { it.second.key })
    eq(listOf(SeenCall(callId(2), 2), SeenCall(callId(1), 3)), later.calls.last())
  }
  case("the kept attempts are bounded, the newest stay, and a broken record is skipped") {
    var seen = emptyList<SeenCall>()
    for (n in 1L..300) seen = remembered(seen, listOf(MissedCall(callId(n), 2, 12, 3, null)))
    eq(MAX_SEEN_CALLS, seen.size)
    eq(SeenCall(callId(300), 2), seen.last())
    eq(listOf(SeenCall(callId(1), 2)), readSeen(Json.parse("""[{"id":"x","revision":2},7,{"id":"${callId(1)}","revision":2},{"id":"${callId(2)}"}]""") as JArr))
    eq(emptyList<SeenCall>(), readSeen(null))
  }
  case("nothing from a blocked person is shown, and nothing says so (#3338)") {
    val told = Told(true, setOf(3L))
    val both = page(listOf(directSummary(6)), "c1", false, listOf(missedCall(1)))
    val port = sweptWith(told, both)
    eq(0, port.posted.size)
    eq(0, port.generic.size)
    eq(listOf("a" to "c1"), port.saved)
    // Others are, beside them.
    val mixed = sweptWith(told, page(listOf(directSummary(6), directSummary(7, author = 4)), "c1", false, listOf(missedCall(1), missedCall(2, caller = 4))))
    eq(listOf("a|d|7", "a|call|${callId(2)}"), mixed.posted.map { it.second.key })
    eq(0, mixed.generic.size)
    // Unblocked later, the old call does not come back.
    eq(0, sweptWith(Told(true, emptySet()), page(emptyList(), "c1", false, listOf(missedCall(1))), seen = port.calls.last()).posted.size)
    // Five pages of them alone say nothing; with someone else's message they do.
    val pages = (1L..5).map { page(listOf(directSummary(it)), "c$it", true) }
    eq(0, sweptWith(told, *pages.toTypedArray()).generic.size)
    val other = pages.drop(1) + page(listOf(directSummary(9, author = 4)), "c9", true)
    eq(listOf("a" to Generic.MORE), sweptWith(told, *other.toTypedArray()).generic)
  }
  case("a channel's message is the server's to leave out: a blocked person's request for a decision still alerts") {
    eq(1, sweptWith(Told(false, setOf(3L)), page(listOf(channelSummary(5)), "c1", false)).posted.size)
  }
  case("with the blocks not known, one line that names nobody stands for messages and calls (#3338)") {
    for (quiet in listOf(false, true)) {
      val port = sweptWith(Told(true, null), page(listOf(directSummary(6), channelSummary(5)), "c1", false, listOf(missedCall(1))), quiet = quiet)
      eq(listOf("a|c7|5"), port.posted.map { it.second.key })
      eq(listOf("a" to Generic.UNCHECKED), port.generic)
      eq(0, sweptWith(Told(true, null), page(listOf(channelSummary(5)), "c1", false), quiet = quiet).generic.size)
    }
  }
  case("what the app told is kept as it was, and a broken record is not known (#3338)") {
    for (t in listOf(Told(), Told(true, emptySet()), Told(false, setOf(3L, 900L)))) eq(t, readTold(Json.parse(toldJson(t)) as JObj))
    eq(Told(), readTold(null))
    for (broken in listOf("""{"blocked":[3,"4"]}""", """{"blocked":[0]}""", """{"blocked":{}}""", """{"preview":"yes"}""")) eq(Told(), readTold(Json.parse(broken) as JObj), broken)
    eq(Told(true, setOf(3L)), Told(false, setOf(3L)).with(true, null))
    eq(Told(false, emptySet()), Told(false, setOf(3L)).with(null, emptySet()))
    yes(!Told(true, setOf(90417L)).toString().contains("90417"), "no id in a log line")
  }
  case("a block withdraws that person's notifications and nobody else's (#3338)") {
    val shown = listOf(Shown("a|d|6", 3), Shown("a|call|x", 3), Shown("a|d|7", 4))
    eq(listOf("a|d|6", "a|call|x"), blockedTags(shown, setOf(3L, 8L)))
    eq(emptyList<String>(), blockedTags(shown, emptySet()))
  }
  case("a notification still on the screen can be withdrawn, however old it is and however many came after it (#3338)") {
    val day = 24L * 60 * 60 * 1000
    val now = 30 * day
    fun kept(list: List<Pair<String, Long>>, showing: Set<String>) = keptTaps(list, showing, now, { it.first }, { it.second }).map { it.first }
    // The oldest two are still up; the many after them were dismissed.
    val many = listOf("old" to now - 20 * day, "first" to now - day) + (1..100).map { "n$it" to now - 1000 + it }
    val left = kept(many, setOf("old", "first"))
    eq(listOf("old", "first") + (37..100).map { "n$it" }, left)
    // Once dismissed, they go by age and by number.
    eq((37..100).map { "n$it" }, kept(many, emptySet()))
    eq(listOf("b"), kept(listOf("a" to now - 7 * day, "b" to now - 7 * day + 1, "c" to now + 1), emptySet()))
    eq(emptyList<String>(), kept(emptyList(), setOf("old")))
    // So a block finds it.
    eq(listOf("old"), blockedTags(left.map { Shown(it, if (it == "old") 3 else 4) }, setOf(3L)))
  }
  case("a wake asks for the pending feed and nothing else, a route that renews no sign-in (#3338, #2876)") {
    val asked = mutableListOf<String>()
    val answers = ArrayDeque(listOf(page(listOf(directSummary(6)), "c1", true, listOf(missedCall(1))), page(emptyList(), "c2", false, listOf(missedCall(2)))))
    val port =
      object : SweepPort by FakePort(emptyMap()) {
        override fun fetch(profile: LiveProfile, after: String?) =
          fetchPending(after) { path ->
            asked += path
            Reply(200, answers.removeFirst())
          }
      }
    eq(Recognition.LIVE, onWake(wake(ID_A), true, listOf(profile("a", ID_A, told = Told())), emptyList(), 0, port))
    eq(listOf("/v2/notifications/pending", "/v2/notifications/pending?after=c1"), asked)
    val routes = File("../../../../../internal/server/auth.go").readText().substringAfter("var wakeReadRoutes = ").substringBefore("\n}")
    yes(routes.contains("\"GET $PENDING_PATH\": "), "the server counts it as no use of the sign-in")
  }
  case("fetchPending reads a 401, a page, and everything else as a failure") {
    eq(FetchResult.Unauthorized, fetchPending(null) { Reply(401, null) })
    eq(ok(page(emptyList(), null, false)), fetchPending(null) { Reply(200, page(emptyList(), null, false)) })
    for (r in listOf(null, Reply(500, null), Reply(404, "{}"), Reply(200, null), Reply(200, "junk"))) eq(FetchResult.Failed, fetchPending(null) { r }, "$r")
  }
  case("wakes, blocks, switches, ended processes and dismissals in any order (#3338)") {
    for (seed in 1L..400) {
      val random = java.util.Random(seed)
      val phone = Phone(random)
      var n = 0L
      try {
        repeat(60) {
          // Nobody ever blocks 6.
          val person = 3L + random.nextInt(4)
          when (random.nextInt(9)) {
            0, 1 -> phone.feed += directSummary(++n, person).let { Entry(it, false, person, "a|d|$n") }
            2, 3 -> phone.feed += missedCall(++n, person).let { Entry(it, true, person, "a|call|${callId(n)}") }
            4, 5 -> phone.wake()
            6 -> if (person != 6L) phone.blocked = if (person in phone.blocked) phone.blocked - person else phone.blocked + person
            7 -> phone.preview = !phone.preview
            8 -> phone.shade.keys.firstOrNull()?.let { phone.shade.remove(it) }
          }
          // The app is opened now and then; until then the phone has what it was told.
          if (random.nextInt(3) == 0) {
            phone.tell()
            for (r in phone.shade.values) yes(r.tap.person !in phone.blocked, "a block withdraws")
          }
        }
        // With every block lifted, what comes now is shown, whoever it is from.
        phone.blocked = emptySet()
        phone.tell()
        val before = phone.feed.size
        for (person in 3L..5) phone.feed += missedCall(++n, person).let { Entry(it, true, person, "a|call|${callId(n)}") }
        repeat(400) { if (!phone.drained()) phone.wake() }
        yes(phone.drained(), "drained")
        for ((i, e) in phone.feed.withIndex()) {
          val times = phone.posts[e.key] ?: 0
          if (e.call) yes(times <= 1, "one notification for an attempt, got $times")
          if (e.person == 6L || i >= before) yes(times >= 1, "${e.key} is shown")
        }
        eq(setOf(PENDING_PATH), phone.paths.map { it.substringBefore('?') }.toSet())
        yes(phone.generic.count { it == Generic.UNREACHABLE } <= phone.failures, "a failed fetch alone says unreachable")
        yes(Generic.UNCHECKED !in phone.generic, "the blocks were known")
      } catch (e: AssertionError) {
        throw AssertionError("seed $seed: ${e.message}")
      }
    }
  }
  case("a failed fetch shows the generic line unless quiet_when_unreachable") {
    val loud = FakePort(emptyMap())
    onWake(wake(ID_A), true, listOf(profile("a", ID_A)), emptyList(), 0, loud)
    eq(listOf("a" to Generic.UNREACHABLE), loud.generic)
    val quiet = FakePort(emptyMap())
    onWake(wake(ID_A), true, listOf(profile("a", ID_A, quiet = true)), emptyList(), 0, quiet)
    eq(0, quiet.generic.size)
  }
  case("a capped drain shows the 'more' line") {
    val pages = (1..5).map { ok(page(listOf(channelSummary(it.toLong())), "c$it", true)) }
    val port = FakePort(mapOf("a" to pages))
    onWake(wake(ID_A), true, listOf(profile("a", ID_A)), emptyList(), 0, port)
    eq(5, port.posted.size)
    eq(listOf("a" to Generic.MORE), port.generic)
  }
  case("prime moves the cursor and shows nothing") {
    val port = FakePort(mapOf("a" to listOf(ok(page(listOf(channelSummary(5)), "ca", false)))))
    eq(DrainEnd.DONE, prime(profile("a", ID_A), port))
    eq(0, port.posted.size)
    eq(listOf("a" to "ca"), port.saved)
  }

  // ---- rendering
  case("the minimal preview: where, what and who, text only when the server sent it") {
    val s = parsePage(page(listOf(channelSummary(5)), "c1", false))!!.summaries[0]
    val r = render("k", s)
    eq("#ops", r.title)
    eq("ann mentioned you", r.line)
    eq("k|c7|5", r.key)
    val withText = parsePage(page(listOf(channelSummary(5, extra = ",\"text\":\"hi there\"")), "c1", false))!!.summaries[0]
    eq("ann mentioned you: hi there", render("k", withText).line)
    val dm = parsePage(page(listOf(directSummary(6)), "c1", false))!!.summaries[0]
    eq("Direct message", render("k", dm).title)
    eq("Direct message from ann", render("k", dm).line)
  }
  case("names lose control and direction characters and are bounded") {
    eq("annevil", clean("ann\u202eevil", 64))
    eq("a b", clean("a \n\t b", 64))
    eq(64, clean("x".repeat(200), 64).length)
    eq("", clean("\u0000\u200b", 64))
  }

  // ---- registration
  case("the registration body is a webpush, android CreatePushRegistrationRequestV1") {
    val p256 = "BA" + "A".repeat(85)
    val body = registrationBody("com.gankbears.conch", "https://ntfy.sh/upAbc?up=1", "$p256=", "AAAAAAAAAAAAAAAAAAAAAA==")
    val o = Json.parse(body) as JObj
    eq("webpush", o.str("transport"))
    eq("android", o.str("platform"))
    eq(p256, o.str("p256dh"))
    eq("AAAAAAAAAAAAAAAAAAAAAA", o.str("auth"))
    eq("https://ntfy.sh/upAbc?up=1", o.str("endpoint"))
  }
  case("endpoints are https, hosted, without userinfo or fragment, within the bound") {
    yes(validEndpoint("https://ntfy.sh/upAbc?up=1"), "ntfy")
    yes(!validEndpoint("http://ntfy.sh/upAbc"), "http")
    yes(!validEndpoint("https://user:pw@ntfy.sh/up"), "userinfo")
    yes(!validEndpoint("https://ntfy.sh/up#x"), "fragment")
    yes(!validEndpoint("https://ntfy.sh/" + "a".repeat(1000)), "too long")
    yes(!validEndpoint("https:///nohost"), "no host")
    yes(!validEndpoint("https://ntfy.sh/a b"), "space")
  }
  case("a registration answer is read only when it is ours") {
    val good = """{"id":"$ID_A","transport":"webpush","platform":"android","app":"com.gankbears.conch","target_fingerprint":"0123456789abcdef","created_at":"2026-12-14T10:00:00Z"}"""
    eq(Registered(ID_A, "0123456789abcdef"), parseRegistration(good))
    eq(null, parseRegistration(good.replace("android", "web")))
    eq(null, parseRegistration(good.replace("0123456789abcdef", "XYZ")))
    eq(null, parseRegistration(good.replace(ID_A, "nope")))
    eq(listOf(Registered(ID_A, "0123456789abcdef")), parseOwnRegistrations("""{"registrations":[$good]}"""))
    eq(emptyList<Registered>(), parseOwnRegistrations("""{"registrations":[]}"""))
  }
  case("push config needs webpush and a well-formed VAPID key") {
    val vapid = "B" + "A".repeat(86)
    eq(PushConfig(true, vapid), parseConfig("""{"transports":["webpush"],"vapid_public_key":"$vapid"}"""))
    eq(PushConfig(false, null), parseConfig("""{"transports":[]}"""))
    eq(PushConfig(false, null), parseConfig("""{"transports":["webpush"],"vapid_public_key":"short"}"""))
    eq(null, parseConfig("not json"))
  }
  case("answers: rotation becomes a POST when the server forgot the id; 401 signs out") {
    eq(Answer.OK, answerOf(201, null))
    eq(Answer.GONE, answerOf(404, "push_registration_not_found"))
    eq(Answer.REFUSED, answerOf(404, null))
    eq(Answer.SIGNED_OUT, answerOf(401, "unauthenticated"))
    eq(Answer.RETRY, answerOf(null, null))
    eq(Answer.RETRY, answerOf(503, null))
    eq(Answer.RETRY, answerOf(429, "rate_limited"))
    eq(Answer.REFUSED, answerOf(409, "push_not_configured"))
    eq(EndpointStep.Put(ID_A), endpointStep(ID_A))
    eq(EndpointStep.Post, endpointStep(null))
    eq(EndpointStep.Post, endpointStep("garbage"))
    eq("push_registration_not_found", errorCode("""{"code":"push_registration_not_found","message":"x"}"""))
  }
  case("a stored origin is https, or http only in a debuggable build") {
    yes(originOk("https://alpha.gankbears.com", false), "https")
    yes(originOk("https://alpha.gankbears.com:8443", false), "port")
    yes(!originOk("http://10.0.2.2:8080", false), "http in release")
    yes(originOk("http://10.0.2.2:8080", true), "http in debug")
    yes(!originOk("https://alpha.gankbears.com/app", false), "path")
    yes(!originOk("https://u@alpha.gankbears.com", false), "userinfo")
  }
  case("a refused kept record gives up only a well-formed registration id, for its tombstone") {
    eq(ID_A, refusedRegistrationId("""{"origin":"https://a.example","role":"operator","registration_id":"$ID_A"}"""))
    eq(ID_A, refusedRegistrationId("""{"registration_id":"$ID_A"}"""))
    eq(null, refusedRegistrationId("""{"registration_id":"short"}"""))
    eq(null, refusedRegistrationId("""{"registration_id":7}"""))
    eq(null, refusedRegistrationId("""{"origin":"https://a.example"}"""))
    eq(null, refusedRegistrationId("not json"))
    eq(null, refusedRegistrationId("""{"registration_id":"$ID_A","registration_id":"$ID_B"}"""))
  }
  case("only a member's sign-in is ever kept; a missing role is refused") {
    yes(mayKeep("member"), "member")
    yes(!mayKeep("operator"), "operator")
    yes(!mayKeep(null), "missing")
    yes(!mayKeep(""), "empty")
    yes(!mayKeep("Member"), "case")
  }
  case("the bearer's associated data names its server and account") {
    val a = associatedData("https://a.example", 7)
    yes(a.contentEquals(associatedData("https://a.example", 7)), "same")
    yes(!a.contentEquals(associatedData("https://b.example", 7)), "origin")
    yes(!a.contentEquals(associatedData("https://a.example", 8)), "principal")
    yes(!associatedData("https://a.example", 17).contentEquals(associatedData("https://a.example1", 7)), "no ambiguity")
  }
  case("reconcile withdraws only this profile's channels that are gone") {
    val tags = listOf("p1|c3|10", "p1|c4|11", "p1|d|12", "p1|call|x", "p2|c4|13", "p1|UNREACHABLE", "p1|cx|1")
    eq(listOf("p1|c4|11"), staleTags(tags, "p1", setOf(3L)))
    eq(emptyList<String>(), staleTags(tags, "p1", setOf(3L, 4L)))
    eq(listOf("p1|c3|10", "p1|c4|11"), staleTags(tags, "p1", emptySet()))
  }
  case("sweeps: at most one per interval; a burst defers one and folds the rest") {
    val g = SweepGate(5_000)
    eq(Gate.Run, g.admit(1_000))
    eq(Gate.Defer(4_000), g.admit(2_000))
    eq(Gate.Fold, g.admit(3_000))
    eq(Gate.Fold, g.admit(5_999))
    g.ranDeferred(6_000)
    eq(Gate.Defer(4_000), g.admit(7_000))
    g.ranDeferred(11_000)
    eq(Gate.Run, g.admit(16_000))
    eq(Gate.Run, g.admit(30_000))
  }
  case("recogniseWake: a known id, a tombstone, an unknown id, and junk") {
    val live = listOf(LiveProfile("p1", "conch.example", ID_A, null, false))
    val dead = listOf(Tombstone(ID_B, 1_000))
    eq(Recognition.LIVE, recogniseWake(wake(ID_A), true, live, dead, 2_000))
    eq(Recognition.TOMBSTONE, recogniseWake(wake(ID_B), true, live, dead, 2_000))
    eq(Recognition.UNKNOWN, recogniseWake(wake(ID_C), true, live, dead, 2_000))
    eq(null, recogniseWake(wake(ID_A), false, live, dead, 2_000))
    eq(null, recogniseWake("{}".toByteArray(), true, live, dead, 2_000))
  }

  case("enrol: nothing is kept before the registration's 201 and the whoami after it") {
    val port = FakeEnrol(registration(ID_A), who(7, "member"))
    enrol(port, 7)
    eq(listOf("mine", "register", "whoami", "keep"), port.calls, "order")
  }
  case("enrol: a 201 and a member's whoami for the same principal keeps the sign-in") {
    val port = FakeEnrol(registration(ID_A), who(7, "member"))
    eq(Enrolled.Kept(Registered(ID_A, FP)), enrol(port, 7))
    eq(Registered(ID_A, FP), port.kept, "kept")
  }
  case("enrol: an operator's whoami deletes the registration and keeps nothing") {
    val port = FakeEnrol(registration(ID_A), who(7, "operator"))
    eq(Enrolled.Withdrawn("refused_role"), enrol(port, 7))
    eq(listOf("mine", "register", "whoami", "delete $ID_A"), port.calls, "calls")
    eq(null, port.kept, "kept")
  }
  case("enrol: any whoami but a member of this principal deletes and keeps nothing") {
    val answers =
      listOf(
        who(8, "member") to "refused_role",
        Reply(200, """{"id":7,"kind":"human","name":"ann"}""") to "refused_role",
        Reply(200, "junk") to "refused_role",
        Reply(403, null) to "refused_role",
        Reply(401, null) to "signed_out",
        Reply(503, null) to "retry",
        null to "retry",
      )
    for ((answer, reason) in answers) {
      val port = FakeEnrol(registration(ID_A), answer)
      eq(Enrolled.Withdrawn(reason), enrol(port, 7), "$answer")
      eq(listOf("mine", "register", "whoami", "delete $ID_A"), port.calls, "$answer calls")
      eq(null, port.kept, "$answer kept")
    }
  }
  case("enrol: a failed registration keeps nothing and asks nothing more") {
    val cases =
      listOf(
        null to Enrolled.Retry,
        Reply(503, null) to Enrolled.Retry,
        Reply(429, null) to Enrolled.Retry,
        Reply(401, null) to Enrolled.SignedOut,
        Reply(403, """{"code":"push_disabled"}""") to Enrolled.Refused("push_disabled"),
        Reply(400, null) to Enrolled.Refused("refused"),
        // A 2xx that is not a registration: no id, nothing kept.
        Reply(201, "{}") to Enrolled.Retry,
      )
    for ((reply, want) in cases) {
      val port = FakeEnrol(reply, who(7, "member"))
      eq(want, enrol(port, 7), "$reply")
      eq(listOf("mine", "register"), port.calls, "$reply calls")
      eq(null, port.kept, "$reply kept")
    }
  }

  case("enrol: the credential's existing registrations are deleted before the POST") {
    val held = Reply(200, """{"registrations":[${ownRegistration(ID_B)},${ownRegistration(ID_C)}]}""")
    val port = FakeEnrol(registration(ID_A), who(7, "member"), held)
    eq(Enrolled.Kept(Registered(ID_A, FP)), enrol(port, 7))
    eq(listOf("mine", "delete $ID_B", "delete $ID_C", "register", "whoami", "keep"), port.calls, "order")
  }
  case("enrol: an unreadable or failed list of registrations deletes nothing and goes on") {
    for (held in listOf(null, Reply(503, null), Reply(200, "junk"))) {
      val port = FakeEnrol(registration(ID_A), who(7, "member"), held)
      eq(Enrolled.Kept(Registered(ID_A, FP)), enrol(port, 7), "$held")
      eq(listOf("mine", "register", "whoami", "keep"), port.calls, "$held calls")
    }
  }
  case("enrol: a keep that throws deletes the registration and keeps nothing") {
    val port = FakeEnrol(registration(ID_A), who(7, "member"), keepThrows = true)
    eq(Enrolled.Withdrawn("store"), enrol(port, 7))
    eq(listOf("mine", "register", "whoami", "keep", "delete $ID_A"), port.calls, "calls")
    eq(null, port.kept, "kept")
  }

  println("push core: $passed passed, $failures failed")
  if (failures > 0) exitProcess(1)
}
