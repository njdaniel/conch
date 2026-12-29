package com.conchspike

import com.facebook.react.BaseReactPackage
import com.facebook.react.bridge.NativeModule
import com.facebook.react.bridge.ReactApplicationContext
import com.facebook.react.module.model.ReactModuleInfo
import com.facebook.react.module.model.ReactModuleInfoProvider
import com.conchspike.push.ConchPushModule
import com.conchspike.updates.ConchUpdatesModule

class ConchVoicePackage : BaseReactPackage() {
  // ConchVoice, ConchPush (#2866: notifications through UnifiedPush), and
  // ConchUpdates (#2955: release notices).
  override fun getModule(name: String, reactContext: ReactApplicationContext): NativeModule? =
    when (name) {
      ConchVoiceModule.NAME -> ConchVoiceModule(reactContext)
      ConchPushModule.NAME -> ConchPushModule(reactContext)
      ConchUpdatesModule.NAME -> ConchUpdatesModule(reactContext)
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
      ConchUpdatesModule.NAME to ReactModuleInfo(
        ConchUpdatesModule.NAME, ConchUpdatesModule.NAME, false, false, false, false,
      ),
    )
  }
}
