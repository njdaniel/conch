package com.conchspike

import java.io.File
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec
import javax.xml.parsers.DocumentBuilderFactory
import kotlin.system.exitProcess

/**
 * The kept sign-in module's test (#2857; ADR-012, phone amendment, item 3): the
 * seal-and-open code and the gate, on the JVM, with a software AES key in
 * place of the Keystore's. It does not depend on the variant gate: it runs in
 * every variant. It also checks the gate against the BuildConfig of the
 * variant it is built for, so CI's spike build (`assembleSpike`, which runs
 * `keptSignInTest`) shows that the spike refuses to keep.
 *
 * Input: the system properties conch.repo (the repository's root) and
 * conch.app (android/app), set by the keptSignInTest task in build.gradle.
 * Output: a line per check, and exit status 1 when any fails.
 * Owns: nothing; it writes no file.
 *
 * No JUnit: the app has no test dependency, and adding one needs sign-off.
 */
private var failures = 0
private var passed = 0

private fun check(name: String, ok: Boolean) {
  if (ok) {
    passed++
  } else {
    failures++
    System.err.println("FAIL: $name")
  }
}

private inline fun <reified T : Throwable> throws(block: () -> Unit): Boolean = try {
  block()
  false
} catch (e: Throwable) {
  e is T
}

private fun aesKey(): SecretKey = KeyGenerator.getInstance("AES").apply { init(256) }.generateKey()

private fun sealWith(key: SecretKey, kept: KeptSignInRecord.Kept): ByteArray =
  KeptSignInRecord.seal(Cipher.getInstance("AES/GCM/NoPadding").apply { init(Cipher.ENCRYPT_MODE, key) }, kept)

private fun openWith(key: SecretKey, sealed: ByteArray): KeptSignInRecord.Kept {
  val cipher = Cipher.getInstance("AES/GCM/NoPadding")
  cipher.init(Cipher.DECRYPT_MODE, key, GCMParameterSpec(KeptSignInRecord.TAG_BITS, KeptSignInRecord.iv(sealed)))
  return KeptSignInRecord.open(cipher, sealed)
}

private fun contains(haystack: ByteArray, needle: ByteArray): Boolean =
  (0..haystack.size - needle.size).any { i -> needle.indices.all { haystack[i + it] == needle[it] } }

private const val BEARER = "conch_secret-bearer-value-0123456789"
private const val ORIGIN = "https://conch.example.org"

fun recordTests() {
  val key = aesKey()
  val kept = KeptSignInRecord.Kept(ORIGIN, 42, BEARER)
  val sealed = sealWith(key, kept)
  val opened = openWith(key, sealed)
  check("round trip: origin", opened.origin == ORIGIN)
  check("round trip: principal", opened.principal == 42L)
  check("round trip: bearer", opened.bearer == BEARER)
  check("sealed bytes hold no bearer", !contains(sealed, BEARER.toByteArray()))
  check("sealed bytes hold no origin", !contains(sealed, "conch.example.org".toByteArray()))
  check("two seals differ (fresh IV)", !sealed.contentEquals(sealWith(key, kept)))
  check("toString hides the bearer and origin", !kept.toString().contains(BEARER) && !kept.toString().contains("example"))

  // Every byte changed fails to open: the magic, the IV length, the IV, the
  // ciphertext and the tag.
  for (i in sealed.indices) {
    val changed = sealed.copyOf()
    changed[i] = (changed[i].toInt() xor 0x01).toByte()
    check("a change to byte $i is unreadable", throws<KeptSignInRecord.Unreadable> { openWith(key, changed) })
  }
  check("another key does not open it", throws<KeptSignInRecord.Unreadable> { openWith(aesKey(), sealed) })
  check("a truncated record does not open", throws<KeptSignInRecord.Unreadable> { openWith(key, sealed.copyOf(sealed.size - 1)) })
  check("an empty record is unreadable", throws<KeptSignInRecord.Unreadable> { KeptSignInRecord.iv(ByteArray(0)) })
  check("another magic is unreadable", throws<KeptSignInRecord.Unreadable> { KeptSignInRecord.iv("CKS2".toByteArray() + sealed.copyOfRange(4, sealed.size)) })

  // The binding: the record opens only as the origin and principal sealed.
  val other = openWith(key, sealWith(key, KeptSignInRecord.Kept("https://other.example.org:8443", 7, BEARER)))
  check("binding: origin is the sealed one", other.origin == "https://other.example.org:8443" && other.principal == 7L)

  // What may be sealed (item 4: https only).
  for (origin in listOf("https://conch.example.org", "https://10.0.0.2:8443", "HTTPS://Conch.Example.org", "https://[::1]:443")) {
    check("keepable: $origin", KeptSignInRecord.keepableOrigin(origin))
  }
  for (origin in listOf("http://conch.example.org", "https://conch.example.org/", "https://conch.example.org/app", "https://user@conch.example.org", "https://", "conch.example.org", "https://a.example.org?x=1", "https://a.example.org#f", "https://a b")) {
    check("not keepable: $origin", !KeptSignInRecord.keepableOrigin(origin))
  }
  check("seal refuses http", throws<IllegalArgumentException> { sealWith(key, KeptSignInRecord.Kept("http://conch.example.org", 42, BEARER)) })
  check("seal refuses principal 0", throws<IllegalArgumentException> { sealWith(key, KeptSignInRecord.Kept(ORIGIN, 0, BEARER)) })
  check("seal refuses an empty bearer", throws<IllegalArgumentException> { sealWith(key, KeptSignInRecord.Kept(ORIGIN, 42, "")) })
}

