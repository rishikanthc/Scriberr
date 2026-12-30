package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"golang.org/x/term"
	"scriberr/internal/app"
	"scriberr/internal/config"
)

var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		slog.Error("scriberr stopped", "error", err)
		os.Exit(1)
	}
}
func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: scriberr serve|create-admin|version [flags]")
	}
	if args[0] == "version" {
		fmt.Println(version)
		return nil
	}
	if args[0] != "serve" && args[0] != "create-admin" {
		return errors.New("unknown command")
	}
	c, err := config.Parse(args[1:])
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if args[0] == "create-admin" {
		return app.Bootstrap(ctx, c, func() (string, error) { return readPassword(c.PasswordStdin) })
	}
	return app.Serve(ctx, c)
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
