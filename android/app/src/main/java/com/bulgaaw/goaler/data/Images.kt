package com.bulgaaw.goaler.data

import android.content.ContentResolver
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.ImageDecoder
import android.graphics.Matrix
import android.media.ExifInterface
import android.net.Uri
import android.os.Build
import android.util.LruCache
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.async
import kotlinx.coroutines.sync.Semaphore
import kotlinx.coroutines.sync.withPermit
import kotlinx.coroutines.withContext
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.InputStream
import java.nio.ByteBuffer

/** The server's limits (imaging.MaxUpload, imaging.MaxEdge). */
const val MAX_IMAGE_UPLOAD = 10 shl 20
const val MAX_IMAGE_EDGE = 2048

private val imageId = Regex("[A-Za-z0-9_-]{22}")

/**
 * The images of notes, fetched with the session and kept in app-private
 * storage (an id's bytes never change) until sign-out. Main thread only,
 * except inside withContext.
 */
class Images(private val dir: File, private val scope: CoroutineScope, private val fetch: suspend (id: String, thumb: Boolean) -> ByteArray) {
    private val memory = object : LruCache<String, Bitmap>((Runtime.getRuntime().maxMemory() / 6).coerceAtMost(192L shl 20).toInt()) {
        override fun sizeOf(key: String, value: Bitmap) = value.allocationByteCount
    }
    private val loading = mutableMapOf<String, Deferred<Bitmap>>()
    private val slots = Semaphore(4)
    /** Changes at sign-out, so a download still running can't leave a file behind. */
    @Volatile private var session = Any()

    private fun name(id: String, thumb: Boolean) = if (thumb) "$id.thumb" else id

    fun cached(id: String, thumb: Boolean): Bitmap? = memory.get(name(id, thumb))

    /** Loads an image, from the phone if it is there. Throws when offline or gone. */
    suspend fun load(id: String, thumb: Boolean): Bitmap {
        require(imageId.matches(id)) // it becomes a file name
        val key = name(id, thumb)
        memory.get(key)?.let { return it }
        // In the app's scope: a card scrolling away doesn't cancel it for others.
        val job = loading.getOrPut(key) {
            val s = session
            scope.async {
                try {
                    val bmp = slots.withPermit { read(id, thumb, s) }
                    if (s === session) memory.put(key, bmp)
                    bmp
                } finally {
                    if (s === session) loading -= key
                }
            }
        }
        return job.await()
    }

    private suspend fun read(id: String, thumb: Boolean, s: Any): Bitmap = withContext(Dispatchers.IO) {
        val f = File(dir, name(id, thumb))
        if (f.exists()) {
            decode(f.readBytes())?.let {
                f.setLastModified(System.currentTimeMillis())
                return@withContext it
            }
            f.delete() // damaged
        }
        val data = fetch(id, thumb)
        val bmp = decode(data) ?: throw IllegalStateException("not an image")
        runCatching { store(f, data, s) } // a full disk only costs the cached copy
        bmp
    }

    private fun store(f: File, data: ByteArray, s: Any): Unit = synchronized(dir) {
        if (s !== session) return
        dir.mkdirs()
        val tmp = File(dir, "${f.name}.tmp")
        try {
            tmp.writeBytes(data)
            if (!tmp.renameTo(f)) tmp.delete()
        } catch (e: Exception) {
            tmp.delete()
            throw e
        }
        prune()
    }

    /** Drops the longest unseen files past the disk limit. */
    private fun prune() {
        val files = dir.listFiles()?.map { Triple(it, it.length(), it.lastModified()) } ?: return
        var total = files.sumOf { it.second }
        for ((file, size, _) in files.sortedBy { it.third }) {
            if (total <= DISK_LIMIT) return
            if (file.delete()) total -= size
        }
    }

    fun clear() {
        synchronized(dir) {
            session = Any()
            dir.listFiles()?.forEach { it.delete() }
        }
        loading.clear()
        memory.evictAll()
    }

