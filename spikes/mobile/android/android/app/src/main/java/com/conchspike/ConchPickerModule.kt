package com.conchspike

import android.app.Activity
import android.content.ActivityNotFoundException
import android.content.ContentResolver
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.ImageDecoder
import android.graphics.PixelFormat
import android.net.Uri
import android.os.Build
import android.os.CancellationSignal
import android.os.Handler
import android.os.Looper
import android.os.ext.SdkExtensions
import android.provider.MediaStore
import android.provider.OpenableColumns
import android.util.Base64
import android.util.Size
import com.facebook.react.bridge.Arguments
import com.facebook.react.bridge.BaseActivityEventListener
import com.facebook.react.bridge.Promise
import com.facebook.react.bridge.ReactApplicationContext
import com.facebook.react.bridge.ReactContextBaseJavaModule
import com.facebook.react.bridge.ReactMethod
import com.facebook.react.bridge.WritableMap
import com.facebook.react.modules.blob.BlobModule
import com.conchspike.picture.core.imageTypeOf
import com.conchspike.picture.core.isOwn
import com.conchspike.picture.core.mayDraw
import com.conchspike.picture.core.readUpTo
import java.io.ByteArrayOutputStream
import java.io.Closeable
import java.util.concurrent.Executors
import kotlin.math.max
import kotlin.math.roundToInt

/**
 * The pictures of direct messages (#3334, ADR-016's amendment, item 7):
 * choosing one with the system's own picker, and a small copy of one to draw.
 * Framework calls only, no library.
 *
 *  - The picker is another app's screen, and it hands over the one picture the
 *    person chose. The app has no permission to read photos or storage and
 *    must not get one (CheckPicturePermissions in app/build.gradle).
 *  - A picture's bytes are only ever in memory: this module writes no file,
 *    and it logs nothing.
 *  - Another app answers for the chosen picture and may be slow, endless or
 *    lying about it. Reading has a thread of its own for each picture, a size
 *    it never passes and a time limit, and holds up no other call.
 *  - The rules are in picture/core/Picture.kt.
 */
class ConchPickerModule(private val context: ReactApplicationContext) : ReactContextBaseJavaModule(context) {
  override fun getName() = NAME

  // The small copies, one at a time: each can hold a whole picture.
  private val work = Executors.newSingleThreadExecutor()
  private val main = Handler(Looper.getMainLooper())
  private var current: Pick? = null

  // One choice, from the picker to its one answer. The first answer counts:
  // the picture, a time that ran out, or a cancel.
  private inner class Pick(val max: Int, private val promise: Promise) {
    val signal = CancellationSignal()
    private var stream: Closeable? = null
    private var answered = false
    val outOfTime = Runnable { end(status("unreadable")) }

    // opened keeps the stream to close it; false when it is too late.
    @Synchronized
    fun opened(opened: Closeable): Boolean {
      stream = opened
      return !answered
    }

    // answer makes the value only when it is the first, so that nobody holds
    // bytes that were not asked for any more.
    fun answer(value: () -> WritableMap?): Boolean {
      synchronized(this) {
        if (answered) return false
        answered = true
      }
      main.removeCallbacks(outOfTime)
      done(this)
      promise.resolve(value())
      return true
    }

    // end answers without a picture and breaks off the reading. Both calls go
    // to the other app, so they are not made on a thread anybody waits for.
    fun end(value: WritableMap?) {
      if (!answer { value }) return
      Thread({
        // It is given up whether these succeed or not.
        runCatching { signal.cancel() }
        runCatching { synchronized(this) { stream }?.close() }
      }, "conch-picture-end").start()
    }
  }

  @Synchronized
  private fun done(pick: Pick) {
    if (current === pick) current = null
  }

  @Synchronized
  private fun begin(pick: Pick): Boolean {
    if (current != null) return false
    current = pick
    return true
  }

  @Synchronized
  private fun now(): Pick? = current

  private val results = object : BaseActivityEventListener() {
    override fun onActivityResult(activity: Activity, requestCode: Int, resultCode: Int, data: Intent?) {
      if (requestCode != REQUEST) return
      // None when it was cancelled with the picker still up.
      val pick = now() ?: return
      val uri = data?.data
      if (resultCode != Activity.RESULT_OK || uri == null) {
        pick.answer { null }
        return
      }
      main.postDelayed(pick.outOfTime, READ_LIMIT_MS)
      Thread({ read(uri, pick) }, "conch-picture").start()
    }
  }

  override fun initialize() {
    super.initialize()
    context.addActivityEventListener(results)
  }

  override fun invalidate() {
    context.removeActivityEventListener(results)
    now()?.end(null)
    work.shutdown()
    super.invalidate()
  }

  /**
   * Lets the person choose a picture and reads it. Answers null when they
   * chose none, else a status, and with "picked" the bytes, as a blob in React
   * Native's memory, with their name and type. Nothing is kept of a picture
   * larger than maxBytes.
   */
  @ReactMethod
  fun pick(maxBytes: Double, promise: Promise) {
    val activity = context.currentActivity
    val pick = Pick(maxBytes.toInt(), promise)
    if (activity == null || !begin(pick)) {
      promise.resolve(null)
      return
    }
    for (intent in listOfNotNull(photoPicker(), documents())) {
      try {
        activity.startActivityForResult(intent, REQUEST)
        return
      } catch (_: ActivityNotFoundException) {
        // The phone has no such picker: the next one.
      }
    }
    pick.answer { status("no_picker") }
  }

