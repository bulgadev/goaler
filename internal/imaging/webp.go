package imaging

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"

	"golang.org/x/image/webp"
)

// webpConfig is webp.DecodeConfig that also looks at the frame inside. An
// extended (VP8X) file states its size twice, for the canvas and for the
// frame. The decoder reports the first but allocates the second, so a file
// where they differ could claim to be tiny and decode to gigabytes.
func webpConfig(b []byte) (image.Config, error) {
	cfg, err := webp.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return cfg, err
	}
	for pos := 12; pos+8 <= len(b); {
		size := int(binary.LittleEndian.Uint32(b[pos+4:]))
		data := b[pos+8:]
		var w, h int
		switch string(b[pos : pos+4]) {
		case "VP8 ":
			if len(data) < 10 {
				return cfg, errors.New("webp: short frame")
			}
			w = int(binary.LittleEndian.Uint16(data[6:])) & 0x3FFF
			h = int(binary.LittleEndian.Uint16(data[8:])) & 0x3FFF
		case "VP8L":
			if len(data) < 5 {
				return cfg, errors.New("webp: short frame")
			}
			bits := binary.LittleEndian.Uint32(data[1:])
			w, h = int(bits&0x3FFF)+1, int(bits>>14&0x3FFF)+1
		default:
			pos += 8 + size + size&1
			continue
		}
		if w != cfg.Width || h != cfg.Height {
			return cfg, errors.New("webp: frame and canvas sizes differ")
		}
		return cfg, nil
	}
	return cfg, errors.New("webp: no frame")
}
