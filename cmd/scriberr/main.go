package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
	"scriberr/internal/accounts"
	"scriberr/internal/db"
	"scriberr/internal/httpapi"
	"scriberr/internal/media"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("scriberr stopped", "error", err)
		os.Exit(1)
	}
}
func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: scriberr serve|create-admin [flags]")
	}
	command := args[0]
	if command != "serve" && command != "create-admin" {
		return fmt.Errorf("unknown command %q", command)
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	data := flags.String("data-dir", "./data", "private data directory (fresh database only)")
	addr := flags.String("listen", "127.0.0.1:8080", "HTTP listen address")
	origin := flags.String("origin", "https://localhost", "exact public origin")
	development := flags.Bool("dev", false, "allow HTTP on loopback only")
	username := flags.String("username", "admin", "initial administrator username")
	stdin := flags.Bool("password-stdin", false, "read initial password from stdin")
	maxUpload := flags.Int64("max-upload-bytes", 1<<30, "maximum bytes per uploaded file")
	reserve := flags.Uint64("disk-reserve-bytes", 256<<20, "minimum free space reserved on media volume")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if *maxUpload <= 0 || *maxUpload > 1<<40 || *reserve > 1<<50 {
		return errors.New("invalid upload or disk reserve limit")
	}
	if *development {
		host, _, err := net.SplitHostPort(*addr)
		ip := net.ParseIP(host)
		if err != nil || !(host == "localhost" || (ip != nil && ip.IsLoopback())) {
			return errors.New("--dev requires a loopback listen address")
		}
	}
	if err := os.MkdirAll(*data, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(*data, ".scriberr.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return errors.New("data directory is already in use (stop the server before create-admin)")
	}
	defer unix.Flock(int(lock.Fd()), unix.LOCK_UN)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	database, err := db.Open(ctx, *data)
	if err != nil {
		return err
	}
	defer database.Close()
	ac, err := accounts.New(database)
	if err != nil {
		return err
	}
	if command == "create-admin" {
		password, err := readPassword(*stdin)
		if err != nil {
			return err
		}
		u, err := ac.Bootstrap(ctx, *username, password)
		if err != nil {
			return err
		}
		fmt.Printf("Created administrator %s (%s)\n", u.Username, u.ID)
		return nil
	}
	files, err := media.NewFiles(filepath.Join(*data, "objects"))
	if err != nil {
		return err
	}
	defer files.Close()
	library := media.New(database, files, *maxUpload, *reserve)
	if err = library.Recover(ctx); err != nil {
		return err
	}
	if err = ac.Prune(ctx); err != nil {
		return err
	}
	handler, err := httpapi.New(ac, library, httpapi.Config{Origin: *origin, MaxUploadBytes: *maxUpload, Development: *development})
	if err != nil {
		return err
	}
	server := &http.Server{Addr: *addr, Handler: handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Minute, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 * 1024, BaseContext: func(net.Listener) context.Context { return ctx }}
	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	backgroundDone := make(chan struct{})
	go func() {
		defer close(backgroundDone)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := ac.Prune(ctx); err != nil {
					slog.Error("session cleanup failed", "error", err)
				}
				if err := library.RetryDeletes(ctx); err != nil {
					slog.Error("deletion retry failed", "error", err)
				}
			}
		}
	}()
	defer func() { stop(); <-backgroundDone }()
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
		}
	}()
	slog.Info("Scriberr core listening", "address", listener.Addr(), "origin", *origin)
	err = server.Serve(listener)
	stop()
	<-shutdownDone
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
func readPassword(stdin bool) (string, error) {
	if stdin {
		b, err := bufio.NewReader(io.LimitReader(os.Stdin, 1026)).ReadString('\n')
		if err != nil && err != io.EOF {
			return "", err
		}
		if len(b) > 1025 {
			return "", errors.New("password too long")
		}
		return strings.TrimSuffix(strings.TrimSuffix(b, "\n"), "\r"), nil
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", errors.New("use --password-stdin for noninteractive bootstrap")
	}
	fmt.Fprint(os.Stderr, "Password: ")
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	return string(b), err
}
