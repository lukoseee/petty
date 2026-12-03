package config

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
)

func TestParseOAuthApp(t *testing.T) {
	t.Run("all set", func(t *testing.T) {
		t.Setenv("TESTP_CLIENT_ID", "id")
		t.Setenv("TESTP_CLIENT_SECRET", "secret")
		t.Setenv("TESTP_REDIRECT_URI", "http://x/cb")
		var errs []error
		app, ok := parseOAuthApp("TESTP", &errs)
		if !ok || len(errs) != 0 || app != (OAuthApp{ClientID: "id", ClientSecret: "secret", RedirectURI: "http://x/cb"}) {
			t.Fatalf("got %+v ok=%v errs=%v", app, ok, errs)
		}
	})
	t.Run("none set is not configured", func(t *testing.T) {
		var errs []error
		if _, ok := parseOAuthApp("TESTP", &errs); ok || len(errs) != 0 {
			t.Fatalf("ok=%v errs=%v", ok, errs)
		}
	})
	t.Run("partial is an error", func(t *testing.T) {
		t.Setenv("TESTP_CLIENT_ID", "id")
		var errs []error
		if _, ok := parseOAuthApp("TESTP", &errs); ok || len(errs) != 1 ||
			!strings.Contains(errs[0].Error(), "missing TESTP_CLIENT_SECRET, TESTP_REDIRECT_URI") {
			t.Fatalf("ok=%v errs=%v", ok, errs)
		}
	})
}

func TestOIDCConfig(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	t.Setenv("TOKEN_ENC_KEY", key)
	t.Setenv("STATE_SIGNING_KEY", key)
	t.Setenv("FRONTEND_URL", "http://localhost:5173")
	t.Setenv("KEYCLOAK_PORT", "8180")
	t.Setenv("KEYCLOAK_ISSUER", "")
	t.Setenv("KEYCLOAK_REDIRECT_URI", "")
	t.Setenv("WEBHOOK_BASE_URL", "")
	t.Setenv("KEYCLOAK_CLIENT_ID", "")
	t.Setenv("KEYCLOAK_CLIENT_SECRET", "")

	c, err := Load()
	if err != nil || c.OIDC != nil {
		t.Fatalf("unconfigured: err=%v oidc=%+v", err, c.OIDC)
	}
	t.Setenv("KEYCLOAK_CLIENT_ID", "petty")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "KEYCLOAK_CLIENT_SECRET") {
		t.Fatalf("partial: %v", err)
	}
	t.Setenv("KEYCLOAK_CLIENT_SECRET", "secret")
	c, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.OIDC.ClientID != "petty" || c.OIDC.ClientSecret != "secret" ||
		c.OIDC.Issuer != "http://localhost:8180/realms/petty" ||
		c.OIDC.RedirectURI != "http://localhost:5173/auth/callback" {
		t.Fatalf("%+v", c.OIDC)
	}
}
