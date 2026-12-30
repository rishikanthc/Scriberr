package audio

import (
	"encoding/binary"
	"os"

	"scriberr/internal/inference"
)

// DurationMS reads a finalized mono 16 kHz PCM16 derivative without changing
// its file offset. It deliberately rejects other formats: this is not a media probe.
func DurationMS(f *os.File) (int64, error) {
	invalid := &inference.Failure{Code: "invalid_prepared_audio"}
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	var header [12]byte
	if _, err = f.ReadAt(header[:], 0); err != nil {
		return 0, invalid
	}
	if string(header[:4]) != "RIFF" || string(header[8:]) != "WAVE" || int64(binary.LittleEndian.Uint32(header[4:8]))+8 != info.Size() {
		return 0, invalid
	}
	formatOK := false
	for offset := int64(12); offset+8 <= info.Size(); {
		var chunk [8]byte
		if _, err = f.ReadAt(chunk[:], offset); err != nil {
			return 0, invalid
		}
		size := int64(binary.LittleEndian.Uint32(chunk[4:]))
		if size > info.Size()-offset-8 {
			return 0, invalid
		}
		switch string(chunk[:4]) {
		case "fmt ":
			var format [16]byte
			if size < 16 {
				return 0, invalid
			}
			if _, err = f.ReadAt(format[:], offset+8); err != nil {
				return 0, invalid
			}
			formatOK = binary.LittleEndian.Uint16(format[0:2]) == 1 && binary.LittleEndian.Uint16(format[2:4]) == 1 && binary.LittleEndian.Uint32(format[4:8]) == 16000 && binary.LittleEndian.Uint32(format[8:12]) == 32000 && binary.LittleEndian.Uint16(format[12:14]) == 2 && binary.LittleEndian.Uint16(format[14:16]) == 16
		case "data":
			if !formatOK || size == 0 || size%2 != 0 {
				return 0, invalid
			}
			// Round up to include a final partial millisecond of audio.
			return (size/2 + 15) / 16, nil
		}
		offset += 8 + size + size%2
	}
	return 0, invalid
}
