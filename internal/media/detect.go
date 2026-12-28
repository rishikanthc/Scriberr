package media

import (
	"bytes"
	"encoding/binary"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

func validName(s string) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) >= 1 && utf8.RuneCountInString(s) <= 255 && !strings.ContainsAny(s, "/\\") && strings.IndexFunc(s, unicode.IsControl) < 0 && strings.TrimSpace(s) != ""
}
func detect(filename string, b []byte) (string, error) {
	ext := strings.ToLower(filepath.Ext(filename))
	typ := ""
	switch {
	case len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WAVE":
		if ext == ".wav" {
			typ = "audio/wav"
		}
	case len(b) >= 4 && string(b[:4]) == "fLaC":
		if ext == ".flac" {
			typ = "audio/flac"
		}
	case len(b) >= 5 && string(b[:4]) == "OggS" && b[4] == 0:
		if ext == ".ogg" || ext == ".oga" || ext == ".opus" {
			typ = "audio/ogg"
		}
	case len(b) >= 10 && string(b[:3]) == "ID3" && b[3] >= 2 && b[3] <= 4:
		if ext == ".mp3" {
			typ = "audio/mpeg"
		}
	case len(b) >= 4 && b[0] == 0xff && b[1]&0xe0 == 0xe0 && b[1]&0x18 != 8 && b[1]&6 != 0 && b[2]&0xf0 != 0xf0 && b[2]&0xf0 != 0 && b[2]&12 != 12:
		if ext == ".mp3" {
			typ = "audio/mpeg"
		}
	case len(b) >= 16 && string(b[4:8]) == "ftyp" && binary.BigEndian.Uint32(b[:4]) >= 16:
		// Require a recognized ISO media brand, rather than accepting all ftyp containers (e.g. HEIC).
		brands := []string{"M4A ", "M4B ", "isom", "iso2", "mp41", "mp42", "avc1", "dash"}
		known := false
		end := min(int(binary.BigEndian.Uint32(b[:4])), len(b))
		for i := 8; i+4 <= end; i += 4 {
			if i == 12 {
				continue
			}
			for _, brand := range brands {
				if string(b[i:i+4]) == brand {
					known = true
				}
			}
		}
		if known {
			if ext == ".m4a" || ext == ".m4b" {
				typ = "audio/mp4"
			} else if ext == ".mp4" {
				typ = "video/mp4"
			}
		}
	case len(b) >= 8 && bytes.Equal(b[:4], []byte{0x1a, 0x45, 0xdf, 0xa3}) && bytes.Contains(b, []byte{0x42, 0x82, 0x84, 'w', 'e', 'b', 'm'}):
		if ext == ".webm" {
			typ = "video/webm"
		}
	}
	if typ == "" {
		return "", ErrUnsupported
	}
	return typ, nil
}
