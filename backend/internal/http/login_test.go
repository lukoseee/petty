package httpapi

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"petty/internal/auth"
)

func TestLogoutClearsSession(t *testing.T) {
	h := loginHandler(t, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/logout", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "http://frontend.test/" {
		t.Fatalf("status %d location %q", rec.Code, rec.Header().Get("Location"))
	}
	res := rec.Result()
	defer res.Body.Close()
	cookies := res.Cookies()
	if len(cookies) != 1 || cookies[0].Name != sessionCookie || cookies[0].MaxAge >= 0 {
		t.Fatalf("cookie: %+v", cookies)
	}
}

func TestLoginNotConfigured(t *testing.T) {
	h := loginHandler(t, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/login", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestLoginAndCallback(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var issuer, nonce string
	kc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":                 issuer,
				"authorization_endpoint": issuer + "/protocol/openid-connect/auth",
				"token_endpoint":         issuer + "/protocol/openid-connect/token",
				"jwks_uri":               issuer + "/protocol/openid-connect/certs",
			})
		case "/protocol/openid-connect/certs":
			e := big.NewInt(int64(key.E)).Bytes()
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
				"kty": "RSA", "use": "sig", "kid": "k1",
				"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
				"e": base64.RawURLEncoding.EncodeToString(e),
			}}})
		case "/protocol/openid-connect/token":
			if err := r.ParseForm(); err != nil || r.Form.Get("client_secret") != "secret" || r.Form.Get("code") != "ok" || r.Form.Get("code_verifier") == "" {
				http.Error(w, "bad", http.StatusBadRequest)
				return
			}
			hb, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": "k1"})
			pb, _ := json.Marshal(map[string]any{
				"iss": issuer, "sub": "user-1", "aud": "petty", "nonce": nonce,
				"exp": time.Now().Add(time.Hour).Unix(),
			})
			hpart := base64.RawURLEncoding.EncodeToString(hb)
			ppart := base64.RawURLEncoding.EncodeToString(pb)
			sum := sha256.Sum256([]byte(hpart + "." + ppart))
			sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
			if err != nil {
				http.Error(w, "sign", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"access_token": "access",
				"token_type":   "Bearer",
				"id_token":     hpart + "." + ppart + "." + base64.RawURLEncoding.EncodeToString(sig),
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(kc.Close)
	issuer = kc.URL

	signer := auth.NewSigner(bytes.Repeat([]byte{7}, 32))
	h := loginHandler(t, auth.NewOIDC(kc.URL, "petty", "secret", "http://localhost:5173/auth/callback"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/login", nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("login: %d", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if loc.Query().Get("client_id") != "petty" || loc.Query().Get("redirect_uri") != "http://localhost:5173/auth/callback" || loc.Query().Get("code_challenge_method") != "S256" {
		t.Fatalf("authorize URL: %s", loc)
	}
	state := loc.Query().Get("state")
	var st loginState
	if err := signer.Verify(state, &st); err != nil || st.Nonce == "" {
		t.Fatalf("state: %v %+v", err, st)
	}
	nonce = st.Nonce

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/callback?"+url.Values{"code": {"ok"}, "state": {state}}.Encode(), nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "http://frontend.test/library" {
		t.Fatalf("callback: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	res := rec.Result()
	defer res.Body.Close()
	cookies := res.Cookies()
	if len(cookies) != 1 || cookies[0].Name != sessionCookie || !cookies[0].HttpOnly || cookies[0].Path != "/" {
		t.Fatalf("cookie: %+v", cookies)
	}
	var sess sessionClaims
	if err := signer.Verify(cookies[0].Value, &sess); err != nil || sess.Sub != "user-1" {
		t.Fatalf("session: %v %+v", err, sess)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/callback?error=access_denied", nil))
	if rec.Header().Get("Location") != "http://frontend.test/?login=denied" {
		t.Fatalf("denied: %q", rec.Header().Get("Location"))
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/auth/callback?code=ok&state=nope", nil))
	if rec.Header().Get("Location") != "http://frontend.test/?login=error" {
		t.Fatalf("bad state: %q", rec.Header().Get("Location"))
	}
}

func loginHandler(t *testing.T, oidc *auth.OIDC) http.Handler {
	t.Helper()
	srv := NewServer(slog.New(slog.NewTextHandler(io.Discard, nil)), Options{
		FrontendURL: "http://frontend.test", SessionTTL: time.Hour,
	}, Deps{
		Signer: auth.NewSigner(bytes.Repeat([]byte{7}, 32)),
		OIDC:   oidc,
	})
	h, err := srv.Handler()
	if err != nil {
		t.Fatal(err)
	}
	return h
}
