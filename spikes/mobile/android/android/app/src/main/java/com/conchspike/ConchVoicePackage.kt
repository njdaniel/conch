package com.conchspike

import com.facebook.react.BaseReactPackage
import com.facebook.react.bridge.NativeModule
import com.facebook.react.bridge.ReactApplicationContext
import com.facebook.react.module.model.ReactModuleInfo
import com.facebook.react.module.model.ReactModuleInfoProvider

// The spike's own native modules: the voice bridge (ConchVoiceModule) and the
// kept operator sign-in (KeptSignInModule, #2857).
class ConchVoicePackage : BaseReactPackage() {
  override fun getModule(name: String, reactContext: ReactApplicationContext): NativeModule? =
    when (name) {
      ConchVoiceModule.NAME -> ConchVoiceModule(reactContext)
      KeptSignInModule.NAME -> KeptSignInModule(reactContext)
      else -> null
    }

  override fun getReactModuleInfoProvider() = ReactModuleInfoProvider {
    listOf(ConchVoiceModule.NAME, KeptSignInModule.NAME).associateWith {
      ReactModuleInfo(it, it, false, false, false, false)
    }
  }
}
