// In the WebRTC module's own package for its executor, which is not public.
package com.oney.WebRTCModule

import com.livekit.reactnative.LiveKitReactNative

/**
 * Holds the device's recording for the open microphone's level while WebRTC
 * doesn't record (#3653, logic/microphone.ts). The device module hands the
 * samples to its listeners then, and none to WebRTC.
 *
 * It runs on the one thread on which the module mutes and unmutes tracks, so
 * that it takes effect in the order JavaScript called them. WebRTC stopping its
 * recording while this one is held would crash the app.
 */
object KeptRecording {
  fun keep(on: Boolean) {
    ThreadUtils.runOnExecutor {
      val device = LiveKitReactNative.audioDeviceModule
      if (on) device.requestStartRecording() else device.requestStopRecording()
    }
  }
}
