package com.bulgaaw.goaler.data

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.encodeToJsonElement
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.MultipartBody
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.RequestBody
import okhttp3.RequestBody.Companion.toRequestBody
import java.io.IOException
import java.util.UUID
import java.util.concurrent.TimeUnit

val json = Json {
    ignoreUnknownKeys = true
    explicitNulls = false
    encodeDefaults = false
}

/** A non-2xx answer from the server. */
class ApiException(
    val status: Int,
    val code: String,
    override val message: String,
    val body: String,
    /** The session token the request was sent with. */
    val token: String? = null,
) : IOException(message)

/** 401: the token is gone (signed out elsewhere, password changed, too many wrong passcodes). */
fun Throwable.isUnauthorized() = this is ApiException && status == 401

/** Network trouble rather than a server answer. */
fun Throwable.isOffline() = this is IOException && this !is ApiException

class Api(private val baseUrl: () -> String, private val token: () -> String?) {
    private val client = OkHttpClient.Builder()
        .connectTimeout(10, TimeUnit.SECONDS)
        .readTimeout(20, TimeUnit.SECONDS)
        .writeTimeout(20, TimeUnit.SECONDS)
        .callTimeout(30, TimeUnit.SECONDS)
        .build()

    /** Photos on a slow connection need longer than JSON does. */
    private val uploadClient = client.newBuilder()
        .readTimeout(60, TimeUnit.SECONDS)
        .writeTimeout(60, TimeUnit.SECONDS)
        .callTimeout(3, TimeUnit.MINUTES)
        .build()

    private val jsonType = "application/json; charset=utf-8".toMediaType()

    private suspend fun call(method: String, path: String, body: JsonElement? = null, key: String? = null): String =
        send(client, method, path, body?.let { json.encodeToString(JsonElement.serializer(), it).toRequestBody(jsonType) }, key)
            .decodeToString()

    private suspend fun send(client: OkHttpClient, method: String, path: String, body: RequestBody?, key: String? = null): ByteArray =
        withContext(Dispatchers.IO) {
            val rb = Request.Builder().url(baseUrl().trimEnd('/') + "/api/v1" + path)
            val used = token()
            used?.let { rb.header("Authorization", "Bearer $it") }
            key?.let { rb.header("Idempotency-Key", it) }
            rb.header("X-Goaler-Features", "images")
            rb.method(method, body ?: if (method == "GET" || method == "DELETE") null else ByteArray(0).toRequestBody(null))
            client.newCall(rb.build()).execute().use { res ->
                val bytes = res.body.bytes()
                if (!res.isSuccessful) {
                    val text = bytes.decodeToString()
                    val err = runCatching { json.decodeFromString<ApiErrorBody>(text) }.getOrNull()
                    throw ApiException(res.code, err?.error ?: "", err?.message?.ifBlank { null } ?: "Something went wrong.", text, used)
                }
                bytes
            }
        }

    /** Retries a create with the same Idempotency-Key, so a lost response can't duplicate it. */
    private suspend fun create(path: String, body: JsonElement): String = retrying { call("POST", path, body, it) }

    private suspend fun <T> retrying(send: suspend (key: String) -> T): T {
        val key = UUID.randomUUID().toString()
        var attempt = 0
        while (true) {
            try {
                return send(key)
            } catch (e: IOException) {
                if (e is ApiException || ++attempt >= 3) throw e
                delay(600L * attempt)
            }
        }
    }

    private inline fun <reified T> String.parse(): T = json.decodeFromString(this)

    private fun obj(vararg pairs: Pair<String, Any?>): JsonObject = buildJsonObject {
        for ((k, v) in pairs) when (v) {
            null -> put(k, JsonNull)
            is String -> put(k, v)
            is Number -> put(k, v)
            is Boolean -> put(k, v)
            is JsonElement -> put(k, v)
            else -> error("unsupported $v")
        }
    }

    // ---- server & auth ----
    suspend fun server(): ServerInfo = call("GET", "/server").parse()
    suspend fun login(username: String, password: String, tz: String): Session =
        call("POST", "/login", obj("username" to username, "password" to password, "timezone" to tz)).parse()
    suspend fun signup(username: String, password: String, email: String, tz: String): Session =
        call("POST", "/signup", obj("username" to username, "password" to password, "email" to email, "timezone" to tz)).parse()
    suspend fun logout() { call("POST", "/logout") }
    suspend fun me(): User = call("GET", "/me").parse()
    suspend fun updateMe(
        email: String? = null,
        timezone: String? = null,
        onceClear: String? = null,
        hideDoneRecurring: Boolean? = null,
    ): User {
        val pairs = buildList {
            email?.let { add("email" to it) }
            timezone?.let { add("timezone" to it) }
            onceClear?.let { add("once_clear" to it) }
            hideDoneRecurring?.let { add("hide_done_recurring" to it) }
        }
        return call("PATCH", "/me", obj(*pairs.toTypedArray())).parse()
    }
    suspend fun changePassword(current: String, new: String): Session =
        call("POST", "/me/password", obj("current" to current, "new" to new)).parse()
    /** Confirms the user saved recovery key [id] (null: whichever key is pending). */
    suspend fun ackRecoveryKey(id: String?) {
        call("POST", "/me/recovery-key/ack", id?.let { obj("recovery_key_id" to it) })
    }
    suspend fun checkPasscode(pin: String) { call("POST", "/passcode/check", obj("pin" to pin)) }
    suspend fun setPasscode(pin: String, current: String): User =
        call("PUT", "/passcode", obj("pin" to pin, "current" to current)).parse()
    suspend fun disablePasscode(pin: String): User = call("DELETE", "/passcode", obj("pin" to pin)).parse()

