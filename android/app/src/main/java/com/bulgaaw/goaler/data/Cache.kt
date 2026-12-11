package com.bulgaaw.goaler.data

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.KSerializer
import java.io.File

/** JSON files in one folder: the last server copies (cache) or unsent edits (drafts). */
class Cache(private val dir: File) {
    init { dir.mkdirs() }

    suspend fun <T> read(name: String, ser: KSerializer<T>): T? = withContext(Dispatchers.IO) {
        val f = File(dir, name)
        if (!f.exists()) null else runCatching { json.decodeFromString(ser, f.readText()) }.getOrNull()
    }

    /** Atomic: a unique temp file renamed over the target, so parallel writers can't interleave. */
    suspend fun <T> write(name: String, ser: KSerializer<T>, v: T) = withContext(Dispatchers.IO) {
        dir.mkdirs()
        val tmp = File.createTempFile("$name.", ".tmp", dir)
        try {
            tmp.writeText(json.encodeToString(ser, v))
            if (!tmp.renameTo(File(dir, name))) tmp.delete()
        } catch (e: Exception) {
            tmp.delete()
            throw e
        }
    }

    suspend fun delete(name: String) = withContext(Dispatchers.IO) { File(dir, name).delete() }

    suspend fun names(): List<String> = withContext(Dispatchers.IO) {
        dir.list()?.filterNot { it.endsWith(".tmp") }.orEmpty()
    }

    fun clear() {
        dir.listFiles()?.forEach { it.delete() }
    }
}
