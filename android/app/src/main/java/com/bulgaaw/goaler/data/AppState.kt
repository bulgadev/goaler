package com.bulgaaw.goaler.data

import android.content.Context
import android.net.Uri
import android.os.SystemClock
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.builtins.ListSerializer
import java.io.File
import java.security.MessageDigest
import java.util.TimeZone
import java.util.concurrent.ConcurrentHashMap

private class Box<T>(val value: T)

/** App-wide state and every server call. One instance, owned by GoalerApp. */
class AppState(private val context: Context) {
    val prefs = Prefs(context)
    val cache = Cache(File(context.filesDir, "cache"))
    @Volatile private var token: String? = prefs.token
    val api = Api({ prefs.server }, { token })
    val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main.immediate)
    val images = Images(File(context.filesDir, "images"), scope) { id, thumb -> api.image(id, thumb) }

    val user = MutableStateFlow(if (token != null) prefs.user else null)
    val today = MutableStateFlow<Today?>(null)
    val tree = MutableStateFlow<DocTree?>(null)
    /** True while the passcode lock is up. Starts locked on a cold start. */
    val locked = MutableStateFlow(user.value?.passcode == true)
    /**
     * A recovery key the server just issued, shown until the user confirms
     * saving it. Never written to disk: if the app dies first, the server keeps
     * the account flagged (recovery_key_pending) and the web app warns.
     */
    val recoveryKey = MutableStateFlow<IssuedRecoveryKey?>(null)
    /** Short messages for a snackbar (failures only). */
    val messages = MutableSharedFlow<String>(extraBufferCapacity = 8)

    private val goalLock = Mutex()
    private var backgroundedAt = 0L

    /**
     * Unsent note edits, per account and server. Kept across sign-out and
     * cache clears so offline work is never thrown away; they sync on the
     * next sign-in as the same account.
     */
    @Volatile var drafts: Cache = draftsFor(user.value)
        private set

    private fun draftsFor(u: User?): Cache {
        val key = if (u == null) "none" else MessageDigest.getInstance("SHA-256")
            .digest("${prefs.server}\n${u.username}".toByteArray())
            .take(12).joinToString("") { "%02x".format(it) }
        return Cache(File(context.filesDir, "drafts/$key"))
    }

    /** One lock per note: saves, draft syncs and screen loads never overlap. */
    private val docLocks = ConcurrentHashMap<Long, Mutex>()
    fun docLock(id: Long): Mutex = docLocks.getOrPut(id) { Mutex() }

    /** Notes open in an editor; their own saver owns their drafts. */
    val openDocs: MutableSet<Long> = ConcurrentHashMap.newKeySet()

    init {
        // ProcessLifecycleOwner's first onStart refreshes from the server.
        if (user.value != null) scope.launch { loadCached() }
    }

    // ---- session ----

    fun signedIn(s: Session) {
        cache.clear()
        images.clear()
        token = s.token
        prefs.token = s.token
        prefs.user = s.user
        drafts = draftsFor(s.user)
        user.value = s.user
        recoveryKey.value = s.issuedRecoveryKey()
        locked.value = false
        today.value = null
        tree.value = null
        scope.launch { refreshAll() }
    }

    /** Tells the server the shown recovery key was saved, then forgets it. */
    suspend fun acknowledgeRecoveryKey() {
        val k = recoveryKey.value ?: return
        api.ackRecoveryKey(k.id)
        if (recoveryKey.value == k) recoveryKey.value = null
        user.value?.let { setUser(it.copy(recoveryKeyPending = false)) }
    }

    fun signOut() {
        val t = token
        scope.launch {
            // Best effort: the token is dropped locally either way.
            if (t != null) try { api.logout() } catch (_: Exception) {}
            signedOutLocally()
        }
    }

    private fun signedOutLocally() {
        token = null
        prefs.clearAccount()
        cache.clear()
        images.clear()
        user.value = null
        recoveryKey.value = null
        today.value = null
        tree.value = null
        locked.value = false
    }

    fun setUser(u: User) {
        prefs.user = u
        user.value = u
    }

    fun replaceToken(s: Session) {
        token = s.token
        prefs.token = s.token
        setUser(s.user)
    }

    /**
     * A 401 for the current session signs out locally. A 401 for a token that
     * was already replaced (password change, new sign-in) is ignored.
     */
    fun sessionRejected(e: Throwable): Boolean {
        if (!e.isUnauthorized()) return false
        val used = (e as ApiException).token
        if (used != null && used == token) signedOutLocally()
        return true
    }

    /** Runs a server call; on failure posts a message and returns null. */
    suspend fun <T> call(quiet: Boolean = false, block: suspend Api.() -> T): T? = try {
        api.block()
    } catch (e: Exception) {
        if (e is kotlinx.coroutines.CancellationException) throw e
        if (sessionRejected(e)) {
            // signed out (or a stale token): nothing to show
        } else if (!quiet) {
            messages.tryEmit(if (e.isOffline()) "No connection" else e.message ?: "Something went wrong.")
        }
        null
    }

    // ---- foreground / lock ----

    fun onBackground() {
        backgroundedAt = SystemClock.elapsedRealtime()
    }

    fun onForeground() {
        if (user.value == null) return
        if (user.value?.passcode == true && backgroundedAt > 0 && SystemClock.elapsedRealtime() - backgroundedAt > LOCK_AFTER_MS) {
            locked.value = true
        }
        backgroundedAt = 0
        scope.launch { refreshAll(quiet = true) }
    }

    fun unlocked() {
        locked.value = false
    }

    // ---- loading ----

    suspend fun loadCached() {
        if (today.value == null) today.value = cache.read("today.json", Today.serializer())
        if (tree.value == null) tree.value = cache.read("docs.json", DocTree.serializer())
    }

    suspend fun refreshAll(quiet: Boolean = false) {
        call(quiet = true) { me() }?.let { u ->
            val turnedOn = u.passcode && user.value?.passcode != true
            setUser(u)
            if (!u.passcode) prefs.clearPinVerifier()
            if (turnedOn) locked.value = true
        }
        refreshToday(quiet)
        syncDrafts()
        refreshDocs(quiet = true)
    }

    /**
     * Sends drafts of notes that aren't open. A draft that conflicts or whose
     * note is gone stays put; opening the note resolves it.
     */
    suspend fun syncDrafts() {
        val store = drafts
        val session = token ?: return
        for (name in store.names()) {
            if (token != session) return // account switched: these drafts belong to the old one
            val id = name.removePrefix("doc-").removeSuffix(".json").toLongOrNull() ?: continue
            if (id in openDocs) continue
            docLock(id).withLock {
                if (id in openDocs) return@withLock
                val d = store.read(name, Draft.serializer()) ?: return@withLock
                try {
                    val saved = api.saveDoc(id, d.title, d.blocks, d.base ?: return@withLock)
                    if (token != session) return
                    storeDoc(saved.copy(title = d.title))
                    store.delete(name)
                } catch (e: kotlinx.coroutines.CancellationException) {
                    throw e
                } catch (e: Exception) {
                    if (sessionRejected(e) || e.isOffline()) return
                    if (e is ApiException && e.status == 404) {
                        // Deleted elsewhere while edited here: keep the text as a new note.
                        if (token != session) return
                        val folder = tree.value?.docs?.find { it.id == id }?.folderId
                        val copy = runCatching { api.createDoc(folder, d.title, d.blocks) }.getOrNull() ?: return@withLock
                        if (token != session) return
                        storeDoc(copy)
                        store.delete(name)
                        forgetDocLocked(id)
                    }
                }
            }
        }
    }

    suspend fun refreshToday(quiet: Boolean = false) {
        call(quiet) { today() }?.let { setToday(it) }
    }

    suspend fun refreshDocs(quiet: Boolean = false) {
        call(quiet) { docs() }?.let { setTree(it) }
    }

    private suspend fun setToday(t: Today) {
        today.value = t
        cache.write("today.json", Today.serializer(), t)
    }

    private suspend fun setTree(t: DocTree) {
        tree.value = t
        cache.write("docs.json", DocTree.serializer(), t)
    }

    private fun persistToday() {
        val t = today.value ?: return
        scope.launch { cache.write("today.json", Today.serializer(), t) }
    }

    private fun persistTree() {
        val t = tree.value ?: return
        scope.launch { cache.write("docs.json", DocTree.serializer(), t) }
    }

    // ---- goals ----

    private fun patchGoal(id: Long, f: (Goal) -> Goal, pointsDelta: Int) {
        today.update { t ->
            t?.copy(
                points = Points(t.points.total + pointsDelta, t.points.today + pointsDelta),
                goals = t.goals.map { if (it.id == id) f(it) else it },
            )
        }
    }

    private fun applyResult(r: GoalResult) {
        today.update { t -> t?.copy(points = r.points, goals = t.goals.map { if (it.id == r.goal.id) r.goal else it }) }
        persistToday()
    }

    /** Check or uncheck (once/daily/weekly). Shows the change right away. */
    fun setDone(g: Goal, done: Boolean) {
        val delta = if (done) g.points else -g.points
        patchGoal(g.id, { it.copy(done = done, count = if (done) 1 else 0) }, delta)
        scope.launch {
            goalLock.withLock {
                val r = call { if (done) completeGoal(g.id) else undoGoal(g.id) }
                if (r != null) applyResult(r) else patchGoal(g.id, { it.copy(done = !done, count = if (done) 0 else 1) }, -delta)
            }
        }
    }

    /** Repeat goals: +1 or -1 for today. */
    fun addOne(g: Goal, add: Boolean) {
        if (!add && g.count == 0) return
        val delta = if (add) g.points else -g.points
        patchGoal(g.id, { it.copy(count = it.count + if (add) 1 else -1) }, delta)
        scope.launch {
            goalLock.withLock {
                val r = call { if (add) completeGoal(g.id) else undoGoal(g.id) }
                if (r != null) applyResult(r) else patchGoal(g.id, { it.copy(count = it.count + if (add) -1 else 1) }, -delta)
            }
        }
    }

    suspend fun saveGoal(id: Long?, title: String, kind: String, points: Int, tagId: Long?): Boolean {
        if (id == null) {
            val g = call { createGoal(title, kind, points, tagId) } ?: return false
            today.update { t -> t?.copy(goals = listOf(g) + t.goals) }
        } else {
            applyResult(call { updateGoal(id, title, kind, points, tagId) } ?: return false)
        }
        // The server shows a hidden flag again once a goal is given it.
        if (tagId != null) setTags { list -> list.map { if (it.id == tagId) it.copy(hidden = false) else it } }
        persistToday()
        return true
    }

    // ---- flags ----

    private fun setTags(f: (List<Tag>) -> List<Tag>) {
        today.update { t -> t?.copy(tags = f(t.tags)) }
        persistToday()
    }

    private fun putTag(tag: Tag) = setTags { list ->
        if (list.any { it.id == tag.id }) list.map { if (it.id == tag.id) tag else it } else list + tag
    }

    /** Creates a flag (or finds the one with this name). Null on failure. */
    suspend fun createTag(name: String): Tag? {
        val clean = cleanTagName(name).ifEmpty { return null }
        val t = call { createTag(clean) } ?: return null
        putTag(t)
        return t
    }

    /** Hides or shows a flag's goals, updating locally at once. */
    fun setTagHidden(tag: Tag, hidden: Boolean) {
        setTags { list -> list.map { if (it.id == tag.id) it.copy(hidden = hidden) else it } }
        scope.launch {
            val t = call { updateTag(tag.id, hidden = hidden) }
            if (t != null) putTag(t) else setTags { list -> list.map { if (it.id == tag.id) it.copy(hidden = !hidden) else it } }
        }
    }

    /** Renames and/or recolors a flag, updating locally at once. */
    fun updateTag(tag: Tag, name: String? = null, color: String? = null) {
        val clean = name?.let(::cleanTagName)?.ifEmpty { null }
        if (clean == null && color == null) return
        putTag(tag.copy(name = clean ?: tag.name, color = color ?: tag.color))
        scope.launch {
            val t = call { updateTag(tag.id, clean, color) }
            if (t != null) putTag(t) else refreshToday(quiet = true)
        }
    }

    /** Deletes a flag; its goals stay, unflagged. */
    suspend fun deleteTag(id: Long): Boolean {
        call { deleteTag(id) } ?: return false
        today.update { t ->
            t?.copy(
                tags = t.tags.filterNot { it.id == id },
                goals = t.goals.map { if (it.tagId == id) it.copy(tagId = null) else it },
            )
        }
        persistToday()
        return true
    }

    suspend fun deleteGoal(id: Long): Boolean {
        val r = call { deleteGoal(id) } ?: return false
        today.update { t -> t?.copy(points = r.points, goals = t.goals.filterNot { it.id == id }) }
        persistToday()
        return true
    }

    /** Hides or shows completed recurring (daily/weekly) goals, updating locally at once. */
    fun setHideDoneRecurring(hide: Boolean) {
        val prev = today.value?.hideDoneRecurring ?: user.value?.hideDoneRecurring ?: false
        today.update { it?.copy(hideDoneRecurring = hide) }
        persistToday()
        user.value?.let { setUser(it.copy(hideDoneRecurring = hide)) }
        scope.launch {
            val u = call { updateMe(hideDoneRecurring = hide) }
            if (u != null) {
                setUser(u)
                today.update { it?.copy(hideDoneRecurring = u.hideDoneRecurring) }
                persistToday()
            } else {
                today.update { it?.copy(hideDoneRecurring = prev) }
                persistToday()
                user.value?.let { setUser(it.copy(hideDoneRecurring = prev)) }
            }
        }
    }

    // ---- sticky notes ----

    /** Creates or updates; an emptied existing note is deleted. False on failure. */
    suspend fun saveNote(id: Long?, title: String, body: String, color: String, pinned: Boolean, images: List<NoteImage>): Boolean {
        val empty = title.isBlank() && body.isBlank() && images.isEmpty()
        val ids = images.map { it.id }
        if (id == null) {
            if (empty) return true
            val n = call { createNote(title, body, color, pinned, ids) } ?: return false
            setNotes { listOf(n) + it }
            return true
        }
        // Box: a null note (deleted because emptied) is a success.
        val n = (call { Box(updateNote(id, title, body, color, pinned, ids)) } ?: return false).value
        setNotes { list -> if (n == null) list.filterNot { it.id == id } else list.map { if (it.id == id) n else it } }
        return true
    }

    suspend fun deleteNote(id: Long): Boolean {
        call { deleteNote(id) } ?: return false
        setNotes { list -> list.filterNot { it.id == id } }
        return true
    }

    private fun setNotes(f: (List<Note>) -> List<Note>) {
        today.update { t ->
            // Same order as the server: pinned first, then most recently edited.
            t?.copy(notes = f(t.notes).sortedWith(compareByDescending<Note> { it.pinned }.thenByDescending { it.updatedAt }.thenByDescending { it.id }))
        }
        persistToday()
    }

    // ---- images ----

    /** Uploads a picked photo. Null on failure (a message says why). */
    suspend fun uploadImage(uri: Uri): NoteImage? {
        val data = try {
            readPickedImage(context.contentResolver, uri)
        } catch (e: Exception) {
            if (e is kotlinx.coroutines.CancellationException) throw e
            null
        }
        if (data == null) {
            messages.tryEmit("Could not open the image.")
            return null
        }
        return call { uploadImage(data) }
    }

    /** Where the open editor of a note takes finished uploads. */
    val imageSinks = mutableMapOf<Long, (NoteImage) -> Unit>()

    /** Uploads photos into a note, at the end of it if it was closed meanwhile. */
    fun addDocImages(id: Long, uris: List<Uri>, onDone: () -> Unit) {
        scope.launch {
            try {
                for (uri in uris) {
                    val img = uploadImage(uri) ?: continue
                    imageSinks[id]?.invoke(img) ?: appendImage(id, img)
                }
            } finally {
                onDone()
            }
        }
    }

    private suspend fun appendImage(id: Long, img: NoteImage) = docLock(id).withLock {
        val name = "doc-$id.json"
        val draft = drafts.read(name, Draft.serializer())
        if (draft != null) {
            // Still unsent: the image goes along with it.
            drafts.write(name, Draft.serializer(), draft.copy(blocks = draft.blocks + img.block()))
            return@withLock
        }
        val d = call { doc(id) } ?: return@withLock
        call { saveDoc(id, d.title, d.blocks + img.block(), d.version) }?.let { storeDoc(it) }
        Unit
    }

    // ---- docs & folders ----

    suspend fun cachedDoc(id: Long): Doc? = cache.read("doc-$id.json", Doc.serializer())

    suspend fun storeDoc(d: Doc) {
        cache.write("doc-${d.id}.json", Doc.serializer(), d)
        tree.update { t ->
            t?.copy(docs = (listOf(d.summary()) + t.docs.filterNot { it.id == d.id }).sortedByDescending { it.updatedAt })
        }
        persistTree()
    }

    suspend fun createDoc(folderId: Long?, title: String = "", blocks: List<Block> = emptyList()): Doc? {
        val d = call { createDoc(folderId, title, blocks) } ?: return null
        storeDoc(d)
        return d
    }

    /** Drops every local trace of a note (cache, draft, tree entry). */
    suspend fun forgetDoc(id: Long) = docLock(id).withLock { forgetDocLocked(id) }

    private suspend fun forgetDocLocked(id: Long) {
        cache.delete("doc-$id.json")
        drafts.delete("doc-$id.json")
        tree.update { t -> t?.copy(docs = t.docs.filterNot { it.id == id }) }
        persistTree()
    }

    suspend fun deleteDoc(id: Long): Boolean {
        call { deleteDoc(id) } ?: return false
        forgetDoc(id)
        return true
    }

    suspend fun moveDoc(id: Long, folderId: Long?): Boolean {
        call { moveDoc(id, folderId) } ?: return false
        tree.update { t -> t?.copy(docs = t.docs.map { if (it.id == id) it.copy(folderId = folderId) else it }) }
        persistTree()
        return true
    }

    suspend fun createFolder(name: String, parentId: Long?): Boolean {
        val f = call { createFolder(name, parentId) } ?: return false
        tree.update { t -> t?.copy(folders = t.folders + f) }
        persistTree()
        return true
    }

    suspend fun renameFolder(id: Long, name: String): Boolean {
        val f = call { renameFolder(id, name) } ?: return false
        tree.update { t -> t?.copy(folders = t.folders.map { if (it.id == id) f else it }) }
        persistTree()
        return true
    }

    suspend fun moveFolder(id: Long, parentId: Long?): Boolean {
        call { moveFolder(id, parentId) } ?: return false
        refreshDocs(quiet = true)
        return true
    }

    suspend fun deleteFolder(id: Long): Boolean {
        call { deleteFolder(id) } ?: return false
        refreshDocs(quiet = true) // contents move up a level on the server
        return true
    }

    companion object {
        const val LOCK_AFTER_MS = 30_000L
        fun deviceTimezone(): String = TimeZone.getDefault().id
        val blockList = ListSerializer(Block.serializer())
    }
}
