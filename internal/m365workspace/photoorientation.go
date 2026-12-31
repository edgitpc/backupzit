package m365workspace

import (
	"encoding/binary"
	"io"
	"os"
)

// Read only the bounded JPEG metadata prefix; no maker-note or embedded image
// parsing. Orientations outside the standard 1..8 set are ignored.
func jpegOrientation(path string) int {
	f, e := os.Open(path)
	if e != nil {
		return 1
	}
	defer f.Close()
	raw, e := io.ReadAll(io.LimitReader(f, 256<<10))
	if e != nil || len(raw) < 4 || raw[0] != 0xff || raw[1] != 0xd8 {
		return 1
	}
	for at := 2; at+4 <= len(raw); {
		if raw[at] != 0xff {
			return 1
		}
		marker := raw[at+1]
		at += 2
		if marker == 0xda || marker == 0xd9 {
			return 1
		}
		if marker == 0xff {
			at--
			continue
		}
		n := int(binary.BigEndian.Uint16(raw[at : at+2]))
		if n < 2 || at+n > len(raw) {
			return 1
		}
		if marker == 0xe1 && n >= 16 && string(raw[at+2:at+8]) == "Exif\x00\x00" {
			tiff := raw[at+8 : at+n]
			var order binary.ByteOrder
			if string(tiff[:2]) == "II" {
				order = binary.LittleEndian
			} else if string(tiff[:2]) == "MM" {
				order = binary.BigEndian
			} else {
				return 1
			}
			if len(tiff) < 8 || order.Uint16(tiff[2:4]) != 42 {
				return 1
			}
			offset := uint64(order.Uint32(tiff[4:8]))
			if offset+2 > uint64(len(tiff)) {
				return 1
			}
			count := int(order.Uint16(tiff[offset : offset+2]))
			if count > 256 {
				return 1
			}
			for i := 0; i < count; i++ {
				pos := offset + 2 + uint64(i)*12
				if pos+12 > uint64(len(tiff)) {
					return 1
				}
				entry := tiff[pos : pos+12]
				if order.Uint16(entry[:2]) == 0x112 && order.Uint16(entry[2:4]) == 3 && order.Uint32(entry[4:8]) == 1 {
					orientation := int(order.Uint16(entry[8:10]))
					if orientation >= 1 && orientation <= 8 {
						return orientation
					}
					return 1
				}
			}
		}
		at += n
	}
	return 1
}
func orientedSource(x, y, width, height, orientation int) (int, int) {
	switch orientation {
	case 2:
		return width - 1 - x, y
	case 3:
		return width - 1 - x, height - 1 - y
	case 4:
		return x, height - 1 - y
	case 5:
		return y, x
	case 6:
		return y, height - 1 - x
	case 7:
		return width - 1 - y, height - 1 - x
	case 8:
		return width - 1 - y, x
	}
	return x, y
}
