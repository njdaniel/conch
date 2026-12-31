package com.conchspike.voice.core

/**
 * When the phone is in call mode (#3743): while voice has its audio on and holds
 * the audio focus. By that mode Android chooses its echo canceller, the volume
 * the side buttons change, and a Bluetooth headset's microphone.
 *
 * Input: voice's audio going on and off, and the focus coming and going. Output:
 * [put], call mode or the ordinary one.
 *
 *  - A phone call, or another app's, takes the focus. Ours is given back then,
 *    and set again when the focus comes back: the other's mode is never touched.
 *  - The microphone does not matter: somebody who only listens is in a call too.
 *  - [put] is told at every event, also when nothing changed here. The voice SDK
 *    saves the phone's mode when its audio starts and puts it back when it stops,
 *    whatever we did in between. So [voice] is told after each of the two, and
 *    has the last word.
 */
class CallMode(private val put: (call: Boolean) -> Unit) {
  private var voice = false
  private var focus = false

  fun voice(on: Boolean) {
    voice = on
    put(voice && focus)
  }

  fun focus(held: Boolean) {
    focus = held
    put(voice && focus)
  }
}