    companion object {
        private const val DISK_LIMIT = 200L shl 20

        private fun decode(data: ByteArray): Bitmap? {
            val o = BitmapFactory.Options().apply { inJustDecodeBounds = true }
            BitmapFactory.decodeByteArray(data, 0, data.size, o)
            if (o.outWidth <= 0 || o.outHeight <= 0) return null
            val opts = BitmapFactory.Options().apply { inSampleSize = sampleSize(o.outWidth, o.outHeight, MAX_IMAGE_EDGE) }
            return BitmapFactory.decodeByteArray(data, 0, data.size, opts)
        }
    }
}

/** The power of two to shrink a w x h image by so that no edge is over [max]. */
fun sampleSize(w: Int, h: Int, max: Int): Int {
    var s = 1
    while (maxOf(w, h) / s > max) s *= 2
    return s
}

/** The size of a w x h image scaled down to fit [max]. */
fun fitWithin(w: Int, h: Int, max: Int): Pair<Int, Int> {
    val edge = maxOf(w, h)
    if (edge <= max) return w to h
    return maxOf(1, (w.toLong() * max / edge).toInt()) to maxOf(1, (h.toLong() * max / edge).toInt())
}

/**
 * The bytes to upload for a picked photo: the file itself when the server
 * takes it, else (HEIC, AVIF, over 10 MB) a JPEG or PNG made here. Null if it
 * can't be read.
 */
suspend fun readPickedImage(resolver: ContentResolver, uri: Uri): ByteArray? = withContext(Dispatchers.IO) {
    val type = resolver.getType(uri)
    val data = resolver.openInputStream(uri)?.use { it.readUpTo(MAX_PICKED) } ?: return@withContext null
    if (data.size <= MAX_IMAGE_UPLOAD && type in setOf("image/jpeg", "image/png", "image/gif", "image/webp")) return@withContext data
    val bmp = decodeUpright(data) ?: return@withContext null
    val out = ByteArrayOutputStream()
    if (bmp.hasAlpha()) bmp.compress(Bitmap.CompressFormat.PNG, 100, out) else bmp.compress(Bitmap.CompressFormat.JPEG, 92, out)
    bmp.recycle()
    out.toByteArray()
}

private const val MAX_PICKED = 100 shl 20

private fun InputStream.readUpTo(limit: Int): ByteArray? {
    val out = ByteArrayOutputStream()
    val buf = ByteArray(64 * 1024)
    while (true) {
        val n = read(buf)
        if (n < 0) return out.toByteArray()
        if (out.size() + n > limit) return null
        out.write(buf, 0, n)
    }
}

/** Decodes a photo shrunk to the server's size, turned the way it was taken. */
private fun decodeUpright(data: ByteArray): Bitmap? {
    if (Build.VERSION.SDK_INT >= 28) {
        return ImageDecoder.decodeBitmap(ImageDecoder.createSource(ByteBuffer.wrap(data))) { d, info, _ ->
            val (w, h) = fitWithin(info.size.width, info.size.height, MAX_IMAGE_EDGE)
            d.setTargetSize(w, h)
            d.allocator = ImageDecoder.ALLOCATOR_SOFTWARE
        }
    }
    val o = BitmapFactory.Options().apply { inJustDecodeBounds = true }
    BitmapFactory.decodeByteArray(data, 0, data.size, o)
    if (o.outWidth <= 0 || o.outHeight <= 0) return null
    val bmp = BitmapFactory.decodeByteArray(
        data, 0, data.size,
        BitmapFactory.Options().apply { inSampleSize = sampleSize(o.outWidth, o.outHeight, MAX_IMAGE_EDGE) },
    ) ?: return null
    val turn = when (runCatching { ExifInterface(data.inputStream()).getAttributeInt(ExifInterface.TAG_ORIENTATION, 0) }.getOrDefault(0)) {
        ExifInterface.ORIENTATION_ROTATE_90 -> 90f
        ExifInterface.ORIENTATION_ROTATE_180 -> 180f
        ExifInterface.ORIENTATION_ROTATE_270 -> 270f
        else -> return bmp
    }
    return Bitmap.createBitmap(bmp, 0, 0, bmp.width, bmp.height, Matrix().apply { postRotate(turn) }, true)
}