  /** Gives up a choice, or the reading of it: signed out. */
  @ReactMethod
  fun cancel() {
    now()?.end(null)
  }

  // Android's photo picker, where the phone has it (built in from Android 13,
  // and as an update before).
  private fun photoPicker(): Intent? =
    if (SdkExtensions.getExtensionVersion(Build.VERSION_CODES.R) >= 2) Intent(MediaStore.ACTION_PICK_IMAGES).setType("image/*") else null

  private fun documents() = Intent(Intent.ACTION_OPEN_DOCUMENT).addCategory(Intent.CATEGORY_OPENABLE).setType("image/*")

  private fun status(status: String) = Arguments.createMap().apply { putString("status", status) }

  // read runs on the picture's own thread. Every call here asks the other app,
  // and any of them can take as long as that app likes.
  private fun read(uri: Uri, pick: Pick) {
    val problem = try {
      // Only what another app serves: never a path, which could be one of ours.
      if (uri.scheme != ContentResolver.SCHEME_CONTENT || isOwn(uri.authority, context.packageName)) "unreadable" else take(uri, pick)
    } catch (_: Exception) {
      "unreadable"
    } catch (_: OutOfMemoryError) {
      "unreadable"
    }
    if (problem != null) pick.answer { status(problem) }
  }

  // take reads the picture and answers with it, or says why not.
  private fun take(uri: Uri, pick: Pick): String? {
    val resolver = context.contentResolver
    val type = imageTypeOf(resolver.getType(uri)) ?: return "unreadable"
    var name: String? = null
    var size = -1L
    resolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME, OpenableColumns.SIZE), null, null, null, pick.signal)?.use {
      if (it.moveToFirst()) {
        name = it.getString(0)
        if (!it.isNull(1)) size = it.getLong(1)
      }
    }
    if (size > pick.max) return "too_large"
    val file = resolver.openAssetFileDescriptor(uri, "r", pick.signal) ?: return "unreadable"
    val bytes = file.use {
      val stream = it.createInputStream()
      if (!pick.opened(stream)) return null
      // What it said of the size was not binding: the reading counts.
      stream.use { s -> readUpTo(s, pick.max, size) }
    } ?: return "too_large"
    if (bytes.isEmpty()) return "unreadable"
    val blobs = context.getNativeModule(BlobModule::class.java) ?: return "unreadable"
    pick.answer {
      status("picked").apply {
        putString("blobId", blobs.store(bytes))
        putInt("size", bytes.size)
        putString("type", type)
        putString("name", name?.takeIf { it.isNotBlank() })
      }
    }
    return null
  }

  /**
   * A small copy of a picture held as a blob, as a data: address, the right
   * way up and at most maxEdge pixels long; null when Android cannot draw it,
   * or when that could take more memory than a phone has to spare. The size
   * asked of the decoder does not bound its memory: many pictures are first
   * decoded in full, whatever comes out in the end. So the picture's own size
   * is looked at first (mayDraw), before any of it is decoded.
   */
  @ReactMethod
  fun preview(blobId: String, offset: Double, size: Double, maxEdge: Double, promise: Promise) {
    work.execute {
      promise.resolve(
        try {
          context.getNativeModule(BlobModule::class.java)?.resolve(blobId, offset.toInt(), size.toInt())?.let { small(it, maxEdge.toInt()) }
        } catch (_: Exception) {
          null
        } catch (_: OutOfMemoryError) {
          null
        },
      )
    }
  }

  private fun small(bytes: ByteArray, maxEdge: Int) =
    ImageDecoder.decodeBitmap(ImageDecoder.createSource(bytes)) { decoder, info, _ ->
      // Thrown here, it ends decodeBitmap before it takes any memory.
      if (!mayDraw(info.mimeType, info.size.width, info.size.height, bytes)) throw IllegalArgumentException()
      decoder.allocator = ImageDecoder.ALLOCATOR_SOFTWARE
      // Must stay, though it draws nothing: an Ultra HDR photo carries a second
      // JPEG, its gain map, which Android 14 and later decode too, of whatever
      // size it is. The size looked at above is not the gain map's, and no test
      // sees it. With a post processor the decoder leaves the gain map alone.
      // UNKNOWN keeps the picture as it is.
      decoder.setPostProcessor { PixelFormat.UNKNOWN }
      val target = fit(info.size, maxEdge)
      if (target != info.size) decoder.setTargetSize(target.width, target.height)
    }.let { bitmap ->
      val out = ByteArrayOutputStream()
      bitmap.compress(Bitmap.CompressFormat.WEBP_LOSSY, 85, out)
      val map = Arguments.createMap().apply {
        putString("uri", "data:image/webp;base64," + Base64.encodeToString(out.toByteArray(), Base64.NO_WRAP))
        putInt("width", bitmap.width)
        putInt("height", bitmap.height)
      }
      bitmap.recycle()
      map
    }

  private fun fit(size: Size, maxEdge: Int): Size {
    val scale = maxEdge.toDouble() / max(size.width, size.height)
    if (scale >= 1) return size
    return Size(max(1, (size.width * scale).roundToInt()), max(1, (size.height * scale).roundToInt()))
  }

  companion object {
    const val NAME = "ConchPicker"
    // Any number no other listener of this activity answers to.
    private const val REQUEST = 0x3334
    // From the choice to the last byte: long enough for a photo from a cloud.
    private const val READ_LIMIT_MS = 60_000L
  }
}
