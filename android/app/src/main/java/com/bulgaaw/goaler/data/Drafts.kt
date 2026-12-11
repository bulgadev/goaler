package com.bulgaaw.goaler.data

import kotlinx.serialization.Serializable

/** Unsent edits of a note, kept on disk until the server has them. */
@Serializable
data class Draft(val title: String, val blocks: List<Block>, val base: Long?)