fun gateTests() {
  val pinned = File(System.getProperty("conch.repo"), "mobile/android-release-cert.sha256").readLines()
    .map { it.trim() }.first { it.isNotEmpty() && !it.startsWith("#") }.replace(":", "").lowercase()
  check("the pinned certificate is mobile/android-release-cert.sha256's", pinned == KeptSignInGate.RELEASE_CERT_SHA256)

  // A certificate whose SHA-256 is the pin cannot be made here; signedForRelease
  // compares sha256Hex(signer), so the rule is checked with that function.
  val someCert = "not the release certificate".toByteArray()
  check("an unpinned signer is not the release", !KeptSignInGate.signedForRelease(listOf(someCert)))
  check("no signer is not the release", !KeptSignInGate.signedForRelease(emptyList()))
  check("sha256Hex", KeptSignInGate.sha256Hex(ByteArray(0)) == "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855")

  val r = KeptSignInGate.RELEASE_BUILD_TYPE
  val id = KeptSignInGate.RELEASE_APPLICATION_ID
  check("variant: release", KeptSignInGate.variantAllows(r, id))
  check("variant: spike refused", !KeptSignInGate.variantAllows("spike", "$id.spike"))
  check("variant: debug refused", !KeptSignInGate.variantAllows("debug", "$id.debug"))
  check("variant: release type under another ID refused", !KeptSignInGate.variantAllows(r, "$id.spike"))
  check("variant: spike type under the release ID refused", !KeptSignInGate.variantAllows("spike", id))

  // The order of refusals, with the signer check stood in by an empty list
  // (never the release) or skipped by asking about the later rules directly.
  val level = KeptSignInGate.KeyLevel.TRUSTED_ENVIRONMENT
  check("refusal: spike", KeptSignInGate.refusal("spike", "$id.spike", emptyList(), true, true, level) == KeptSignInGate.Refusal.NOT_RELEASE_BUILD)
  check("refusal: release ID, unpinned signer", KeptSignInGate.refusal(r, id, listOf(someCert), true, true, level) == KeptSignInGate.Refusal.NOT_RELEASE_BUILD)
  check("refusal: two signers", KeptSignInGate.refusal(r, id, listOf(someCert, someCert), true, true, level) == KeptSignInGate.Refusal.NOT_RELEASE_BUILD)
  check("hardware: TEE", KeptSignInGate.hardware(KeptSignInGate.KeyLevel.TRUSTED_ENVIRONMENT))
  check("hardware: StrongBox", KeptSignInGate.hardware(KeptSignInGate.KeyLevel.STRONGBOX))
  check("hardware: software refused", !KeptSignInGate.hardware(KeptSignInGate.KeyLevel.SOFTWARE))
  check("hardware: unknown refused", !KeptSignInGate.hardware(KeptSignInGate.KeyLevel.UNKNOWN))
  check("refusal codes are the ones src/logic/kept.ts knows",
    KeptSignInGate.Refusal.values().map { it.code }.toSet() ==
      setOf("not_release_build", "no_screen_lock", "no_strong_authentication", "no_hardware_key", "keystore_unavailable"))

  // The variant this test was built for (CI: spike). Only the release build
  // type under the release ID passes the variant rule.
  val thisVariant = KeptSignInGate.variantAllows(BuildConfig.BUILD_TYPE, BuildConfig.APPLICATION_ID)
  check("this ${BuildConfig.BUILD_TYPE} build keeps only if it is the release", thisVariant == (BuildConfig.BUILD_TYPE == "release" && BuildConfig.APPLICATION_ID == id))
  if (BuildConfig.BUILD_TYPE != "release") {
    check("this ${BuildConfig.BUILD_TYPE} build refuses to keep",
      KeptSignInGate.refusal(BuildConfig.BUILD_TYPE, BuildConfig.APPLICATION_ID, emptyList(), true, true, level) == KeptSignInGate.Refusal.NOT_RELEASE_BUILD)
    println("keptSignInTest: the ${BuildConfig.BUILD_TYPE} build (${BuildConfig.APPLICATION_ID}) refuses to keep a sign-in")
  }
}

