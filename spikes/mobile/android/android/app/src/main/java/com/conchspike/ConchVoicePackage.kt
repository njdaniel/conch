package com.conchspike

import com.facebook.react.BaseReactPackage
import com.facebook.react.bridge.NativeModule
import com.facebook.react.bridge.ReactApplicationContext
import com.facebook.react.module.model.ReactModuleInfo
import com.facebook.react.module.model.ReactModuleInfoProvider
import com.conchspike.push.ConchPushModule

class ConchVoicePackage : BaseReactPackage() {
  // ConchVoice, and ConchPush (#2866: notifications through UnifiedPush).
  override fun getModule(name: String, reactContext: ReactApplicationContext): NativeModule? =
    when (name) {
      ConchVoiceModule.NAME -> ConchVoiceModule(reactContext)
      ConchPushModule.NAME -> ConchPushModule(reactContext)
      else -> null
    }

  override fun getReactModuleInfoProvider() = ReactModuleInfoProvider {
    mapOf(
      ConchVoiceModule.NAME to ReactModuleInfo(
        ConchVoiceModule.NAME, ConchVoiceModule.NAME, false, false, false, false,
      ),
      ConchPushModule.NAME to ReactModuleInfo(
        ConchPushModule.NAME, ConchPushModule.NAME, false, false, false, false,
      ),
    )
  }
}
