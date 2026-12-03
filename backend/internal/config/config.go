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
	MaxUploadBytes int64

	TokenEncKey     []byte // 32 bytes, AES-256-GCM key for refresh tokens
	StateSigningKey []byte // HMAC key for the OAuth state parameter

	// Providers holds the OAuth app credentials of every configured storage
	// provider, keyed by provider name. Unconfigured providers are absent.
	Providers map[string]OAuthApp

	DataDir            string
	WorkerConcurrency  int
	WorkerPollInterval time.Duration
	// SyncPollInterval is how often every linked account is checked for
	// changes made outside Petty, in case a webhook was missed.
	SyncPollInterval time.Duration
	// WebhookBaseURL is the public HTTPS address providers send webhooks to
	// (e.g. an ngrok URL in dev). Needed for providers whose notifications
	// are subscribed per account (OneDrive); "" means only polling for them.
	WebhookBaseURL string
	// BoxWebhookPrimaryKey and BoxWebhookSecondaryKey verify Box webhook
	// signatures (the app's signature keys); Box webhooks are off without one.
	BoxWebhookPrimaryKey   string
	BoxWebhookSecondaryKey string
	FFmpegPath             string
	FFprobePath            string

	LogLevel slog.Level

	// OIDC is the Keycloak login client. Nil when no client id is configured.
	OIDC *OIDCClient
	// SessionTTL is the lifetime of the login session cookie.
	SessionTTL   time.Duration
	CookieSecure bool
}

// OIDCClient is a confidential Keycloak client in the petty realm.
type OIDCClient struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURI  string
}

// Load reads the configuration. Secrets required by the given mode are
// validated; everything else has a sensible default.
func Load() (*Config, error) {
	var errs []error
	c := &Config{
		DatabaseURL: env("DATABASE_URL", "postgres://petty:petty@localhost:5432/petty?sslmode=disable"),
		HTTPAddr:    env("HTTP_ADDR", "127.0.0.1:8787"),
		FrontendURL: strings.TrimRight(env("FRONTEND_URL", "http://localhost:5173"), "/"),
		DataDir:     env("DATA_DIR", "./data"),
		FFmpegPath:  env("FFMPEG_PATH", "ffmpeg"),
		FFprobePath: env("FFPROBE_PATH", "ffprobe"),
	}
	c.AutoMigrate = parseBool("AUTO_MIGRATE", true, &errs)
	c.WorkerPollInterval = parseDuration("WORKER_POLL_INTERVAL", 2*time.Second, &errs)
	c.SyncPollInterval = parseDuration("SYNC_POLL_INTERVAL", 15*time.Minute, &errs)
	c.WebhookBaseURL = strings.TrimRight(os.Getenv("WEBHOOK_BASE_URL"), "/")
	if c.WebhookBaseURL != "" && !strings.HasPrefix(c.WebhookBaseURL, "https://") {
		errs = append(errs, errors.New("WEBHOOK_BASE_URL must start with https:// (providers only call HTTPS endpoints)"))
	}
	c.BoxWebhookPrimaryKey = os.Getenv("BOX_WEBHOOK_PRIMARY_KEY")
	c.BoxWebhookSecondaryKey = os.Getenv("BOX_WEBHOOK_SECONDARY_KEY")
	c.MaxUploadBytes = int64(parseInt("MAX_UPLOAD_BYTES", 2<<30, &errs))
	c.WorkerConcurrency = parseInt("WORKER_CONCURRENCY", 2, &errs)
	c.TokenEncKey = parseKey("TOKEN_ENC_KEY", 32, &errs)
	c.StateSigningKey = parseKey("STATE_SIGNING_KEY", 32, &errs)
	c.SessionTTL = parseDuration("SESSION_TTL", 720*time.Hour, &errs)
	c.CookieSecure = parseBool("COOKIE_SECURE", true, &errs)
	c.OIDC = parseOIDC(c.FrontendURL, &errs)
	c.Providers = map[string]OAuthApp{}
	for _, name := range ProviderNames {
		if app, ok := parseOAuthApp(strings.ToUpper(name), &errs); ok {
			c.Providers[name] = app
		}
	}

	if err := c.LogLevel.UnmarshalText([]byte(env("LOG_LEVEL", "info"))); err != nil {
		errs = append(errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}
	if c.WorkerConcurrency < 1 {
		errs = append(errs, errors.New("WORKER_CONCURRENCY must be >= 1"))
	}
	if c.SyncPollInterval <= 0 {
		errs = append(errs, errors.New("SYNC_POLL_INTERVAL must be > 0"))
	}
	if c.MaxUploadBytes < 1 {
		errs = append(errs, errors.New("MAX_UPLOAD_BYTES must be > 0"))
	}
	return c, errors.Join(errs...)
}

// ProviderNames lists every storage provider whose credentials Load reads.
var ProviderNames = []string{"dropbox", "onedrive", "gdrive", "box"}

// OAuthApp is a provider's OAuth app registration, read from
// <PREFIX>_CLIENT_ID, <PREFIX>_CLIENT_SECRET and <PREFIX>_REDIRECT_URI.
type OAuthApp struct {
	ClientID     string
	ClientSecret string
	// RedirectURI must exactly match one registered with the provider.
	RedirectURI string
}

// parseOAuthApp reads one provider's app credentials. ok is false when none
// of the variables are set (the provider is simply not configured); setting
// only some of them is an error, so a typo does not silently disable it.
func parseOAuthApp(prefix string, errs *[]error) (app OAuthApp, ok bool) {
	vars := []struct {
		key string
		dst *string
	}{
		{prefix + "_CLIENT_ID", &app.ClientID},
		{prefix + "_CLIENT_SECRET", &app.ClientSecret},
		{prefix + "_REDIRECT_URI", &app.RedirectURI},
	}
	var set, missing []string
	for _, v := range vars {
		*v.dst = os.Getenv(v.key)
		if *v.dst == "" {
			missing = append(missing, v.key)
		} else {
			set = append(set, v.key)
		}
	}
	if len(set) == 0 {
		return OAuthApp{}, false
	}
	if len(missing) > 0 {
		*errs = append(*errs, fmt.Errorf("incomplete provider config: %s set, but missing %s", strings.Join(set, ", "), strings.Join(missing, ", ")))
		return OAuthApp{}, false
	}
	return app, true
}

// parseOIDC reads the Keycloak client. Both id and secret empty means login
// is not configured; setting only one of them is an error.
func parseOIDC(frontendURL string, errs *[]error) *OIDCClient {
	id, secret := os.Getenv("KEYCLOAK_CLIENT_ID"), os.Getenv("KEYCLOAK_CLIENT_SECRET")
	if id == "" && secret == "" {
		return nil
	}
	if id == "" || secret == "" {
		*errs = append(*errs, errors.New("incomplete Keycloak config: set both KEYCLOAK_CLIENT_ID and KEYCLOAK_CLIENT_SECRET"))
		return nil
	}
	return &OIDCClient{
		Issuer:       strings.TrimRight(env("KEYCLOAK_ISSUER", "http://localhost:"+env("KEYCLOAK_PORT", "8180")+"/realms/petty"), "/"),
		ClientID:     id,
		ClientSecret: secret,
		RedirectURI:  env("KEYCLOAK_REDIRECT_URI", frontendURL+"/auth/callback"),
	}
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
