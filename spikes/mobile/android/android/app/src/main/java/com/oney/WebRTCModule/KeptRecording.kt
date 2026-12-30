// In the WebRTC module's own package for its executor, which is not public.
package com.oney.WebRTCModule

import android.os.Handler
import android.os.Looper
import com.livekit.reactnative.LiveKitReactNative
import livekit.org.webrtc.AudioTrackSink

/**
 * Holds the device's recording while WebRTC doesn't record: for the open
 * microphone's level (#3653), and from a press to the unmute (#3654). When is
 * decided in logic/microphone.ts. The device module hands the samples to its
 * listeners then, and none to WebRTC.
 *
 * It runs on the one thread on which the module mutes and unmutes tracks, so
 * that it takes effect in the order JavaScript called them. WebRTC stopping its
 * recording while this one is held would crash the app.
 */
object KeptRecording {
  private val main = Handler(Looper.getMainLooper())

  fun keep(on: Boolean) {
    ThreadUtils.runOnExecutor {
      val device = LiveKitReactNative.audioDeviceModule
      if (on) device.requestStartRecording() else device.requestStopRecording()
    }
  }

  // Tells whether the device gives a sample within ms, whoever records: true at
  // the first one. Told once, on the main thread: a listener must not be taken
  // off from within its own call.
  fun sampled(ms: Long, tell: (Boolean) -> Unit) {
    val samples = LiveKitReactNative.audioRecordSamplesDispatcher
    var told = false
    lateinit var sink: AudioTrackSink
    fun end(sampled: Boolean) {
      if (told) return
      told = true
      samples.unregisterSink(sink)
      tell(sampled)
    }
    sink = AudioTrackSink { _, _, _, _, _, _ -> main.post { end(true) } }
    samples.registerSink(sink)
    main.postDelayed({ end(false) }, ms)
  }
}
