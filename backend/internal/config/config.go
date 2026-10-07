// Package config loads runtime configuration from environment variables.
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	DatabaseURL string
	AutoMigrate bool

	HTTPAddr       string
	FrontendURL    string
	SessionTTL     time.Duration
	CookieSecure   bool
	MaxUploadBytes int64

	TokenEncKey     []byte // 32 bytes, AES-256-GCM key for refresh tokens
	StateSigningKey []byte // HMAC key for the OAuth state parameter

	DropboxAppKey      string
	DropboxAppSecret   string
	DropboxRedirectURI string
	// Optional endpoint overrides, only for running against cmd/fakedropbox.
	DropboxAuthorizeURL string
	DropboxAPIURL       string
	DropboxContentURL   string

	DataDir            string
	WorkerConcurrency  int
	WorkerPollInterval time.Duration
	FFmpegPath         string
	FFprobePath        string

	LogLevel slog.Level
}

// Load reads the configuration. Secrets required by the given mode are
// validated; everything else has a sensible default.
func Load() (*Config, error) {
	var errs []error
	c := &Config{
		DatabaseURL:         env("DATABASE_URL", "postgres://unicloud:unicloud@localhost:5432/unicloud?sslmode=disable"),
		HTTPAddr:            env("HTTP_ADDR", ":8080"),
		FrontendURL:         strings.TrimRight(env("FRONTEND_URL", "http://localhost:5173"), "/"),
		DropboxAppKey:       os.Getenv("DROPBOX_APP_KEY"),
		DropboxAppSecret:    os.Getenv("DROPBOX_APP_SECRET"),
		DropboxRedirectURI:  os.Getenv("DROPBOX_REDIRECT_URI"),
		DropboxAuthorizeURL: os.Getenv("DROPBOX_AUTHORIZE_URL"),
		DropboxAPIURL:       os.Getenv("DROPBOX_API_URL"),
		DropboxContentURL:   os.Getenv("DROPBOX_CONTENT_URL"),
		DataDir:             env("DATA_DIR", "./data"),
		FFmpegPath:          env("FFMPEG_PATH", "ffmpeg"),
		FFprobePath:         env("FFPROBE_PATH", "ffprobe"),
	}
	c.AutoMigrate = parseBool("AUTO_MIGRATE", true, &errs)
	c.CookieSecure = parseBool("COOKIE_SECURE", true, &errs)
	c.SessionTTL = parseDuration("SESSION_TTL", 30*24*time.Hour, &errs)
	c.WorkerPollInterval = parseDuration("WORKER_POLL_INTERVAL", 2*time.Second, &errs)
	c.MaxUploadBytes = int64(parseInt("MAX_UPLOAD_BYTES", 2<<30, &errs))
	c.WorkerConcurrency = parseInt("WORKER_CONCURRENCY", 2, &errs)
	c.TokenEncKey = parseKey("TOKEN_ENC_KEY", 32, &errs)
	c.StateSigningKey = parseKey("STATE_SIGNING_KEY", 32, &errs)

	if err := c.LogLevel.UnmarshalText([]byte(env("LOG_LEVEL", "info"))); err != nil {
		errs = append(errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}
	if c.WorkerConcurrency < 1 {
		errs = append(errs, errors.New("WORKER_CONCURRENCY must be >= 1"))
	}
	if c.MaxUploadBytes < 1 {
		errs = append(errs, errors.New("MAX_UPLOAD_BYTES must be > 0"))
	}
	return c, errors.Join(errs...)
}

// DropboxConfigured reports whether the Dropbox app credentials are present.
func (c *Config) DropboxConfigured() bool {
	return c.DropboxAppKey != "" && c.DropboxAppSecret != "" && c.DropboxRedirectURI != ""
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func parseBool(key string, def bool, errs *[]error) bool {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s: %w", key, err))
	}
	return b
}

func parseInt(key string, def int, errs *[]error) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s: %w", key, err))
	}
	return n
}

func parseDuration(key string, def time.Duration, errs *[]error) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s: %w", key, err))
	}
	return d
}

func parseKey(key string, size int, errs *[]error) []byte {
	v := os.Getenv(key)
	if v == "" {
		*errs = append(*errs, fmt.Errorf("%s is required (generate with: openssl rand -base64 %d)", key, size))
		return nil
	}
	b, err := base64.StdEncoding.DecodeString(v)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s: not valid base64: %w", key, err))
		return nil
	}
	if len(b) != size {
		*errs = append(*errs, fmt.Errorf("%s: must decode to %d bytes, got %d", key, size, len(b)))
		return nil
	}
	return b
}