// The kept/ directory (files/kept, KeptSignInModule.DIR) must not leave in a
// cloud backup or a device transfer (item 8).
fun backupTests() {
  val app = File(System.getProperty("conch.app"))
  val manifest = File(app, "src/main/AndroidManifest.xml").readText()
  check("manifest: allowBackup false", manifest.contains("android:allowBackup=\"false\""))
  check("manifest: dataExtractionRules", manifest.contains("android:dataExtractionRules=\"@xml/data_extraction_rules\""))
  check("manifest: fullBackupContent", manifest.contains("android:fullBackupContent=\"@xml/backup_rules\""))

  fun excludes(file: String, section: String?): Boolean {
    val doc = DocumentBuilderFactory.newInstance().newDocumentBuilder().parse(File(app, "src/main/res/xml/$file"))
    val root = if (section == null) doc.documentElement else doc.getElementsByTagName(section).item(0) ?: return false
    val children = (root as org.w3c.dom.Element).getElementsByTagName("exclude")
    val excluded = (0 until children.length).map { children.item(it) as org.w3c.dom.Element }
      .filter { it.getAttribute("domain") == "file" }.map { it.getAttribute("path") }
    val includes = (root as org.w3c.dom.Element).getElementsByTagName("include").length
    return includes == 0 && (excluded.contains(".") || excluded.contains("${KeptSignInModule.DIR}/"))
  }
  check("data extraction: cloud backup excludes kept/", excludes("data_extraction_rules.xml", "cloud-backup"))
  check("data extraction: device transfer excludes kept/", excludes("data_extraction_rules.xml", "device-transfer"))
  check("full backup content excludes kept/", excludes("backup_rules.xml", null))
}

// No secret reaches logcat: the module's sources never log, print or pass an
// exception's message on.
fun sourceTests() {
  val dir = File(System.getProperty("conch.app"), "src/main/java/com/conchspike")
  for (name in listOf("KeptSignInModule.kt", "KeptSignInRecord.kt", "KeptSignInGate.kt")) {
    val text = File(dir, name).readText()
    for (banned in listOf("android.util.Log", "Log.", "println(", "print(", "printStackTrace", ".message", "localizedMessage", "System.out", "System.err")) {
      check("$name does not use $banned", !text.contains(banned))
    }
  }
}

fun main() {
  recordTests()
  gateTests()
  backupTests()
  sourceTests()
  println("keptSignInTest: $passed passed, $failures failed")
  if (failures > 0) exitProcess(1)
}
