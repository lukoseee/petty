package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/url"
	"time"

	"unicloud/internal/api"
	"unicloud/internal/provider"
)

const oauthStateTTL = 15 * time.Minute

// oauthState travels through the provider in the signed `state` parameter.
// The signature (with expiry) is the CSRF protection; Provider binds the
// callback to the provider the flow was started for.
type oauthState struct {
	Provider string `json:"pv"`
	Nonce    string `json:"n"`
}

// pkceVerifier derives the PKCE code verifier from the state nonce with a
// server-side secret, so nothing has to be stored between the redirect and
// the callback, and the verifier never appears in a URL.
func (s *Server) pkceVerifier(nonce string) string {
	return base64.RawURLEncoding.EncodeToString(s.deps.Signer.Derive("pkce:" + nonce))
}

func (s *Server) ConnectProvider(ctx context.Context, req api.ConnectProviderRequestObject) (api.ConnectProviderResponseObject, error) {
	name := string(req.Name)
	connector, ok := s.deps.Connectors[name]
	if !ok {
		if _, known := s.deps.Providers[name]; known {
			return api.ConnectProviderdefaultJSONResponse{StatusCode: 503, Body: apiErr("not_configured", name+" is not configured on this server.")}, nil
		}
		return api.ConnectProvider404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse(apiErr("unknown_provider", "Unknown storage provider."))}, nil
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	st := oauthState{Provider: name, Nonce: base64.RawURLEncoding.EncodeToString(nonce)}
	state, err := s.deps.Signer.Sign(st, oauthStateTTL)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(s.pkceVerifier(st.Nonce)))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	return api.ConnectProvider200JSONResponse{Url: connector.AuthorizeURL(state, challenge)}, nil
}

func (s *Server) ProviderCallback(ctx context.Context, req api.ProviderCallbackRequestObject) (api.ProviderCallbackResponseObject, error) {
	redirect := func(result string) api.ProviderCallbackResponseObject {
		return api.ProviderCallback302Response{Headers: api.ProviderCallback302ResponseHeaders{
			Location: s.opts.FrontendURL + "/library?" + url.Values{"connect": {result}}.Encode(),
		}}
	}
	name := string(req.Name)
	log := s.log.With("provider", name)
	p := req.Params
	if p.Error != nil {
		log.InfoContext(ctx, "authorization declined", "error", *p.Error)
		return redirect("denied"), nil
	}
	connector, ok := s.deps.Connectors[name]
	if !ok || p.Code == nil || p.State == nil {
		return redirect("error"), nil
	}
	var st oauthState
	if err := s.deps.Signer.Verify(*p.State, &st); err != nil || st.Provider != name {
		log.WarnContext(ctx, "callback with invalid state", "err", err)
		return redirect("error"), nil
	}
	res, err := connector.Exchange(ctx, *p.Code, s.pkceVerifier(st.Nonce))
	if err != nil {
		log.ErrorContext(ctx, "code exchange failed", "err", err)
		return redirect("error"), nil
	}
	if _, err := s.deps.Accounts.Link(ctx, name, res); err != nil {
		log.ErrorContext(ctx, "store linked account", "err", err)
		return redirect("error"), nil
	}
	log.InfoContext(ctx, "storage account linked")
	s.deps.Notify()
	return redirect("connected"), nil
}

func (s *Server) GetProviderAccount(ctx context.Context, _ api.GetProviderAccountRequestObject) (api.GetProviderAccountResponseObject, error) {
	acct, err := s.deps.Accounts.Current(ctx)
	if errors.Is(err, provider.ErrNotLinked) {
		return api.GetProviderAccount200JSONResponse{Linked: false}, nil
	}
	if err != nil {
		return nil, err
	}
	return api.GetProviderAccount200JSONResponse{
		Linked:      true,
		Provider:    ptr(api.ProviderName(acct.Provider)),
		DisplayName: &acct.DisplayName,
		LinkedAt:    &acct.CreatedAt,
		Status:      ptr(api.ProviderAccountStatus(acct.Status)),
	}, nil
}

func (s *Server) GetProviderQuota(ctx context.Context, _ api.GetProviderQuotaRequestObject) (api.GetProviderQuotaResponseObject, error) {
	needsReauth := api.GetProviderQuota409JSONResponse{ConflictJSONResponse: api.ConflictJSONResponse(apiErr("needs_reauth", "Reconnect your storage account."))}
	acct, err := s.deps.Accounts.Current(ctx)
	if errors.Is(err, provider.ErrNotLinked) {
		return api.GetProviderQuota404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse(apiErr("not_linked", "No storage account is linked."))}, nil
	}
	if err != nil {
		return nil, err
	}
	if acct.Status != provider.StatusActive {
		return needsReauth, nil
	}
	sp, err := s.deps.Providers.For(acct.Account)
	if err != nil {
		return nil, err
	}
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	used, total, err := sp.Quota(qctx, acct.Account)
	switch {
	case errors.Is(err, provider.ErrNeedsReauth):
		if err := s.deps.Accounts.MarkNeedsReauth(ctx, acct.ID); err != nil {
			return nil, err
		}
		return needsReauth, nil
	case err != nil:
		s.log.WarnContext(ctx, "quota lookup failed", "provider", acct.Provider, "err", err)
		return api.GetProviderQuotadefaultJSONResponse{StatusCode: 502, Body: apiErr("provider_unavailable", "Could not reach the storage provider.")}, nil
	}
	return api.GetProviderQuota200JSONResponse{UsedBytes: used, TotalBytes: total}, nil
}

func (s *Server) UnlinkProviderAccount(ctx context.Context, _ api.UnlinkProviderAccountRequestObject) (api.UnlinkProviderAccountResponseObject, error) {
	acct, err := s.deps.Accounts.Current(ctx)
	if errors.Is(err, provider.ErrNotLinked) {
		return api.UnlinkProviderAccount404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse(apiErr("not_linked", "No storage account is linked."))}, nil
	}
	if err != nil {
		return nil, err
	}
	if connector, ok := s.deps.Connectors[acct.Provider]; ok {
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if err := connector.Revoke(rctx, acct.Account); err != nil {
			s.log.WarnContext(ctx, "revoke token failed; unlinking anyway", "provider", acct.Provider, "err", err)
		}
		cancel()
	}
	if err := s.deps.Accounts.Unlink(ctx); err != nil && !errors.Is(err, provider.ErrNotLinked) {
		return nil, err
	}
	if err := s.deps.Media.ForgetAll(ctx); err != nil {
		return nil, err
	}
	return api.UnlinkProviderAccount204Response{}, nil
}

func ptr[T any](v T) *T { return &v }
