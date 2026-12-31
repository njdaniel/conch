package com.conchspike.voice.core

import kotlin.system.exitProcess

// The tests of the call mode (#3743), with their own main as the push core's
// have: ./gradlew voiceCoreTest.

private var passed = 0
private var failures = 0

private fun <T> eq(name: String, want: T, got: T) {
  if (want == got) passed++
  else {
    failures++
    println("FAIL $name: want $want, got $got")
  }
}

// A phone, and the SDK's audio session on it (AudioSwitchManager): the session
// saves the mode when it starts and puts it back when it stops. A start with a
// session on does nothing. Android keeps the mode each app asked for: other is
// another app's, ours is Conch's, set by the SDK or by our module.
private class Phone(private val other: Boolean = false) {
  var ours = false
  val mode = CallMode { ours = it }
  private var saved: Boolean? = null

  fun start() {
    if (saved == null) saved = other || ours
    mode.voice(true)
  }

  fun sdkStops() {
    saved?.let { ours = it }
    saved = null
  }

  fun stop() {
    sdkStops()
    mode.voice(false)
  }

  fun join() {
    mode.focus(true)
    start()
  }
}

private class Case(val name: String, val want: Boolean, val run: Phone.() -> Unit)

fun main() {
  for (c in listOf(
    Case("the focus alone, before the audio is on", false) { mode.focus(true) },
    Case("in voice", true) { join() },
    Case("a move to a new room", true) { join(); stop(); start() },
    Case("a move whose connections overlap", true) { join(); start() },
    Case("no focus at the join, as during a phone call", false) { mode.focus(false); start() },
    Case("the focus granted later", true) { mode.focus(false); start(); mode.focus(true) },
    Case("a phone call takes the focus", false) { join(); mode.focus(false) },
    Case("the phone call is over", true) { join(); mode.focus(false); mode.focus(true) },
    Case("a move during a phone call", false) { join(); mode.focus(false); stop(); start() },
    // Every way out.
    Case("left, the focus given up first", false) { join(); mode.focus(false); stop() },
    Case("left, the SDK's audio stopped first", false) { join(); stop(); mode.focus(false) },
    Case("left after a move, the focus given up first", false) { join(); stop(); start(); mode.focus(false); stop() },
    Case("an error while joining, before the audio is on", false) { mode.focus(true); mode.focus(false); stop() },
    Case("the service ended, and nothing else came", false) { join(); mode.voice(false) },
    Case("the service ended, and the focus came back", false) { join(); mode.focus(false); mode.voice(false); mode.focus(true) },
    Case("left, the mode asked for before the SDK saved it", false) { mode.focus(true); mode.voice(true); start(); mode.focus(false); stop() },
    Case("the SDK's audio stopped long after", false) { join(); mode.voice(false); mode.focus(false); stop() },
  )) {
    val phone = Phone()
    phone.run { c.run(this) }
    eq(c.name, c.want, phone.ours)
  }

  // Another app was in a call when voice began: the SDK saved that, and would
  // leave it on under our name.
  val phone = Phone(other = true)
  phone.join()
  phone.mode.focus(false)
  phone.sdkStops()
  eq("the SDK puts back a mode that was another's", true, phone.ours)
  phone.mode.voice(false)
  eq("ours has the last word", false, phone.ours)

  println("voice core: $passed passed, $failures failed")
  if (failures > 0) exitProcess(1)
}
