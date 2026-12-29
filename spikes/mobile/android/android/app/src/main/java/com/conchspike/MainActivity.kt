package com.conchspike

import android.content.Intent
import android.os.Bundle
import android.view.View
import android.view.WindowInsets
import com.conchspike.push.Notifier
import com.conchspike.push.PushTaps
import com.facebook.react.ReactActivity
import com.facebook.react.ReactActivityDelegate
import com.facebook.react.defaults.DefaultNewArchitectureEntryPoint.fabricEnabled
import com.facebook.react.defaults.DefaultReactActivityDelegate

class MainActivity : ReactActivity() {

  /**
   * Returns the name of the main component registered from JavaScript. This is used to schedule
   * rendering of the component.
   */
  override fun getMainComponentName(): String = "ConchSpike"

  /**
   * Returns the instance of the [ReactActivityDelegate]. We use [DefaultReactActivityDelegate]
   * which allows you to enable New Architecture with a single boolean flags [fabricEnabled]
   */
  override fun createReactActivityDelegate(): ReactActivityDelegate =
      DefaultReactActivityDelegate(this, mainComponentName, fabricEnabled)

  // A notification tap (#2866): only its token is read. MainActivity is
  // exported, so any app can send this action and extra; the safety is the
  // token itself: random, single use and short-lived (PushStore.takeTap), so
  // a forged one matches nothing, and it names nothing. JavaScript looks it
  // up (ConchPushModule.takeTap) and authorizes afresh before opening
  // anything.
  override fun onCreate(savedInstanceState: Bundle?) {
    super.onCreate(savedInstanceState)
    keepClearOfBars()
    if (savedInstanceState == null) tap(intent)
  }

  // The window is drawn edge to edge (React Native's edgeToEdgeEnabled, and
  // Android 15 for any app), so nothing else keeps the screens clear of the
  // status bar, a cutout, the navigation buttons or the keyboard (#3005). The
  // padding shows the window's own background, the one colour behind the bars
  // and the app.
  private fun keepClearOfBars() {
    findViewById<View>(android.R.id.content).setOnApplyWindowInsetsListener { view, insets ->
      val i = insets.getInsets(WindowInsets.Type.systemBars() or WindowInsets.Type.displayCutout() or WindowInsets.Type.ime())
      view.setPadding(i.left, i.top, i.right, i.bottom)
      insets
    }
  }

  override fun onNewIntent(intent: Intent) {
    super.onNewIntent(intent)
    tap(intent)
  }

  private fun tap(intent: Intent?) {
    if (intent?.action != Notifier.ACTION_TAP) return
    val token = intent.getStringExtra(Notifier.EXTRA_TAP) ?: return
    intent.removeExtra(Notifier.EXTRA_TAP)
    PushTaps.set(token)
  }
}
