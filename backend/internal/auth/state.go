// Package auth holds the signing used by the OAuth flow.
// Unicloud is single-user for now: there are no accounts, passwords or sessions.
package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

var ErrBadSignature = errors.New("auth: invalid or expired signed token")

// Signer produces compact HMAC-SHA256 signed tokens (payload.signature) with
// an expiry. Used for the OAuth state parameter.
type Signer struct {
	key []byte
	now func() time.Time
}

func NewSigner(key []byte) *Signer {
	return &Signer{key: key, now: time.Now}
}

type envelope struct {
	Exp     int64           `json:"exp"`
	Payload json.RawMessage `json:"p"`
}

// Sign encodes v (JSON) with an expiry ttl from now.
func (s *Signer) Sign(v any, ttl time.Duration) (string, error) {
	payload, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(envelope{Exp: s.now().Add(ttl).Unix(), Payload: payload})
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding.EncodeToString(body)
	return enc + "." + base64.RawURLEncoding.EncodeToString(s.mac(enc)), nil
}

// Verify checks the signature and expiry, then decodes the payload into v.
func (s *Signer) Verify(token string, v any) error {
	enc, sig, ok := strings.Cut(token, ".")
	if !ok {
		return ErrBadSignature
	}
	gotSig, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(gotSig, s.mac(enc)) {
		return ErrBadSignature
	}
	body, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return ErrBadSignature
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return ErrBadSignature
	}
	if s.now().Unix() > env.Exp {
		return ErrBadSignature
	}
	if err := json.Unmarshal(env.Payload, v); err != nil {
		return ErrBadSignature
	}
	return nil
}

// Derive returns HMAC(key, label) — a secret value bound to label that only
// the server can compute (used for the PKCE code verifier).
func (s *Signer) Derive(label string) []byte {
	return s.mac("derive:" + label)
}

func (s *Signer) mac(msg string) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(msg))
	return m.Sum(nil)
}
