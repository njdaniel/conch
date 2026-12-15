package com.conchspike

import java.security.MessageDigest

/**
 * Whether this install may keep an operator sign-in (ADR-012, phone
 * amendment, items 3 to 5). Plain Kotlin, with no Android class, so the
 * module test checks every rule on the JVM, and checks the refusal against
 * the BuildConfig of the variant it is built for.
 *
 * Input: what KeptSignInModule reads from the platform: the build type and
 * application ID, the APK's signing certificates, whether a secure screen
 * lock is set, whether strong biometric or device-credential authentication
 * is available, and the Keystore key's security level.
 * Output: the first refusal, or null when keeping is allowed.
 * Owns: the rules and the pinned release certificate. It reads nothing itself.
 */
object KeptSignInGate {
  /** Why keeping is not offered. The code is what JavaScript gets (src/logic/kept.ts). */
  enum class Refusal(val code: String) {
    // A debug or spike build, or a build not signed with the release key: those
    // are signed with the public debug keystore, or by someone else (item 3).
    NOT_RELEASE_BUILD("not_release_build"),
    // No PIN, pattern or password: the key cannot require authentication (item 5).
    NO_SCREEN_LOCK("no_screen_lock"),
    // BiometricPrompt cannot offer a strong biometric or the device credential.
    NO_STRONG_AUTHENTICATION("no_strong_authentication"),
    // The Keystore made the key in software, not the TEE or StrongBox (item 4).
    NO_HARDWARE_KEY("no_hardware_key"),
    // The Keystore refused to make the key at all.
    KEYSTORE_UNAVAILABLE("keystore_unavailable"),
  }

  /** The release build's ID (android/app/build.gradle's applicationId). */
  const val RELEASE_APPLICATION_ID = "com.gankbears.conch"
  const val RELEASE_BUILD_TYPE = "release"

  /**
   * The SHA-256 of the release signing certificate, the value pinned in
   * mobile/android-release-cert.sha256 (release.yml publishes only an APK
   * signed with it). The module test fails if the two ever differ.
   */
  const val RELEASE_CERT_SHA256 = "3325e5c69a186a31510bf30067adb30d7548752aed2f215d92c5636ceac5bf8d"

  /** The Keystore security levels that count as hardware (KeyProperties). */
  enum class KeyLevel { SOFTWARE, TRUSTED_ENVIRONMENT, STRONGBOX, UNKNOWN }

  /** Only the release build type under the release ID. */
  fun variantAllows(buildType: String, applicationId: String): Boolean =
    buildType == RELEASE_BUILD_TYPE && applicationId == RELEASE_APPLICATION_ID

  /** Exactly one signer, and it is the release certificate. */
  fun signedForRelease(signers: List<ByteArray>): Boolean =
    signers.size == 1 && sha256Hex(signers[0]) == RELEASE_CERT_SHA256

  /** TEE or StrongBox; software and "secure, level unknown" are refused (item 4). */
  fun hardware(level: KeyLevel): Boolean = level == KeyLevel.TRUSTED_ENVIRONMENT || level == KeyLevel.STRONGBOX

  /**
   * The first refusal, in the order the person can do something about least
   * to most: the build, the screen lock, the authenticators, the key. A null
   * [keyLevel] is a key the Keystore would not make.
   */
  fun refusal(
    buildType: String,
    applicationId: String,
    signers: List<ByteArray>,
    deviceSecure: Boolean,
    strongAuthentication: Boolean,
    keyLevel: KeyLevel?,
  ): Refusal? = when {
    !variantAllows(buildType, applicationId) || !signedForRelease(signers) -> Refusal.NOT_RELEASE_BUILD
    !deviceSecure -> Refusal.NO_SCREEN_LOCK
    !strongAuthentication -> Refusal.NO_STRONG_AUTHENTICATION
    keyLevel == null -> Refusal.KEYSTORE_UNAVAILABLE
    !hardware(keyLevel) -> Refusal.NO_HARDWARE_KEY
    else -> null
  }

  fun sha256Hex(bytes: ByteArray): String =
    MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }
}
