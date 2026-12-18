package com.bulgaaw.goaler.data

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable

// Wire types for the server's /api/v1 (see internal/web/api.go).

@Serializable
data class User(
    val username: String,
    val email: String = "",
    val timezone: String = "UTC",
    val passcode: Boolean = false,
    /** The account's recovery key was issued but never confirmed saved. */
    @SerialName("recovery_key_pending") val recoveryKeyPending: Boolean = false,
    @SerialName("once_clear") val onceClear: String = "next_day",
    @SerialName("hide_done_recurring") val hideDoneRecurring: Boolean = false,
)

val onceClearOptions = listOf(
    "next_day" to "Next day",
    "3d" to "After 3 days",
    "7d" to "After 7 days",
    "30d" to "After 30 days",
    "never" to "Never",
)

fun onceClearLabel(value: String): String =
    onceClearOptions.firstOrNull { it.first == value }?.second ?: "Next day"

/**
 * A new session. [recoveryKey] is set only when the server just issued one
 * (sign-up, first sign-in of a pre-encryption account): show it once, never
 * store it, and acknowledge it with [recoveryKeyId].
 */
@Serializable
data class Session(
    val token: String,
    val user: User,
    @SerialName("recovery_key") val recoveryKey: String? = null,
    @SerialName("recovery_key_id") val recoveryKeyId: String? = null,
)

/** A recovery key waiting for the user to confirm they saved it. Memory only. */
data class IssuedRecoveryKey(val key: String, val id: String?)

/** The key to show for this session, if the server issued one. */
fun Session.issuedRecoveryKey(): IssuedRecoveryKey? =
    recoveryKey?.trim()?.takeIf { it.isNotEmpty() }?.let { IssuedRecoveryKey(it, recoveryKeyId?.ifBlank { null }) }

@Serializable
data class ServerInfo(val signup: Boolean = false)

@Serializable
data class Points(val total: Int = 0, val today: Int = 0)

@Serializable
data class Goal(
    val id: Long,
    val title: String,
    val kind: String,
    val points: Int,
    val done: Boolean = false,
    val count: Int = 0,
    // Unix seconds when done/count reset; 0 = never.
    @SerialName("period_end") val periodEnd: Long = 0,
    // Unix seconds when a completed once goal drops off the list; 0 = never.
    @SerialName("expires_at") val expiresAt: Long = 0,
)

@Serializable
data class Note(
    val id: Long,
    val title: String = "",
    val body: String = "",
    val color: String = "default",
    val pinned: Boolean = false,
    @SerialName("updated_at") val updatedAt: Long = 0,
)

@Serializable
data class Today(
    val points: Points = Points(),
    @SerialName("day_end") val dayEnd: Long = 0,
    @SerialName("hide_done_recurring") val hideDoneRecurring: Boolean = false,
    val goals: List<Goal> = emptyList(),
    val notes: List<Note> = emptyList(),
)

@Serializable
data class GoalResult(val goal: Goal, val points: Points)

@Serializable
data class PointsOnly(val points: Points)

@Serializable
data class Folder(
    val id: Long,
    val name: String,
    @SerialName("parent_id") val parentId: Long? = null,
)

@Serializable
data class DocSummary(
    val id: Long,
    @SerialName("folder_id") val folderId: Long? = null,
    val title: String = "",
    val snippet: String = "",
    val version: Long = 0,
    @SerialName("updated_at") val updatedAt: Long = 0,
)

@Serializable
data class DocTree(
    val folders: List<Folder> = emptyList(),
    val docs: List<DocSummary> = emptyList(),
)

@Serializable
data class Doc(
    val id: Long,
    @SerialName("folder_id") val folderId: Long? = null,
    val title: String = "",
    val snippet: String = "",
    val version: Long = 0,
    @SerialName("updated_at") val updatedAt: Long = 0,
    val blocks: List<Block> = emptyList(),
) {
    fun summary() = DocSummary(id, folderId, title, snippet, version, updatedAt)
}

// A note body is a list of blocks; offsets in spans are UTF-16 code units,
// the same unit Kotlin strings index by.
@Serializable
data class Block(
    val type: String = "p",
    val text: String = "",
    val indent: Int = 0,
    val spans: List<Span> = emptyList(),
)

@Serializable
data class Span(
    val start: Int,
    val end: Int,
    val b: Boolean = false,
    val i: Boolean = false,
    val u: Boolean = false,
    val s: Boolean = false,
    val code: Boolean = false,
    val mark: Boolean = false,
    val href: String = "",
    val size: Int = 0,
    val spoiler: Boolean = false,
)

@Serializable
data class ApiErrorBody(val error: String = "", val message: String = "")

@Serializable
data class ConflictBody(val error: String = "", val message: String = "", val doc: Doc? = null)

/** Drops done/count (and today's points) whose period ended, and removes expired done once goals. */
fun Today.fresh(nowSec: Long): Today {
    val stale = goals.any { it.periodEnd in 1..nowSec || it.expiresAt in 1..nowSec } || dayEnd in 1..nowSec
    if (!stale) return this
    return copy(
        points = if (dayEnd in 1..nowSec) points.copy(today = 0) else points,
        goals = goals
            .filterNot { it.expiresAt in 1..nowSec }
            .map { if (it.periodEnd in 1..nowSec) it.copy(done = false, count = 0) else it },
    )
}

/** Next instant (unix seconds) when fresh() would change something, or null. */
fun Today.nextReset(nowSec: Long): Long? =
    (goals.flatMap { listOf(it.periodEnd, it.expiresAt) } + dayEnd).filter { it > nowSec }.minOrNull()
