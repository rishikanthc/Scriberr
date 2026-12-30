package audio_test

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"scriberr/internal/audio"
	"scriberr/internal/testkit"
)

func TestPreparedDuration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func([]byte) []byte
		want   int64
	}{
		{"one_second", func(b []byte) []byte { return b }, 1000},
		{"partial_millisecond", func(b []byte) []byte {
			b = append(b, 0, 0)
			binary.LittleEndian.PutUint32(b[4:8], uint32(len(b)-8))
			binary.LittleEndian.PutUint32(b[40:44], uint32(len(b)-44))
			return b
		}, 1001},
		{"truncated", func(b []byte) []byte { return b[:len(b)-1] }, 0},
		{"wrong_rate", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[24:28], 48000); return b }, 0},
		{"oversized_data", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[40:44], 0xffffffff); return b }, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "input.wav")
			if err := os.WriteFile(path, tc.change(testkit.WAV()), 0600); err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			f.Seek(7, 0)
			got, err := audio.DurationMS(f)
			if tc.want == 0 {
				if err == nil {
					t.Fatal("accepted invalid derivative")
				}
			} else if err != nil || got != tc.want {
				t.Fatal(got, err)
			}
			pos, _ := f.Seek(0, 1)
			if pos != 7 {
				t.Fatal("changed file offset", pos)
			}
		})
	}
}
