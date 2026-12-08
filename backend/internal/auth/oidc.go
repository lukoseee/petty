package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// ErrInvalidIDToken means the token from Keycloak failed a check (signature,
// issuer, audience, expiry, or nonce).
var ErrInvalidIDToken = errors.New("oidc: invalid id token")

// OIDC is the confidential client registered in the petty realm.
// Discovery and id-token checks are done by go-oidc; the code exchange by
// golang.org/x/oauth2.
type OIDC struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURI  string

	http *http.Client

	mu       sync.Mutex
	provider *oidc.Provider
}

func NewOIDC(issuer, clientID, clientSecret, redirectURI string) *OIDC {
	return &OIDC{
		Issuer:       strings.TrimRight(issuer, "/"),
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURI:  redirectURI,
		http:         &http.Client{Timeout: 10 * time.Second},
	}
}

// AuthorizeURL is the realm's authorization endpoint. nonce is echoed back in
// the id token; verifier is the PKCE code verifier (sent as an S256 challenge).
func (o *OIDC) AuthorizeURL(ctx context.Context, state, nonce, verifier string) (string, error) {
	ctx = o.withClient(ctx)
	cfg, _, err := o.ready(ctx)
	if err != nil {
		return "", err
	}
	return cfg.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), nil
}

// Identity is the user information taken from a verified id token.
type Identity struct {
	Subject   string
	Email     string
	Name      string
	SessionID string // Keycloak sid, empty when the id token has none
}

// Exchange trades the code for an id token and returns the subject, email, and
// name. go-oidc checks the signature, issuer, audience, and expiry. The nonce
// is compared here; go-oidc leaves that to the caller. The access and refresh
// tokens are not kept.
func (o *OIDC) Exchange(ctx context.Context, code, verifier, nonce string) (Identity, error) {
	ctx = o.withClient(ctx)
	cfg, p, err := o.ready(ctx)
	if err != nil {
		return Identity{}, err
	}
	tok, err := cfg.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return Identity{}, err
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return Identity{}, errors.New("oidc: token response has no id_token")
	}
	id, err := p.Verifier(&oidc.Config{ClientID: o.ClientID}).Verify(ctx, raw)
	if err != nil {
		return Identity{}, fmt.Errorf("%w: %s", ErrInvalidIDToken, err.Error())
	}
	if id.Nonce != nonce || id.Subject == "" {
		return Identity{}, fmt.Errorf("%w: nonce", ErrInvalidIDToken)
	}
	var extra struct {
		Email             string `json:"email"`
		Name              string `json:"name"`
		PreferredUsername string `json:"preferred_username"`
		Sid               string `json:"sid"`
	}
	if err := id.Claims(&extra); err != nil {
		return Identity{}, err
	}
	name := extra.Name
	if name == "" {
		name = extra.PreferredUsername
	}
	return Identity{Subject: id.Subject, Email: extra.Email, Name: name, SessionID: extra.Sid}, nil
}

// Logout verifies a back-channel logout token. sid and sub are whatever the
// token carries; Keycloak sends the same token when an admin ends a session
// and when deleting a user ends that user's sessions.
func (o *OIDC) Logout(ctx context.Context, raw string) (sid, sub string, err error) {
	ctx = o.withClient(ctx)
	_, p, err := o.ready(ctx)
	if err != nil {
		return "", "", err
	}
	tok, err := p.Verifier(&oidc.Config{ClientID: o.ClientID}).VerifyLogout(ctx, raw)
	if err != nil {
		return "", "", err
	}
	return tok.SessionID, tok.Subject, nil
}

// EndSessionURL is the provider's logout endpoint. postLogout is where the
// browser is sent after Keycloak drops its own session.
func (o *OIDC) EndSessionURL(ctx context.Context, postLogout string) (string, error) {
	ctx = o.withClient(ctx)
	_, p, err := o.ready(ctx)
	if err != nil {
		return "", err
	}
	var meta struct {
		EndSession string `json:"end_session_endpoint"`
	}
	if err := p.Claims(&meta); err != nil || meta.EndSession == "" {
		return "", errors.New("oidc: provider has no end_session_endpoint")
	}
	u, err := url.Parse(meta.EndSession)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("client_id", o.ClientID)
	q.Set("post_logout_redirect_uri", postLogout)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (o *OIDC) ready(ctx context.Context) (*oauth2.Config, *oidc.Provider, error) {
	p, err := o.discover(ctx)
	if err != nil {
		return nil, nil, err
	}
	ep := p.Endpoint()
	ep.AuthStyle = oauth2.AuthStyleInParams
	return &oauth2.Config{
		ClientID:     o.ClientID,
		ClientSecret: o.ClientSecret,
		RedirectURL:  o.RedirectURI,
		Endpoint:     ep,
		Scopes:       []string{oidc.ScopeOpenID, oidc.ScopeProfile, oidc.ScopeEmail},
	}, p, nil
}

func (o *OIDC) discover(ctx context.Context) (*oidc.Provider, error) {
	o.mu.Lock()
	p := o.provider
	o.mu.Unlock()
	if p != nil {
		return p, nil
	}
	ctx = oidc.ClientContext(ctx, o.http)
	p, err := oidc.NewProvider(ctx, o.Issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc: discovery: %w", err)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.provider == nil {
		o.provider = p
	}
	return o.provider, nil
}

func (o *OIDC) withClient(ctx context.Context) context.Context {
	return oidc.ClientContext(ctx, o.http)
}
