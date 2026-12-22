package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"maps"
	"net/url"
	"slices"
	"time"

	"petty/internal/api"
	"petty/internal/changes"
	"petty/internal/provider"
)

const oauthStateTTL = 15 * time.Minute

// oauthState travels through the provider in the signed `state` parameter.
// Provider binds the callback to the provider the flow was started for, and
// User/Session bind it to the Petty session that started it: without them a
// state+code pair minted by one user could be replayed in another user's
// browser to link the first user's cloud account to the victim.
//
// The field names deliberately avoid "sub" so a signed oauthState can never
// pass as a session token (sessionUser requires a non-empty "sub").
type oauthState struct {
	Provider string `json:"pv"`
	Nonce    string `json:"n"`
	User     string `json:"u"`
	Session  string `json:"s,omitempty"`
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
	sess := currentSession(ctx)
	st := oauthState{Provider: name, Nonce: base64.RawURLEncoding.EncodeToString(nonce), User: sess.Sub, Session: sess.Sid}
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
	if sess := currentSession(ctx); st.User == "" || st.User != sess.Sub || st.Session != sess.Sid {
		log.WarnContext(ctx, "callback state was issued to a different session")
		return redirect("error"), nil
	}
	res, err := connector.Exchange(ctx, *p.Code, s.pkceVerifier(st.Nonce))
	if err != nil {
		log.ErrorContext(ctx, "code exchange failed", "err", err)
		return redirect("error"), nil
	}
	row, err := s.deps.Accounts.Link(ctx, currentUser(ctx), name, res)
	if err != nil {
		log.ErrorContext(ctx, "store linked account", "err", err)
		return redirect("error"), nil
	}
	log.InfoContext(ctx, "storage account linked")
	if n := s.deps.notifier(name); n != nil {
		if err := n.Subscribe(ctx, provider.Account{ID: row.ID, Provider: name, RefreshToken: res.RefreshToken}); err != nil {
			// Not fatal: the fallback poll still picks up changes.
			log.WarnContext(ctx, "subscribe to account changes", "err", err)
		}
	}
	if s.deps.Changes != nil {
		s.deps.Changes.Dispatch(changes.AccountChanged{Provider: name, ProviderAccountID: row.ID})
	}
	s.deps.Notify()
	return redirect("connected"), nil
}

func (s *Server) ListProviders(_ context.Context, _ api.ListProvidersRequestObject) (api.ListProvidersResponseObject, error) {
	names := slices.Sorted(maps.Keys(s.deps.Connectors))
	res := api.ListProviders200JSONResponse{Providers: make([]api.ProviderName, len(names))}
	for i, name := range names {
		res.Providers[i] = api.ProviderName(name)
	}
	return res, nil
}

func (s *Server) ListProviderAccounts(ctx context.Context, _ api.ListProviderAccountsRequestObject) (api.ListProviderAccountsResponseObject, error) {
	accounts, err := s.deps.Accounts.ListByUser(ctx, currentUser(ctx))
	if err != nil {
		return nil, err
	}
	res := api.ListProviderAccounts200JSONResponse{Accounts: make([]api.ProviderAccount, len(accounts))}
	for i, acct := range accounts {
		res.Accounts[i] = api.ProviderAccount{
			Id:          acct.ID,
			Provider:    api.ProviderName(acct.Provider),
			DisplayName: acct.DisplayName,
			LinkedAt:    acct.CreatedAt,
			Status:      api.ProviderAccountStatus(acct.Status),

			FolderInTrash: acct.FolderTrashed,
		}
	}
	return res, nil
}

func accountNotFound() api.NotFoundJSONResponse {
	return api.NotFoundJSONResponse(apiErr("not_linked", "That storage account is not linked."))
}

func (s *Server) GetProviderQuota(ctx context.Context, req api.GetProviderQuotaRequestObject) (api.GetProviderQuotaResponseObject, error) {
	needsReauth := api.GetProviderQuota409JSONResponse{ConflictJSONResponse: api.ConflictJSONResponse(apiErr("needs_reauth", "Reconnect your storage account."))}
	acct, err := s.deps.Accounts.GetForUser(ctx, currentUser(ctx), req.Id)
	if errors.Is(err, provider.ErrNotLinked) {
		return api.GetProviderQuota404JSONResponse{NotFoundJSONResponse: accountNotFound()}, nil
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
	usage, err := s.deps.Accounts.Quota(qctx, sp, acct.Account)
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
	return api.GetProviderQuota200JSONResponse{UsedBytes: usage.Used, TotalBytes: usage.Total, LibraryBytes: usage.Library}, nil
}

func (s *Server) UnlinkProviderAccount(ctx context.Context, req api.UnlinkProviderAccountRequestObject) (api.UnlinkProviderAccountResponseObject, error) {
	acct, err := s.deps.Accounts.GetForUser(ctx, currentUser(ctx), req.Id)
	if errors.Is(err, provider.ErrNotLinked) {
		return api.UnlinkProviderAccount404JSONResponse{NotFoundJSONResponse: accountNotFound()}, nil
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
	if n := s.deps.notifier(acct.Provider); n != nil {
		if err := n.Unsubscribe(ctx, acct.Account); err != nil {
			s.log.WarnContext(ctx, "unsubscribe from account changes", "provider", acct.Provider, "err", err)
		}
	}
	if err := s.deps.Accounts.Unlink(ctx, acct.ID); err != nil && !errors.Is(err, provider.ErrNotLinked) {
		return nil, err
	}
	remaining, err := s.deps.Accounts.ListByUser(ctx, currentUser(ctx))
	if err != nil {
		return nil, err
	}
	if len(remaining) == 0 {
		// Nothing left to upload to: sever all ties, including queued uploads.
		err = s.deps.Media.ForgetAll(ctx, currentUser(ctx))
	} else {
		err = s.deps.Media.ForgetUnlinked(ctx, currentUser(ctx))
		s.deps.Notify() // queued uploads move to another account
	}
	if err != nil {
		return nil, err
	}
	return api.UnlinkProviderAccount204Response{}, nil
}
