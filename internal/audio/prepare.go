// Package audio prepares a bounded, private mono 16 kHz PCM derivative using FFmpeg.
package audio

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"
	"scriberr/internal/inference"
)

type Preparer struct {
	Root         string
	FFmpeg       string
	MaxBytes     int64
	ReserveBytes uint64
	Timeout      time.Duration
}
type cappedWriter struct {
	w         io.Writer
	remaining int64
}

func (w *cappedWriter) Write(b []byte) (int, error) {
	if int64(len(b)) > w.remaining {
		return 0, &inference.Failure{Code: "prepared_audio_too_large"}
	}
	n, err := w.w.Write(b)
	w.remaining -= int64(n)
	return n, err
}
func (p *Preparer) Recover() error {
	if err := os.MkdirAll(p.Root, 0700); err != nil {
		return err
	}
	entries, err := os.ReadDir(p.Root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		u, e := uuid.Parse(entry.Name())
		if e == nil && u.String() == entry.Name() {
			if err = os.RemoveAll(filepath.Join(p.Root, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
func (p *Preparer) Prepare(ctx context.Context, id string, input *os.File) (*os.File, func(), error) {
	u, err := uuid.Parse(id)
	if err != nil || u.String() != id {
		return nil, nil, inference.ErrInvalid
	}
	var st unix.Statfs_t
	if err = unix.Statfs(p.Root, &st); err != nil {
		return nil, nil, err
	}
	if st.Bavail*uint64(st.Bsize) < uint64(p.MaxBytes)+p.ReserveBytes {
		return nil, nil, &inference.Failure{Code: "insufficient_storage"}
	}
	dir := filepath.Join(p.Root, id)
	if err = os.Mkdir(dir, 0700); err != nil {
		return nil, nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	path := filepath.Join(dir, "input.wav")
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	fail := func(e error) (*os.File, func(), error) { out.Close(); cleanup(); return nil, nil, e }
	task, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	// An inherited file descriptor supports seekable MP4 input without trusting any client path.
	cmd := exec.CommandContext(task, p.FFmpeg, "-nostdin", "-hide_banner", "-loglevel", "error", "-protocol_whitelist", "file,pipe", "-format_whitelist", "wav,mp3,flac,ogg,mov,matroska,webm", "-i", "/dev/fd/3", "-map", "0:a:0", "-vn", "-map_metadata", "-1", "-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", "-fflags", "+bitexact", "-flags:a", "+bitexact", "-f", "wav", "pipe:1")
	cmd.ExtraFiles = []*os.File{input}
	cmd.Stdout = &cappedWriter{out, p.MaxBytes}
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 2 * time.Second
	if err = cmd.Run(); err != nil {
		if task.Err() != nil {
			return fail(&inference.Failure{Code: "audio_preparation_cancelled"})
		}
		var limit *inference.Failure
		if errors.As(err, &limit) {
			return fail(limit)
		}
		return fail(&inference.Failure{Code: "invalid_or_oversized_audio"})
	}
	info, err := out.Stat()
	if err != nil {
		return fail(err)
	}
	if info.Size() <= 44 {
		return fail(&inference.Failure{Code: "empty_audio"})
	}
	// FFmpeg emits unknown RIFF/data sizes on stdout; finalize the seekable local WAV.
	var head [12]byte
	if _, err = out.ReadAt(head[:], 0); err != nil {
		return fail(err)
	}
	if string(head[:4]) != "RIFF" || string(head[8:]) != "WAVE" {
		return fail(&inference.Failure{Code: "invalid_prepared_audio"})
	}
	var chunk [8]byte
	found := false
	for offset := int64(12); offset+8 <= info.Size(); {
		if _, err = out.ReadAt(chunk[:], offset); err != nil {
			return fail(err)
		}
		if string(chunk[:4]) == "data" {
			binary.LittleEndian.PutUint32(chunk[4:], uint32(info.Size()-offset-8))
			if _, err = out.WriteAt(chunk[4:], offset+4); err != nil {
				return fail(err)
			}
			found = true
			break
		}
		length := int64(binary.LittleEndian.Uint32(chunk[4:]))
		offset += 8 + length + (length % 2)
	}
	if !found {
		return fail(&inference.Failure{Code: "invalid_prepared_audio"})
	}
	var size [4]byte
	binary.LittleEndian.PutUint32(size[:], uint32(info.Size()-8))
	if _, err = out.WriteAt(size[:], 4); err != nil {
		return fail(err)
	}
	if _, err = out.Seek(0, 0); err != nil {
		return fail(err)
	}
	return out, func() { out.Close(); cleanup() }, nil
}
