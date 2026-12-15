package com.conchspike

import android.app.KeyguardManager
import android.content.Context
import android.content.pm.PackageManager
import android.hardware.biometrics.BiometricManager
import android.hardware.biometrics.BiometricPrompt
import android.os.CancellationSignal
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyInfo
import android.security.keystore.KeyPermanentlyInvalidatedException
import android.security.keystore.KeyProperties
import android.util.AtomicFile
import com.facebook.react.bridge.Arguments
import com.facebook.react.bridge.Promise
import com.facebook.react.bridge.ReactApplicationContext
import com.facebook.react.bridge.ReactContextBaseJavaModule
import com.facebook.react.bridge.ReactMethod
import com.facebook.react.bridge.WritableMap
import java.io.File
import java.security.KeyStore
import java.util.concurrent.ExecutorService
import java.util.concurrent.Executors
import java.util.concurrent.atomic.AtomicBoolean
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.SecretKeyFactory
import javax.crypto.spec.GCMParameterSpec

/**
 * The kept operator sign-in on a trusted phone (#2857; ADR-012, phone
 * amendment), written in Kotlin with no library, beside ConchVoiceModule.
 *
 *  - availability: whether this install may keep (KeptSignInGate): the
 *    release-signed build, a secure screen lock, a strong biometric or the
 *    device credential, and a Keystore key in the TEE or StrongBox;
 *  - seal: makes a new non-exportable AES-GCM key that needs authentication
 *    on every use, has the person confirm with BiometricPrompt
 *    (BIOMETRIC_STRONG | DEVICE_CREDENTIAL, with a CryptoObject), and writes
 *    the sealed origin, principal and bearer (KeptSignInRecord) to app-private
 *    storage that backups and device transfers exclude (res/xml);
 *  - restore: at a cold start, the prompt unseals the record, and only then
 *    is the bearer handed to JavaScript, which checks it with GET /v1/whoami;
 *  - unlock: the app-level gate on a return after a screen lock or 5 minutes
 *    away; it opens the record again with the prompt and hands back nothing;
 *  - forget: deletes the record and the key.
 *
 * A removed screen lock or an invalidated key deletes the record and the key
 * and answers "ended": the bearer can no longer be read, so only JavaScript,
 * which may still hold it, can revoke it on the server.
 *
 * Nothing here logs. A failure reaches JavaScript as a fixed code and, at
 * most, an exception's class name: never a bearer, an origin or a message.
 */
class KeptSignInModule(private val context: ReactApplicationContext) : ReactContextBaseJavaModule(context) {
  override fun getName() = NAME

  // Keystore and file work, one at a time, off the main thread. The prompt
  // itself runs on the main thread.
  private val worker: ExecutorService = Executors.newSingleThreadExecutor()
  // One prompt at a time: a second would race the first for the record.
  private val prompting = AtomicBoolean(false)
  private var cancel: CancellationSignal? = null
  // The probe key's level, once known: it does not change while the app runs.
  @Volatile private var probedLevel: KeptSignInGate.KeyLevel? = null
  @Volatile private var probed = false

  private val record: File get() = File(File(context.filesDir, DIR), FILE)

  override fun invalidate() {
    cancel?.cancel()
    worker.shutdown()
    super.invalidate()
  }

  // ---- what JavaScript calls

  // Whether keeping may be offered here: { available, reason }.
  @ReactMethod
  fun availability(promise: Promise) {
    worker.execute {
      val refused = refusal()
      promise.resolve(
        Arguments.createMap().apply {
          putBoolean("available", refused == null)
          putString("reason", refused?.code ?: "")
        },
      )
    }
  }

  // Whether a sealed record is here, without opening it (no prompt).
  @ReactMethod
  fun stored(promise: Promise) {
    worker.execute {
      // A build that may not keep never holds a record; one found is deleted.
      if (record.exists() && !variantAllows()) wipe()
      promise.resolve(record.exists())
    }
  }

