package com.bulgaaw.goaler.ui

import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.gestures.rememberTransformableState
import androidx.compose.foundation.gestures.transformable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.Saver
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import com.bulgaaw.goaler.data.AppState
import com.bulgaaw.goaler.data.Block
import com.bulgaaw.goaler.data.NoteImage
import com.bulgaaw.goaler.data.isOffline
import com.bulgaaw.goaler.data.json
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.delay
import kotlinx.serialization.builtins.ListSerializer

private val scrim = Color(0xFF202124)

/** Keeps a note's attached images through process death. */
val NoteImagesSaver = Saver<List<NoteImage>, String>(
    save = { json.encodeToString(ListSerializer(NoteImage.serializer()), it) },
    restore = { json.decodeFromString(ListSerializer(NoteImage.serializer()), it) },
)

/** An image of a note, gray until it loads. */
@Composable
fun NetImage(state: AppState, id: String, thumb: Boolean, modifier: Modifier = Modifier, scale: ContentScale = ContentScale.Crop, alt: String? = null) {
    val bmp by produceState(state.images.cached(id, thumb), id, thumb) {
        while (value == null) {
            try {
                value = state.images.load(id, thumb)
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                if (state.sessionRejected(e) || !e.isOffline()) return@produceState
                delay(15_000)
            }
        }
    }
    val b = bmp
    if (b == null) Box(modifier.background(C.hover))
    else Image(remember(b) { b.asImageBitmap() }, contentDescription = alt, contentScale = scale, modifier = modifier)
}

private const val MAX_CARD_IMAGES = 4

/** The strip on top of a sticky note's card, laid out like the web's. */
@Composable
fun CardImages(state: AppState, images: List<NoteImage>) {
    val gap = Arrangement.spacedBy(2.dp)

    @Composable
    fun Cell(i: Int, modifier: Modifier) = Box(modifier) {
        NetImage(state, images[i].id, thumb = true, Modifier.fillMaxSize())
        val more = images.size - MAX_CARD_IMAGES
        if (i == MAX_CARD_IMAGES - 1 && more > 0) {
            Box(Modifier.fillMaxSize().background(scrim.copy(alpha = .5f)), contentAlignment = Alignment.Center) {
                Text("+$more", color = Color.White, fontSize = 20.sp, fontWeight = FontWeight.Medium)
            }
        }
    }

    @Composable
    fun Pair(i: Int, ratio: Float) = Row(horizontalArrangement = gap) {
        Cell(i, Modifier.weight(1f).aspectRatio(ratio))
        Cell(i + 1, Modifier.weight(1f).aspectRatio(ratio))
    }

    Column(verticalArrangement = gap) {
        when (images.size) {
            1 -> Cell(0, Modifier.fillMaxWidth().aspectRatio(ratio(images[0].width, images[0].height).coerceIn(.6f, 6f)))
            2 -> Pair(0, .8f)
            3 -> {
                Cell(0, Modifier.fillMaxWidth().aspectRatio(1.6f))
                Pair(1, 1f)
            }
            else -> {
                Pair(0, 1f)
                Pair(2, 1f)
            }
        }
    }
}

private fun ratio(w: Int, h: Int) = if (w > 0 && h > 0) w.toFloat() / h else 1.5f

@Composable
private fun RemoveBtn(onClick: () -> Unit, modifier: Modifier) {
    Box(
        modifier.size(44.dp).clip(CircleShape).clickable(role = Role.Button, onClickLabel = "Remove image", onClick = onClick),
        contentAlignment = Alignment.Center,
    ) {
        Box(Modifier.size(28.dp).background(scrim.copy(alpha = .65f), CircleShape), contentAlignment = Alignment.Center) {
            androidx.compose.material3.Icon(Ic.close, contentDescription = "Remove image", tint = Color.White, modifier = Modifier.size(16.dp))
        }
    }
}

/** The images attached to the open sticky note, then one tile per upload. */
@OptIn(ExperimentalLayoutApi::class)
@Composable
fun NoteImages(state: AppState, images: List<NoteImage>, uploading: Int, open: (NoteImage) -> Unit, remove: (NoteImage) -> Unit) {
    if (images.isEmpty() && uploading == 0) return
    val tile = Modifier.height(140.dp).clip(RoundedCornerShape(8.dp))
    FlowRow(
        Modifier.padding(vertical = 8.dp),
        horizontalArrangement = Arrangement.spacedBy(8.dp),
        verticalArrangement = Arrangement.spacedBy(8.dp),
    ) {
        images.forEach { img ->
            Box(tile.width((140 * ratio(img.width, img.height)).coerceIn(84f, 320f).dp)) {
                NetImage(state, img.id, thumb = true, Modifier.fillMaxSize().clickable(onClickLabel = "Open image") { open(img) })
                RemoveBtn({ remove(img) }, Modifier.align(Alignment.TopEnd))
            }
        }
        repeat(uploading) {
            Box(tile.width(140.dp).background(C.hover), contentAlignment = Alignment.Center) {
                CircularProgressIndicator(Modifier.size(24.dp), color = C.faint, strokeWidth = 2.dp)
            }
        }
    }
}

/** An image block of a long note. A tap selects it, another opens it. */
@Composable
fun DocImage(state: AppState, image: Block, selected: Boolean, onClick: () -> Unit, onRemove: () -> Unit) {
    val shape = RoundedCornerShape(4.dp)
    val width = if (image.width > 0) image.width.dp else 2048.dp
    Box(
        Modifier
            .padding(vertical = 8.dp)
            .widthIn(max = width)
            .fillMaxWidth()
            .aspectRatio(ratio(image.width, image.height))
            .clip(shape)
            .then(if (selected) Modifier.border(2.dp, C.accent, shape) else Modifier)
            .clickable(onClickLabel = if (selected) "Open image" else "Select image", onClick = onClick)
            .padding(if (selected) 2.dp else 0.dp),
    ) {
        NetImage(state, image.imageId, thumb = false, Modifier.fillMaxSize(), alt = image.alt.ifEmpty { "Image" })
        if (selected) RemoveBtn(onRemove, Modifier.align(Alignment.TopEnd))
    }
}

/** An image over the whole screen: pinch to zoom, tap to close. */
@Composable
fun ImageViewer(state: AppState, id: String, close: () -> Unit) {
    Dialog(close, DialogProperties(usePlatformDefaultWidth = false, decorFitsSystemWindows = false)) {
        var zoom by remember { mutableFloatStateOf(1f) }
        var pan by remember { mutableStateOf(Offset.Zero) }
        val gesture = rememberTransformableState { z, p, _ ->
            zoom = (zoom * z).coerceIn(1f, 6f)
            pan = if (zoom == 1f) Offset.Zero else pan + p
        }
        Box(
            Modifier
                .fillMaxSize()
                .background(scrim)
                .pointerInput(Unit) {
                    detectTapGestures(
                        onDoubleTap = { if (zoom > 1f) { zoom = 1f; pan = Offset.Zero } else zoom = 2.5f },
                        onTap = { close() },
                    )
                }
                .transformable(gesture),
            contentAlignment = Alignment.Center,
        ) {
            NetImage(
                state, id, thumb = false,
                Modifier.fillMaxSize().graphicsLayer {
                    // Pan at most to the image's edge.
                    val mx = size.width * (zoom - 1) / 2
                    val my = size.height * (zoom - 1) / 2
                    scaleX = zoom
                    scaleY = zoom
                    translationX = pan.x.coerceIn(-mx, mx)
                    translationY = pan.y.coerceIn(-my, my)
                },
                scale = ContentScale.Fit,
            )
        }
    }
}
