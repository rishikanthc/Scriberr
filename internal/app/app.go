// Package app wires concrete services and owns their lifetime.
package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
	"scriberr/internal/accounts"
	"scriberr/internal/audio"
	"scriberr/internal/audiocpp"
	"scriberr/internal/config"
	"scriberr/internal/db"
	"scriberr/internal/httpapi"
	"scriberr/internal/inference"
	"scriberr/internal/library"
	"scriberr/internal/media"
	"scriberr/internal/profiles"
	"scriberr/internal/transcription"
)

type Core struct {
	DB       *sql.DB
	Accounts *accounts.Service
	lock     *os.File
}

func Open(ctx context.Context, c config.Config) (*Core, error) {
	if err := os.MkdirAll(c.DataDir, 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(c.DataDir, ".scriberr.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		return nil, errors.New("data directory is already in use")
	}
	d, err := db.Open(ctx, c.DataDir)
	if err != nil {
		lock.Close()
		return nil, err
	}
	a, err := accounts.New(d)
	if err != nil {
		d.Close()
		lock.Close()
		return nil, err
	}
	return &Core{d, a, lock}, nil
}
func (c *Core) Close() { c.DB.Close(); unix.Flock(int(c.lock.Fd()), unix.LOCK_UN); c.lock.Close() }
func Bootstrap(ctx context.Context, c config.Config, password func() (string, error)) error {
	core, err := Open(ctx, c)
	if err != nil {
		return err
	}
	defer core.Close()
	secret, err := password()
	if err != nil {
		return err
	}
	u, err := core.Accounts.Bootstrap(ctx, c.Username, secret)
	if err != nil {
		return err
	}
	fmt.Printf("Created administrator %s (%s)\n", u.Username, u.ID)
	return nil
}
func Serve(parent context.Context, c config.Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	ffmpeg, err := exec.LookPath(c.FFmpeg)
	if err != nil {
		return errors.New("FFmpeg executable not found")
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	core, err := Open(ctx, c)
	if err != nil {
		return err
	}
	defer core.Close()
	files, err := media.NewFiles(filepath.Join(c.DataDir, "objects"))
	if err != nil {
		return err
	}
	defer files.Close()
	med := media.New(core.DB, files, c.MaxUploadBytes, c.DiskReserveBytes)
	if err = med.Recover(ctx); err != nil {
		return err
	}
	if err = core.Accounts.Prune(ctx); err != nil {
		return err
	}
	catalog := inference.Catalog{Models: c.Models}
	anchor := ""
	if len(c.Models) > 0 {
		anchor = c.Models[0].ID
	}
	backend, err := audiocpp.New(c.Inference, anchor)
	if err != nil {
		return err
	}
	runtime := inference.NewManager(ctx, core.DB, backend, catalog)
	p := profiles.New(core.DB, catalog)
	runs := transcription.New(core.DB, p, catalog, transcription.Config{PerUser: c.QueuePerUser, Global: c.QueueGlobal, MaxQueueAge: time.Duration(c.QueueMaxAgeSeconds) * time.Second, Timeout: time.Duration(c.Inference.TimeoutSeconds+c.PreparationTimeoutSeconds+30) * time.Second})
	prep := &audio.Preparer{Root: filepath.Join(c.DataDir, "work"), FFmpeg: ffmpeg, MaxBytes: c.MaxPreparedBytes, ReserveBytes: c.DiskReserveBytes, Timeout: time.Duration(c.PreparationTimeoutSeconds) * time.Second}
	worker := &transcription.Worker{Service: runs, Media: med, Audio: prep, Runtime: runtime}
	if err = worker.Recover(ctx); err != nil {
		return err
	}
	features := &httpapi.Features{Library: &library.Service{Media: med, Profiles: p, Runs: runs}, Profiles: p, Runs: runs, Runtime: runtime, Ready: core.DB.PingContext}
	handler, err := httpapi.New(core.Accounts, med, httpapi.Config{Origin: c.Origin, MaxUploadBytes: c.MaxUploadBytes, Development: c.Development, Features: features})
	if err != nil {
		return err
	}
	server := &http.Server{Addr: c.Listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Minute, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 * 1024, BaseContext: func(net.Listener) context.Context { return ctx }}
	listener, err := net.Listen("tcp", c.Listen)
	if err != nil {
		return err
	}
	workerDone := make(chan struct{})
	go func() { defer close(workerDone); worker.Run(ctx) }()
	housekeepingDone := make(chan struct{})
	go func() {
		defer close(housekeepingDone)
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if err := core.Accounts.Prune(ctx); err != nil {
					slog.Error("session cleanup failed")
				}
				if err := med.RetryDeletes(ctx); err != nil {
					slog.Error("media cleanup failed")
				}
				_, _ = core.DB.ExecContext(ctx, "DELETE FROM idempotency_keys WHERE expires_at<=unixepoch()")
			}
		}
	}()
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		stop, done := context.WithTimeout(context.Background(), 30*time.Second)
		defer done()
		if err := server.Shutdown(stop); err != nil {
			_ = server.Close()
		}
	}()
	slog.Info("Scriberr core listening", "address", listener.Addr(), "origin", c.Origin)
	err = server.Serve(listener)
	cancel()
	<-shutdownDone
	<-workerDone
	<-housekeepingDone
	runtime.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