  // Seals the sign-in the server just marked kept. Replaces any record and
  // key that were here. Rejects "refused" (with the reason), "cancelled" (the
  // person closed the prompt) or "failed"; nothing is left on the phone after
  // a rejection.
  @ReactMethod
  fun seal(origin: String, principal: Double, bearer: String, promise: Promise) {
    worker.execute {
      val refused = refusal()
      if (refused != null) {
        promise.reject("refused", refused.code)
        return@execute
      }
      if (!KeptSignInRecord.keepableOrigin(origin)) {
        promise.reject("refused", "insecure_origin")
        return@execute
      }
      val id = principal.toLong()
      if (id <= 0 || id.toDouble() != principal || bearer.isEmpty()) {
        promise.reject("failed", "invalid")
        return@execute
      }
      val cipher: Cipher
      try {
        wipe()
        val key = newKey(ALIAS)
        if (!KeptSignInGate.hardware(levelOf(key))) {
          wipe()
          promise.reject("refused", KeptSignInGate.Refusal.NO_HARDWARE_KEY.code)
          return@execute
        }
        cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.ENCRYPT_MODE, key)
      } catch (e: Exception) {
        wipe()
        promise.reject("failed", e.javaClass.simpleName)
        return@execute
      }
      prompt(cipher, SEAL_TITLE, SEAL_SUBTITLE) { outcome ->
        worker.execute {
          when (outcome) {
            is Outcome.Confirmed -> try {
              val sealed = KeptSignInRecord.seal(outcome.cipher, KeptSignInRecord.Kept(origin, id, bearer))
              write(sealed)
              promise.resolve("sealed")
            } catch (e: Exception) {
              wipe()
              promise.reject("failed", e.javaClass.simpleName)
            }
            is Outcome.Refused -> {
              wipe()
              promise.reject(if (outcome.reason == "cancelled") "cancelled" else "failed", outcome.reason)
            }
          }
        }
      }
    }
  }

  // Opens the record at a cold start. Answers { state } and:
  //  - "none": nothing is kept;
  //  - "opened", with origin, principal and bearer: JavaScript checks them;
  //  - "ended", with the reason: the record and the key are deleted;
  //  - "retry", with the reason: the record stays sealed and unused.
  @ReactMethod
  fun restore(promise: Promise) {
    open(promise, RESTORE_TITLE, RESTORE_SUBTITLE, handBack = true)
  }

  // The gate on a return to the app. The same answers as restore, with "ok"
  // for "opened" and nothing handed back: JavaScript already holds the bearer.
  @ReactMethod
  fun unlock(promise: Promise) {
    open(promise, UNLOCK_TITLE, UNLOCK_SUBTITLE, handBack = false)
  }

  // Deletes the record and the key. JavaScript revokes on the server first.
  @ReactMethod
  fun forget(promise: Promise) {
    worker.execute {
      wipe()
      promise.resolve(null)
    }
  }

  // ---- opening

  private fun open(promise: Promise, title: String, subtitle: String, handBack: Boolean) {
    worker.execute {
      if (!record.exists()) {
        promise.resolve(state("none"))
        return@execute
      }
      if (!variantAllows()) {
        wipe()
        promise.resolve(state("ended", KeptSignInGate.Refusal.NOT_RELEASE_BUILD.code))
        return@execute
      }
      if (!deviceSecure()) {
        // The screen lock was removed: Android has invalidated the key.
        wipe()
        promise.resolve(state("ended", "lock_removed"))
        return@execute
      }
      val cipher: Cipher
      val sealed: ByteArray
      try {
        sealed = AtomicFile(record).readFully()
        val iv = KeptSignInRecord.iv(sealed)
        val key = keyStore().getKey(ALIAS, null) as? SecretKey
        if (key == null) {
          wipe()
          promise.resolve(state("ended", "key_invalidated"))
          return@execute
        }
        cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.DECRYPT_MODE, key, GCMParameterSpec(KeptSignInRecord.TAG_BITS, iv))
      } catch (e: KeyPermanentlyInvalidatedException) {
        wipe()
        promise.resolve(state("ended", "key_invalidated"))
        return@execute
      } catch (e: KeptSignInRecord.Unreadable) {
        wipe()
        promise.resolve(state("ended", "unreadable"))
        return@execute
      } catch (e: Exception) {
        // A Keystore that is busy or not ready, a file that cannot be read
        // now: try again later, and touch nothing.
        promise.resolve(state("retry", "keystore", e.javaClass.simpleName))
        return@execute
      }
      prompt(cipher, title, subtitle) { outcome ->
        worker.execute {
          when (outcome) {
            is Outcome.Confirmed -> try {
              val kept = KeptSignInRecord.open(outcome.cipher, sealed)
              if (handBack) {
                promise.resolve(
                  state("opened").apply {
                    putString("origin", kept.origin)
                    putDouble("principal", kept.principal.toDouble())
                    putString("bearer", kept.bearer)
                  },
                )
              } else {
                promise.resolve(state("ok"))
              }
            } catch (e: KeptSignInRecord.Unreadable) {
              wipe()
              promise.resolve(state("ended", "unreadable"))
            } catch (e: Exception) {
              promise.resolve(state("retry", "keystore", e.javaClass.simpleName))
            }
            is Outcome.Refused -> {
              if (!deviceSecure()) {
                wipe()
                promise.resolve(state("ended", "lock_removed"))
              } else {
                promise.resolve(state("retry", outcome.reason))
              }
            }
          }
        }
      }
    }
  }

  private fun state(state: String, reason: String = "", detail: String = ""): WritableMap =
    Arguments.createMap().apply {
      putString("state", state)
      putString("reason", reason)
      putString("detail", detail)
    }

  // ---- the prompt

  private sealed class Outcome {
    class Confirmed(val cipher: Cipher) : Outcome()
    class Refused(val reason: String) : Outcome()
  }

  // Shows BiometricPrompt over the app's activity with the cipher as its
  // CryptoObject: the Keystore lets the cipher work only after it succeeds.
  // done runs once, on the main thread.
  private fun prompt(cipher: Cipher, title: String, subtitle: String, done: (Outcome) -> Unit) {
    if (!prompting.compareAndSet(false, true)) {
      done(Outcome.Refused("busy"))
      return
    }
    val finish = { outcome: Outcome ->
      cancel = null
      prompting.set(false)
      done(outcome)
    }
    context.mainExecutor.execute {
      val activity = context.currentActivity
      if (activity == null) {
        finish(Outcome.Refused("no_activity"))
        return@execute
      }
      try {
        val dialog = BiometricPrompt.Builder(activity)
          .setTitle(title)
          .setSubtitle(subtitle)
          .setAllowedAuthenticators(AUTHENTICATORS)
          .build()
        val signal = CancellationSignal()
        cancel = signal
        dialog.authenticate(
          BiometricPrompt.CryptoObject(cipher),
          signal,
          context.mainExecutor,
          object : BiometricPrompt.AuthenticationCallback() {
            override fun onAuthenticationSucceeded(result: BiometricPrompt.AuthenticationResult) {
              val unlocked = result.cryptoObject?.cipher
              finish(if (unlocked != null) Outcome.Confirmed(unlocked) else Outcome.Refused("prompt_failed"))
            }

            override fun onAuthenticationError(code: Int, message: CharSequence?) {
              finish(Outcome.Refused(promptError(code)))
            }
            // onAuthenticationFailed is one finger not recognised; the prompt
            // stays up and the person tries again.
          },
        )
      } catch (e: Exception) {
        finish(Outcome.Refused("prompt_failed"))
      }
    }
  }

  private fun promptError(code: Int): String = when (code) {
    BiometricPrompt.BIOMETRIC_ERROR_USER_CANCELED,
    BiometricPrompt.BIOMETRIC_ERROR_CANCELED,
    BiometricPrompt.BIOMETRIC_ERROR_TIMEOUT -> "cancelled"
    BiometricPrompt.BIOMETRIC_ERROR_LOCKOUT,
    BiometricPrompt.BIOMETRIC_ERROR_LOCKOUT_PERMANENT -> "locked_out"
    else -> "prompt_failed"
  }

  // ---- the platform, as KeptSignInGate reads it

  private fun refusal(): KeptSignInGate.Refusal? {
    if (!variantAllows()) return KeptSignInGate.Refusal.NOT_RELEASE_BUILD
    val secure = deviceSecure()
    val strong = secure && strongAuthentication()
    return KeptSignInGate.refusal(
      BuildConfig.BUILD_TYPE,
      BuildConfig.APPLICATION_ID,
      signers(),
      secure,
      strong,
      if (secure && strong) probe() else KeptSignInGate.KeyLevel.UNKNOWN,
    )
  }

  private fun variantAllows(): Boolean =
    KeptSignInGate.variantAllows(BuildConfig.BUILD_TYPE, BuildConfig.APPLICATION_ID) &&
      KeptSignInGate.signedForRelease(signers())

  private fun signers(): List<ByteArray> = try {
    @Suppress("DEPRECATION")
    val info = context.packageManager.getPackageInfo(context.packageName, PackageManager.GET_SIGNING_CERTIFICATES)
    info.signingInfo?.apkContentsSigners?.map { it.toByteArray() } ?: emptyList()
  } catch (e: Exception) {
    emptyList()
  }

  private fun deviceSecure(): Boolean =
    (context.getSystemService(Context.KEYGUARD_SERVICE) as KeyguardManager).isDeviceSecure

  private fun strongAuthentication(): Boolean =
    context.getSystemService(BiometricManager::class.java)?.canAuthenticate(AUTHENTICATORS) == BiometricManager.BIOMETRIC_SUCCESS

  // Makes a key like the real one under another alias, reads its level and
  // deletes it. Null when the Keystore will not make one.
  private fun probe(): KeptSignInGate.KeyLevel? {
    if (probed) return probedLevel
    val level = try {
      levelOf(newKey(PROBE_ALIAS))
    } catch (e: Exception) {
      null
    } finally {
      try {
        keyStore().deleteEntry(PROBE_ALIAS)
      } catch (e: Exception) {
        // Nothing to delete.
      }
    }
    probedLevel = level
    probed = true
    return level
  }

  // ---- the key and the record

  private fun keyStore(): KeyStore = KeyStore.getInstance(KEYSTORE).apply { load(null) }

  // A new AES-256-GCM key in the Keystore: non-exportable, usable only after
  // a strong biometric or the device credential, on every use (no validity
  // window), and invalidated when the screen lock is removed. StrongBox first,
  // the TEE when the phone has no StrongBox (or it refuses the key).
  private fun newKey(alias: String): SecretKey {
    fun spec(strongBox: Boolean) = KeyGenParameterSpec.Builder(alias, KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT)
      .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
      .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
      .setKeySize(256)
      .setUserAuthenticationRequired(true)
      .setUserAuthenticationParameters(0, KeyProperties.AUTH_BIOMETRIC_STRONG or KeyProperties.AUTH_DEVICE_CREDENTIAL)
      .setIsStrongBoxBacked(strongBox)
      .build()
    return try {
      KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, KEYSTORE).run {
        init(spec(true))
        generateKey()
      }
    } catch (e: java.security.ProviderException) {
      // StrongBoxUnavailableException, or a StrongBox that will not make this key.
      KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, KEYSTORE).run {
        init(spec(false))
        generateKey()
      }
    }
  }

  private fun levelOf(key: SecretKey): KeptSignInGate.KeyLevel {
    val info = SecretKeyFactory.getInstance(key.algorithm, KEYSTORE).getKeySpec(key, KeyInfo::class.java) as KeyInfo
    return when (info.securityLevel) {
      KeyProperties.SECURITY_LEVEL_STRONGBOX -> KeptSignInGate.KeyLevel.STRONGBOX
      KeyProperties.SECURITY_LEVEL_TRUSTED_ENVIRONMENT -> KeptSignInGate.KeyLevel.TRUSTED_ENVIRONMENT
      KeyProperties.SECURITY_LEVEL_SOFTWARE -> KeptSignInGate.KeyLevel.SOFTWARE
      else -> KeptSignInGate.KeyLevel.UNKNOWN
    }
  }

  private fun write(sealed: ByteArray) {
    record.parentFile?.mkdirs()
    val file = AtomicFile(record)
    val out = file.startWrite()
    try {
      out.write(sealed)
      file.finishWrite(out)
    } catch (e: Exception) {
      file.failWrite(out)
      throw e
    }
  }

  // Deletes the record and the key; each is tried even if the other fails.
  private fun wipe() {
    try {
      AtomicFile(record).delete()
    } catch (e: Exception) {
      record.delete()
    }
    try {
      keyStore().deleteEntry(ALIAS)
    } catch (e: Exception) {
      // No key, or a Keystore that is not ready: the record is gone, so the
      // key alone opens nothing; the next seal deletes it first.
    }
  }

  companion object {
    const val NAME = "ConchKeptSignIn"
    private const val KEYSTORE = "AndroidKeyStore"
    private const val ALIAS = "conch-kept-operator-sign-in"
    private const val PROBE_ALIAS = "conch-kept-operator-sign-in-probe"
    private const val TRANSFORMATION = "AES/GCM/NoPadding"
    // Under filesDir: res/xml/data_extraction_rules.xml and backup_rules.xml
    // exclude it (and everything else) from cloud backup and device transfer.
    const val DIR = "kept"
    const val FILE = "operator-sign-in"
    private const val AUTHENTICATORS = BiometricManager.Authenticators.BIOMETRIC_STRONG or BiometricManager.Authenticators.DEVICE_CREDENTIAL
    private const val SEAL_TITLE = "Keep your sign-in on this phone"
    private const val SEAL_SUBTITLE = "Confirm it’s you. Conch will ask again when it starts, after the screen locks and after 5 minutes away."
    private const val RESTORE_TITLE = "Unlock Conch"
    private const val RESTORE_SUBTITLE = "Confirm it’s you to use your kept sign-in."
    private const val UNLOCK_TITLE = "Unlock Conch"
    private const val UNLOCK_SUBTITLE = "Confirm it’s you to continue."
  }
}