    // ---- goals & sticky notes ----
    suspend fun today(): Today = call("GET", "/today").parse()
    suspend fun createGoal(title: String, kind: String, points: Int, tagId: Long?): Goal {
        val pairs = mutableListOf<Pair<String, Any?>>("title" to title, "kind" to kind, "points" to points)
        if (tagId != null) pairs += "tag_id" to tagId
        return create("/goals", obj(*pairs.toTypedArray())).parse()
    }
    /** [tagId] null clears the goal's flag. */
    suspend fun updateGoal(id: Long, title: String, kind: String, points: Int, tagId: Long?): GoalResult =
        call("PUT", "/goals/$id", obj("title" to title, "kind" to kind, "points" to points, "tag_id" to (tagId ?: 0L))).parse()

    /** Returns the existing flag when one already has this name. */
    suspend fun createTag(name: String): Tag = create("/tags", obj("name" to name)).parse()
    suspend fun updateTag(id: Long, name: String? = null, color: String? = null, hidden: Boolean? = null): Tag {
        val pairs = buildList {
            name?.let { add("name" to it) }
            color?.let { add("color" to it) }
            hidden?.let { add("hidden" to it) }
        }
        return call("PATCH", "/tags/$id", obj(*pairs.toTypedArray())).parse()
    }
    suspend fun deleteTag(id: Long) { call("DELETE", "/tags/$id") }
    suspend fun deleteGoal(id: Long): PointsOnly = call("DELETE", "/goals/$id").parse()
    /** complete/undo are idempotent per period on the server for once/daily/weekly goals. */
    suspend fun completeGoal(id: Long): GoalResult = call("POST", "/goals/$id/complete").parse()
    suspend fun undoGoal(id: Long): GoalResult = call("POST", "/goals/$id/undo").parse()

    suspend fun createNote(title: String, body: String, color: String, pinned: Boolean, imageIds: List<String>): Note =
        create("/notes", obj("title" to title, "body" to body, "color" to color, "pinned" to pinned, "image_ids" to json.encodeToJsonElement(imageIds))).parse()
    /** Returns null when the emptied note was deleted. */
    suspend fun updateNote(id: Long, title: String, body: String, color: String, pinned: Boolean, imageIds: List<String>): Note? {
        val text = call(
            "PUT", "/notes/$id",
            obj("title" to title, "body" to body, "color" to color, "pinned" to pinned, "image_ids" to json.encodeToJsonElement(imageIds)),
        )
        return if (text.isBlank()) null else text.parse()
    }
    suspend fun deleteNote(id: Long) { call("DELETE", "/notes/$id") }

    // ---- images ----
    /** Stores an image file. It belongs to nothing until a note is saved with its id. */
    suspend fun uploadImage(data: ByteArray): NoteImage {
        val body = MultipartBody.Builder().setType(MultipartBody.FORM)
            .addFormDataPart("file", "image", data.toRequestBody("application/octet-stream".toMediaType()))
            .build()
        return retrying { send(uploadClient, "POST", "/images", body, it) }.decodeToString().parse()
    }
    suspend fun image(id: String, thumb: Boolean): ByteArray =
        send(client, "GET", "/images/$id" + if (thumb) "?size=thumb" else "", null)

    // ---- docs & folders ----
    suspend fun docs(): DocTree = call("GET", "/docs").parse()
    suspend fun doc(id: Long): Doc = call("GET", "/docs/$id").parse()
    suspend fun createDoc(folderId: Long?, title: String = "", blocks: List<Block> = emptyList()): Doc =
        create("/docs", obj("title" to title, "folder_id" to folderId, "blocks" to json.encodeToJsonElement(blocks))).parse()
    /** Saves over version [base]; 409 (ApiException code "conflict") when it changed elsewhere. */
    suspend fun saveDoc(id: Long, title: String, blocks: List<Block>, base: Long): Doc =
        call("PUT", "/docs/$id", obj("title" to title, "blocks" to json.encodeToJsonElement(blocks), "base_version" to base)).parse()
    suspend fun docMarkdown(id: Long): String = call("GET", "/docs/$id/markdown")
    suspend fun moveDoc(id: Long, folderId: Long?) { call("PUT", "/docs/$id/folder", obj("folder_id" to folderId)) }
    suspend fun deleteDoc(id: Long) { call("DELETE", "/docs/$id") }
    suspend fun createFolder(name: String, parentId: Long?): Folder =
        create("/folders", obj("name" to name, "parent_id" to parentId)).parse()
    suspend fun renameFolder(id: Long, name: String): Folder = call("PATCH", "/folders/$id", obj("name" to name)).parse()
    suspend fun moveFolder(id: Long, parentId: Long?) { call("PUT", "/folders/$id/parent", obj("parent_id" to parentId)) }
    suspend fun deleteFolder(id: Long) { call("DELETE", "/folders/$id") }

    fun conflictDoc(e: ApiException): Doc? = runCatching { json.decodeFromString<ConflictBody>(e.body).doc }.getOrNull()
}
