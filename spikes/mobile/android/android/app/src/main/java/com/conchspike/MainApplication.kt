package com.conchspike

import android.app.Application
import androidx.appcompat.app.AppCompatDelegate
import com.facebook.react.PackageList
import com.facebook.react.ReactApplication
import com.facebook.react.ReactHost
import com.facebook.react.ReactNativeApplicationEntryPoint.loadReactNative
import com.facebook.react.defaults.DefaultReactHost.getDefaultReactHost
import com.facebook.react.modules.network.OkHttpClientFactory
import com.facebook.react.modules.network.OkHttpClientProvider
import com.livekit.reactnative.LiveKitReactNative
import com.livekit.reactnative.audio.AudioType
import java.io.File
import kotlin.concurrent.thread

class MainApplication : Application(), ReactApplication {

  override val reactHost: ReactHost by lazy {
    getDefaultReactHost(
      context = applicationContext,
      packageList =
        PackageList(this).packages.apply {
          // The spike's own native bridge: the foreground service, audio focus,
          // the lock broadcast and the route (ConchVoiceModule).
          add(ConchVoicePackage())
          // The system picker, for pictures in direct messages (#3334).
          add(ConchPickerPackage())
        },
    )
  }

  override fun onCreate() {
    // Dark whatever the phone's own setting (#3005, res/values/styles.xml), so
    // that React Native and Android's own widgets agree with the screens.
    AppCompatDelegate.setDefaultNightMode(AppCompatDelegate.MODE_NIGHT_YES)
    // The SDK's native setup (its README; JS cannot do this): the audio device
    // module and the recording-samples tap. Before React Native starts.
    LiveKitReactNative.setup(this, AudioType.CommunicationAudioType())
    super.onCreate()
    keepNoHttpCache()
    loadReactNative(this)
  }

  // Answers of the server (names, channels, direct messages) are never on disk
  // (#3332). React Native's own client has a cache in http-cache; this one is
  // the same without it. Versions before this one left files there: nothing
  // opens that directory any more, so it is deleted beside the start.
  private fun keepNoHttpCache() {
    OkHttpClientProvider.setOkHttpClientFactory(
      object : OkHttpClientFactory {
        override fun createNewNetworkModuleClient() = OkHttpClientProvider.createClientBuilder().build()
      },
    )
    thread(name = "http-cache") { File(cacheDir, "http-cache").deleteRecursively() }
  }
}
