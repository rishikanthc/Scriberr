package audio_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"scriberr/internal/audio"
	"scriberr/internal/testkit"
)

func TestPreparationAndLimits(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(t.TempDir(), "source.wav")
	original := testkit.WAV()
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	p := &audio.Preparer{Root: root, FFmpeg: "ffmpeg", MaxBytes: 1 << 20, Timeout: 10 * time.Second}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	prepared, cleanup, err := p.Prepare(context.Background(), uuid.NewString(), f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(prepared)
	if err != nil {
		t.Fatal(err)
	}
	if string(b[:4]) != "RIFF" || int(binary.LittleEndian.Uint32(b[4:8])) != len(b)-8 {
		t.Fatal("invalid WAV header")
	}
	cleanup()
	got, _ := os.ReadFile(path)
	if !bytes.Equal(got, original) {
		t.Fatal("original modified")
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != 0 {
		t.Fatal("temporary files leaked")
	}
	f.Seek(0, 0)
	p.MaxBytes = 100
	if _, _, err = p.Prepare(context.Background(), uuid.NewString(), f); err == nil {
		t.Fatal("size limit ignored")
	}
	entries, _ = os.ReadDir(root)
	if len(entries) != 0 {
		t.Fatal("failed preparation leaked")
	}
	f.Seek(0, 0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err = p.Prepare(ctx, uuid.NewString(), f); err == nil {
		t.Fatal("cancellation ignored")
	}
}

func TestContainerConversion(t *testing.T) {
	for _, tc := range []struct{ extension, codec string }{{"wav", "pcm_s16le"}, {"mp3", "libmp3lame"}, {"flac", "flac"}, {"ogg", "libopus"}, {"m4a", "aac"}, {"webm", "libopus"}} {
		t.Run(tc.extension, func(t *testing.T) {
			source := filepath.Join(t.TempDir(), "source."+tc.extension)
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "0.2", "-c:a", tc.codec, source)
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("fixture: %v %s", err, b)
			}
			original, err := os.ReadFile(source)
			if err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(source)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			p := &audio.Preparer{Root: t.TempDir(), FFmpeg: "ffmpeg", MaxBytes: 1 << 20, Timeout: 10 * time.Second}
			prepared, cleanup, err := p.Prepare(ctx, uuid.NewString(), f)
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			b, err := io.ReadAll(prepared)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for offset := 12; offset+8 <= len(b); {
				n := int(binary.LittleEndian.Uint32(b[offset+4 : offset+8]))
				start := offset + 8
				if n < 0 || start+n > len(b) {
					t.Fatal("invalid chunk")
				}
				if string(b[offset:offset+4]) == "fmt " {
					if n < 16 || binary.LittleEndian.Uint16(b[start:start+2]) != 1 || binary.LittleEndian.Uint16(b[start+2:start+4]) != 1 || binary.LittleEndian.Uint32(b[start+4:start+8]) != 16000 || binary.LittleEndian.Uint16(b[start+14:start+16]) != 16 {
						t.Fatal("incorrect conversion format")
					}
					found = true
				}
				offset = start + n + n%2
			}
			if !found {
				t.Fatal("missing format")
			}
			after, _ := os.ReadFile(source)
			if !bytes.Equal(original, after) {
				t.Fatal("modified original")
			}
		})
	}
}

func TestMono16kPreparationPreservesNonSilentPCM(t *testing.T) {
	original := testkit.WAV()
	// Non-silent, non-musical deterministic samples expose gain, truncation,
	// offset or sample-format changes that silence fixtures would conceal.
	for i := 44; i < len(original); i += 2 {
		binary.LittleEndian.PutUint16(original[i:], uint16((i*7919)%65536))
	}
	path := filepath.Join(t.TempDir(), "source.wav")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	input, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	p := &audio.Preparer{Root: t.TempDir(), FFmpeg: "ffmpeg", MaxBytes: 1 << 20, Timeout: 10 * time.Second}
	prepared, cleanup, err := p.Prepare(context.Background(), uuid.NewString(), input)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	b, err := io.ReadAll(prepared)
	if err != nil {
		t.Fatal(err)
	}
	for offset := 12; offset+8 <= len(b); {
		n := int(binary.LittleEndian.Uint32(b[offset+4 : offset+8]))
		if n > len(b)-offset-8 {
			t.Fatal("invalid chunk length")
		}
		if string(b[offset:offset+4]) == "data" {
			if !bytes.Equal(original[44:], b[offset+8:offset+8+n]) {
				t.Fatal("PCM samples changed")
			}
			return
		}
		offset += 8 + n + n%2
	}
	t.Fatal("missing PCM data")
}
