package com.conchspike.push

import org.unifiedpush.android.connector.FailedReason
import org.unifiedpush.android.connector.PushService
import org.unifiedpush.android.connector.data.PushEndpoint
import org.unifiedpush.android.connector.data.PushMessage

// The UnifiedPush connector's service (#2866): the distributor's events reach
// the app here, and each is handed to PushController, whose one thread does
// the work. Not exported (AndroidManifest.xml); the connector's own receiver
// checks the distributor's token before it forwards anything, and a message
// that was not encrypted to this app's Web Push keys arrives with
// decrypted=false and is dropped by the wake parser.
class ConchPushService : PushService() {
  override fun onNewEndpoint(endpoint: PushEndpoint, instance: String) {
    PushController.onNewEndpoint(this, endpoint, instance)
  }

  override fun onMessage(message: PushMessage, instance: String) {
    PushController.onMessage(this, message, instance)
  }

  override fun onRegistrationFailed(reason: FailedReason, instance: String) {
    PushController.onRegistrationFailed(this, reason, instance)
  }

  override fun onUnregistered(instance: String) {
    PushController.onUnregistered(this, instance)
  }
}
