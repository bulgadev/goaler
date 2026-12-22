package imaging

import (
	"bytes"
	"fmt"
	"image/gif"
)

const (
	maxFrames = 1000
	// maxFramePixels bounds the pixels of all frames together: a few KB of
	// GIF can otherwise claim gigabytes of them.
	maxFramePixels = 250_000_000
)

// cleanGIF copies the blocks of a GIF that draw something, counting its
// frames. Comments, plain text, application data (such as XMP) and anything
// after the trailer are left out; the loop count is kept. Frame sizes are
// bounded before pixels are decoded, then every frame is decoded once.
func cleanGIF(raw []byte) (out []byte, frames int, err error) {
	bad := func(what string) ([]byte, int, error) {
		return nil, 0, fmt.Errorf("%w: gif: %s", ErrUnsupported, what)
	}
	if len(raw) < 13 {
		return bad("no header")
	}
	pos := 13
	if raw[10]&0x80 != 0 {
		pos += 3 << (raw[10]&7 + 1)
	}
	if pos > len(raw) {
		return bad("short color table")
	}
	head := raw[:pos]
	var buf bytes.Buffer
	buf.Write(head)

	// subBlocks returns the end of the run of data sub-blocks at p, or -1.
	subBlocks := func(p int) int {
		for p < len(raw) {
			n := int(raw[p])
			p += 1 + n
			if n == 0 {
				return p
			}
		}
		return -1
	}

	var control []byte // graphic control extension for the next frame
	pixels := 0
	looped := false
	for {
		// Files cut off after a whole frame are common and still play.
		if pos >= len(raw) || raw[pos] == 0x3B {
			break
		}
		switch raw[pos] {
		case 0x21: // extension
			if pos+2 >= len(raw) {
				return bad("short extension")
			}
			end := subBlocks(pos + 2)
			if end < 0 {
				return bad("short extension")
			}
			ext := raw[pos:end]
			switch {
			case raw[pos+1] == 0xF9:
				if len(ext) != 8 || ext[2] != 4 {
					return bad("bad control extension")
				}
				control = ext
			case raw[pos+1] == 0xFF && !looped && len(ext) == 19 && string(ext[3:14]) == "NETSCAPE2.0" && ext[14] == 3 && ext[15] == 1:
				buf.Write(ext)
				looped = true
			}
			pos = end
		case 0x2C: // image
			start := pos
			if pos+10 > len(raw) {
				return bad("short image")
			}
			w, h := int(raw[pos+5])|int(raw[pos+6])<<8, int(raw[pos+7])|int(raw[pos+8])<<8
			if err := checkSize(w, h); err != nil {
				return nil, 0, err
			}
			frames++
			pixels += w * h
			if frames > maxFrames || pixels > maxFramePixels {
				return nil, 0, ErrAnimatedTooLarge
			}
			flags := raw[pos+9]
			pos += 10
			if flags&0x80 != 0 {
				pos += 3 << (flags&7 + 1)
			}
			if pos >= len(raw) {
				return bad("short image")
			}
			if pos = subBlocks(pos + 1); pos < 0 { // +1: LZW code size
				return bad("short image data")
			}
			frame := raw[start:pos]
			one := make([]byte, 0, len(head)+len(control)+len(frame)+1)
			one = append(append(append(append(one, head...), control...), frame...), 0x3B)
			if _, err := gif.Decode(bytes.NewReader(one)); err != nil {
				return bad(err.Error())
			}
			buf.Write(control)
			buf.Write(frame)
			control = nil
		default:
			return bad("unknown block")
		}
	}
	if frames == 0 {
		return bad("no frames")
	}
	buf.WriteByte(0x3B)
	return buf.Bytes(), frames, nil
}
