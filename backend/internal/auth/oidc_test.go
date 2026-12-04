package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestOIDCExchange(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "k1"
	var raw, base string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":                 base,
				"authorization_endpoint": base + "/protocol/openid-connect/auth",
				"token_endpoint":         base + "/protocol/openid-connect/token",
				"jwks_uri":               base + "/protocol/openid-connect/certs",
				"end_session_endpoint":   base + "/protocol/openid-connect/logout",
			})
		case "/protocol/openid-connect/certs":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{rsaJWK(&key.PublicKey, kid)}})
		case "/protocol/openid-connect/token":
			if r.FormValue("client_secret") != "secret" || r.FormValue("code") != "code" || r.FormValue("code_verifier") != "verifier" {
				http.Error(w, "bad", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "access", "token_type": "Bearer", "id_token": raw})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	base = srv.URL

	o := NewOIDC(srv.URL, "petty", "secret", "http://app/auth/callback")
	claims := map[string]any{
		"iss": srv.URL, "sub": "user-1", "aud": "petty", "nonce": "n",
		"email": "a@b.c", "name": "Ada",
		"exp": time.Now().Add(time.Hour).Unix(),
	}
	raw = signIDToken(t, key, kid, claims)
	id, err := o.Exchange(context.Background(), "code", "verifier", "n")
	if err != nil || id.Subject != "user-1" || id.Email != "a@b.c" || id.Name != "Ada" {
		t.Fatalf("exchange: %v id=%+v", err, id)
	}
	end, err := o.EndSessionURL(context.Background(), "http://frontend.test/")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(end)
	if err != nil {
		t.Fatal(err)
	}
	if u.Path != "/protocol/openid-connect/logout" || u.Query().Get("client_id") != "petty" || u.Query().Get("post_logout_redirect_uri") != "http://frontend.test/" {
		t.Fatalf("end session: %s", end)
	}

	raw = signIDToken(t, key, kid, claims) + "x"
	if _, err := o.Exchange(context.Background(), "code", "verifier", "n"); !errors.Is(err, ErrInvalidIDToken) {
		t.Fatalf("tampered token: %v", err)
	}
	claims["nonce"] = "other"
	raw = signIDToken(t, key, kid, claims)
	if _, err := o.Exchange(context.Background(), "code", "verifier", "n"); !errors.Is(err, ErrInvalidIDToken) {
		t.Fatalf("wrong nonce: %v", err)
	}
}

func signIDToken(t *testing.T, key *rsa.PrivateKey, kid string, claims any) string {
	t.Helper()
	hb, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": kid})
	pb, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	h := base64.RawURLEncoding.EncodeToString(hb)
	p := base64.RawURLEncoding.EncodeToString(pb)
	sum := sha256.Sum256([]byte(h + "." + p))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return h + "." + p + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func rsaJWK(pub *rsa.PublicKey, kid string) map[string]string {
	return map[string]string{
		"kty": "RSA", "use": "sig", "kid": kid, "alg": "RS256",
		"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}
}
