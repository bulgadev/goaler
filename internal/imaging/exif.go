package imaging

import (
	"bytes"
	"encoding/binary"
	"image"
)

// orientation returns the EXIF orientation (1 to 8) of a JPEG or WebP file,
// 1 when there is none or it can't be read.
func orientation(mime string, raw []byte) int {
	switch mime {
	case "image/jpeg":
		return tiffOrientation(jpegEXIF(raw))
	case "image/webp":
		return tiffOrientation(webpEXIF(raw))
	}
	return 1
}

var exifHeader = []byte("Exif\x00\x00")

func jpegEXIF(b []byte) []byte {
	for pos := 2; pos+4 <= len(b) && b[pos] == 0xFF; {
		marker := b[pos+1]
		if marker == 0xFF { // fill byte
			pos++
			continue
		}
		if marker == 0xDA || marker == 0xD9 { // pixels start, or end of file
			return nil
		}
		end := pos + 2 + int(binary.BigEndian.Uint16(b[pos+2:]))
		if end < pos+4 || end > len(b) {
			return nil
		}
		if marker == 0xE1 {
			if tiff, ok := bytes.CutPrefix(b[pos+4:end], exifHeader); ok {
				return tiff
			}
		}
		pos = end
	}
	return nil
}

func webpEXIF(b []byte) []byte {
	for pos := 12; pos+8 <= len(b); {
		size := int(binary.LittleEndian.Uint32(b[pos+4:]))
		end := pos + 8 + size
		if end > len(b) {
			return nil
		}
		if string(b[pos:pos+4]) == "EXIF" {
			return bytes.TrimPrefix(b[pos+8:end], exifHeader)
		}
		pos = end + size&1
	}
	return nil
}

func tiffOrientation(b []byte) int {
	if len(b) < 8 {
		return 1
	}
	var bo binary.ByteOrder
	switch string(b[:4]) {
	case "II*\x00":
		bo = binary.LittleEndian
	case "MM\x00*":
		bo = binary.BigEndian
	default:
		return 1
	}
	ifd := int64(bo.Uint32(b[4:]))
	if ifd+2 > int64(len(b)) {
		return 1
	}
	entries := b[ifd+2:]
	for range bo.Uint16(b[ifd:]) {
		if len(entries) < 12 {
			return 1
		}
		if bo.Uint16(entries) == 0x0112 && bo.Uint16(entries[2:]) == 3 { // Orientation, SHORT
			if o := int(bo.Uint16(entries[8:])); o >= 1 && o <= 8 {
				return o
			}
			return 1
		}
		entries = entries[12:]
	}
	return 1
}

// orient returns img turned and mirrored as EXIF orientation o asks for.
func orient(img *image.RGBA, o int) *image.RGBA {
	if o <= 1 || o > 8 {
		return img
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	dw, dh := w, h
	if o >= 5 {
		dw, dh = h, w
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := range dh {
		for x := range dw {
			var sx, sy int
			switch o {
			case 2: // mirrored
				sx, sy = w-1-x, y
			case 3: // upside down
				sx, sy = w-1-x, h-1-y
			case 4: // mirrored, upside down
				sx, sy = x, h-1-y
			case 5: // mirrored, on its side
				sx, sy = y, x
			case 6: // needs a quarter turn clockwise
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			case 8: // needs a quarter turn counterclockwise
				sx, sy = w-1-y, x
			}
			copy(dst.Pix[dst.PixOffset(x, y):][:4], img.Pix[img.PixOffset(sx, sy):][:4])
		}
	}
	return dst
}
