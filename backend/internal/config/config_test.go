package config

import (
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
