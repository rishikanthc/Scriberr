// Package config loads defaults, JSON, environment and explicit CLI flags in that order.
package config

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"

	"scriberr/internal/audiocpp"
	"scriberr/internal/inference"
)

type Config struct {
	DataDir                   string            `json:"data_dir"`
	Listen                    string            `json:"listen"`
	Origin                    string            `json:"origin"`
	Development               bool              `json:"development"`
	MaxUploadBytes            int64             `json:"max_upload_bytes"`
	DiskReserveBytes          uint64            `json:"disk_reserve_bytes"`
	FFmpeg                    string            `json:"ffmpeg"`
	MaxPreparedBytes          int64             `json:"max_prepared_bytes"`
	PreparationTimeoutSeconds int               `json:"preparation_timeout_seconds"`
	QueuePerUser              int               `json:"queue_per_user"`
	QueueGlobal               int               `json:"queue_global"`
	QueueMaxAgeSeconds        int               `json:"queue_max_age_seconds"`
	Inference                 audiocpp.Config   `json:"inference"`
	Models                    []inference.Model `json:"models"`
	Username                  string            `json:"-"`
	PasswordStdin             bool              `json:"-"`
}

func Defaults() Config {
	return Config{DataDir: "./data", Listen: "127.0.0.1:8080", Origin: "https://localhost", MaxUploadBytes: 1 << 30, DiskReserveBytes: 256 << 20, FFmpeg: "ffmpeg", MaxPreparedBytes: 512 << 20, PreparationTimeoutSeconds: 600, QueuePerUser: 20, QueueGlobal: 100, QueueMaxAgeSeconds: 86400, Inference: audiocpp.Config{TimeoutSeconds: 1800}, Username: "admin"}
}
func Parse(args []string) (Config, error) {
	c := Defaults()
	path := ""
	for i, arg := range args {
		arg = "--" + strings.TrimLeft(arg, "-")
		if strings.HasPrefix(arg, "--config=") {
			path = strings.TrimPrefix(arg, "--config=")
		} else if arg == "--config" && i+1 < len(args) {
			path = args[i+1]
		}
	}
	if path != "" {
		f, err := os.Open(path)
		if err != nil {
			return c, err
		}
		defer f.Close()
		d := json.NewDecoder(io.LimitReader(f, 1<<20))
		d.DisallowUnknownFields()
		if err = d.Decode(&c); err != nil {
			return c, fmt.Errorf("invalid configuration: %w", err)
		}
		if err = d.Decode(new(any)); err != io.EOF {
			return c, errors.New("configuration must be one JSON object")
		}
	}
	for _, e := range []struct {
		name string
		dst  *string
	}{{"DATA_DIR", &c.DataDir}, {"LISTEN", &c.Listen}, {"ORIGIN", &c.Origin}, {"FFMPEG", &c.FFmpeg}, {"ASR_URL", &c.Inference.BaseURL}, {"ASR_CONTROL_URL", &c.Inference.ControlURL}, {"ASR_PROXY_PREFIX", &c.Inference.ProxyPrefix}, {"ASR_KEY_FILE", &c.Inference.APIKeyFile}} {
		if v, ok := os.LookupEnv("SCRIBERR_" + e.name); ok {
			*e.dst = v
		}
	}
	if v, ok := os.LookupEnv("SCRIBERR_DEV"); ok {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return c, errors.New("invalid SCRIBERR_DEV")
		}
		c.Development = b
	}
	for _, e := range []struct {
		name string
		dst  *int
	}{{"QUEUE_PER_USER", &c.QueuePerUser}, {"QUEUE_GLOBAL", &c.QueueGlobal}, {"QUEUE_MAX_AGE_SECONDS", &c.QueueMaxAgeSeconds}, {"PREPARATION_TIMEOUT_SECONDS", &c.PreparationTimeoutSeconds}, {"ASR_TIMEOUT_SECONDS", &c.Inference.TimeoutSeconds}} {
		if v, ok := os.LookupEnv("SCRIBERR_" + e.name); ok {
			n, err := strconv.Atoi(v)
			if err != nil {
				return c, fmt.Errorf("invalid SCRIBERR_%s", e.name)
			}
			*e.dst = n
		}
	}
	for _, e := range []struct {
		name string
		dst  *int64
	}{{"MAX_UPLOAD_BYTES", &c.MaxUploadBytes}, {"MAX_PREPARED_BYTES", &c.MaxPreparedBytes}} {
		if v, ok := os.LookupEnv("SCRIBERR_" + e.name); ok {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return c, fmt.Errorf("invalid SCRIBERR_%s", e.name)
			}
			*e.dst = n
		}
	}
	if v, ok := os.LookupEnv("SCRIBERR_DISK_RESERVE_BYTES"); ok {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return c, errors.New("invalid disk reserve")
		}
		c.DiskReserveBytes = n
	}
	fs := flag.NewFlagSet("scriberr", flag.ContinueOnError)
	fs.String("config", path, "JSON configuration")
	fs.StringVar(&c.DataDir, "data-dir", c.DataDir, "private data directory")
	fs.StringVar(&c.Listen, "listen", c.Listen, "HTTP listen address")
	fs.StringVar(&c.Origin, "origin", c.Origin, "exact public origin")
	fs.BoolVar(&c.Development, "dev", c.Development, "loopback HTTP development")
	fs.Int64Var(&c.MaxUploadBytes, "max-upload-bytes", c.MaxUploadBytes, "maximum original bytes")
	fs.Uint64Var(&c.DiskReserveBytes, "disk-reserve-bytes", c.DiskReserveBytes, "free space reserve")
	fs.Int64Var(&c.MaxPreparedBytes, "max-prepared-bytes", c.MaxPreparedBytes, "maximum derivative bytes")
	fs.StringVar(&c.FFmpeg, "ffmpeg", c.FFmpeg, "FFmpeg executable")
	fs.IntVar(&c.PreparationTimeoutSeconds, "preparation-timeout-seconds", c.PreparationTimeoutSeconds, "preparation deadline")
	fs.IntVar(&c.QueuePerUser, "queue-per-user", c.QueuePerUser, "per-user pending limit")
	fs.IntVar(&c.QueueGlobal, "queue-global", c.QueueGlobal, "global pending limit")
	fs.IntVar(&c.QueueMaxAgeSeconds, "queue-max-age-seconds", c.QueueMaxAgeSeconds, "queue expiry")
	fs.StringVar(&c.Inference.BaseURL, "asr-url", c.Inference.BaseURL, "audio.cpp or gateway URL")
	fs.StringVar(&c.Inference.ControlURL, "asr-control-url", c.Inference.ControlURL, "optional control endpoint base")
	fs.StringVar(&c.Inference.ProxyPrefix, "asr-proxy-prefix", c.Inference.ProxyPrefix, "optional llama-swap passthrough prefix")
	fs.StringVar(&c.Inference.APIKeyFile, "asr-key-file", c.Inference.APIKeyFile, "API key file")
	fs.IntVar(&c.Inference.TimeoutSeconds, "asr-timeout-seconds", c.Inference.TimeoutSeconds, "inference deadline")
	fs.StringVar(&c.Username, "username", c.Username, "bootstrap username")
	fs.BoolVar(&c.PasswordStdin, "password-stdin", false, "read bootstrap password from stdin")
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if fs.NArg() != 0 {
		return c, errors.New("unexpected arguments")
	}
	c.Inference.APIKey = os.Getenv("SCRIBERR_ASR_API_KEY")
	if c.Inference.APIKeyFile != "" {
		f, err := os.Open(c.Inference.APIKeyFile)
		if err != nil {
			return c, errors.New("cannot read ASR key file")
		}
		b, err := io.ReadAll(io.LimitReader(f, 8193))
		f.Close()
		if err != nil || len(b) > 8192 {
			return c, errors.New("invalid ASR key file")
		}
		c.Inference.APIKey = strings.TrimSpace(string(b))
	}
	if strings.ContainsAny(c.Inference.APIKey, "\r\n") {
		return c, errors.New("invalid ASR credential")
	}
	return c, c.Validate()
}
func (c Config) Validate() error {
	if c.DataDir == "" || c.MaxUploadBytes < 1 || c.MaxUploadBytes > 1<<40 || c.MaxPreparedBytes < 44 || c.MaxPreparedBytes > 2<<30 || c.DiskReserveBytes > 1<<50 || c.QueuePerUser < 1 || c.QueueGlobal < c.QueuePerUser || c.QueueGlobal > 10000 || c.QueueMaxAgeSeconds < 1 || c.QueueMaxAgeSeconds > 2592000 || c.PreparationTimeoutSeconds < 1 || c.PreparationTimeoutSeconds > 86400 || c.Inference.TimeoutSeconds < 1 || c.Inference.TimeoutSeconds > 86400 {
		return errors.New("invalid configuration limits")
	}
	u, err := url.Parse(c.Origin)
	if err != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("invalid public origin")
	}
	if u.Scheme != "https" && !(c.Development && u.Scheme == "http" && loopback(u.Hostname())) {
		return errors.New("HTTPS required except explicit loopback development")
	}
	host, _, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return errors.New("invalid listen address")
	}
	if c.Development && !loopback(host) {
		return errors.New("development requires loopback listener")
	}
	if err = (inference.Catalog{Models: c.Models}).Validate(); err != nil {
		return errors.New("invalid model catalog")
	}
	_, err = audiocpp.New(c.Inference, "")
	return err
}
func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
