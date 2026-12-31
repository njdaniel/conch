package com.conchspike

import com.facebook.react.BaseReactPackage
import com.facebook.react.bridge.NativeModule
import com.facebook.react.bridge.ReactApplicationContext
import com.facebook.react.module.model.ReactModuleInfo
import com.facebook.react.module.model.ReactModuleInfoProvider

// ConchPicker: the pictures of direct messages (#3334).
class ConchPickerPackage : BaseReactPackage() {
  override fun getModule(name: String, reactContext: ReactApplicationContext): NativeModule? =
    if (name == ConchPickerModule.NAME) ConchPickerModule(reactContext) else null

  override fun getReactModuleInfoProvider() = ReactModuleInfoProvider {
    mapOf(
      ConchPickerModule.NAME to ReactModuleInfo(
        ConchPickerModule.NAME, ConchPickerModule.NAME, false, false, false, false,
      ),
    )
  }
}
