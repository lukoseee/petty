package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/url"
	"time"

	"github.com/google/uuid"

	"unicloud/internal/api"
	"unicloud/internal/provider"
	"unicloud/internal/provider/dropbox"
)

const oauthStateTTL = 15 * time.Minute

// oauthState travels through Dropbox in the signed `state` parameter.
type oauthState struct {
	UserID uuid.UUID `json:"u"`
	Nonce  string    `json:"n"`
}

// pkceVerifier derives the PKCE code verifier from the state nonce with a
// server-side secret, so nothing has to be stored between the redirect and
// the callback, and the verifier never appears in a URL.
func (s *Server) pkceVerifier(nonce string) string {
	return base64.RawURLEncoding.EncodeToString(s.deps.Signer.Derive("pkce:" + nonce))
}

func (s *Server) ConnectDropbox(ctx context.Context, _ api.ConnectDropboxRequestObject) (api.ConnectDropboxResponseObject, error) {
	if s.deps.Connector == nil {
		return api.ConnectDropboxdefaultJSONResponse{StatusCode: 503, Body: apiErr("not_configured", "Dropbox is not configured on this server.")}, nil
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	st := oauthState{UserID: currentUser(ctx).ID, Nonce: base64.RawURLEncoding.EncodeToString(nonce)}
	state, err := s.deps.Signer.Sign(st, oauthStateTTL)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(s.pkceVerifier(st.Nonce)))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	return api.ConnectDropbox200JSONResponse{Url: s.deps.Connector.AuthorizeURL(state, challenge)}, nil
}

func (s *Server) DropboxCallback(ctx context.Context, req api.DropboxCallbackRequestObject) (api.DropboxCallbackResponseObject, error) {
	redirect := func(result string) api.DropboxCallbackResponseObject {
		return api.DropboxCallback302Response{Headers: api.DropboxCallback302ResponseHeaders{
			Location: s.opts.FrontendURL + "/?" + url.Values{"dropbox": {result}}.Encode(),
		}}
	}
	p := req.Params
	if p.Error != nil {
		s.log.InfoContext(ctx, "dropbox authorization declined", "error", *p.Error)
		return redirect("denied"), nil
	}
	if s.deps.Connector == nil || p.Code == nil || p.State == nil {
		return redirect("error"), nil
	}
	var st oauthState
	if err := s.deps.Signer.Verify(*p.State, &st); err != nil {
		s.log.WarnContext(ctx, "dropbox callback with invalid state", "err", err)
		return redirect("error"), nil
	}
	res, err := s.deps.Connector.Exchange(ctx, *p.Code, s.pkceVerifier(st.Nonce))
	if err != nil {
		s.log.ErrorContext(ctx, "dropbox code exchange failed", "err", err, "user_id", st.UserID)
		return redirect("error"), nil
	}
	if _, err := s.deps.Accounts.Link(ctx, st.UserID, dropbox.Name, res); err != nil {
		s.log.ErrorContext(ctx, "store dropbox account", "err", err, "user_id", st.UserID)
		return redirect("error"), nil
	}
	s.log.InfoContext(ctx, "dropbox account linked", "user_id", st.UserID)
	s.deps.Notify()
	return redirect("connected"), nil
}

func (s *Server) GetProviderAccount(ctx context.Context, _ api.GetProviderAccountRequestObject) (api.GetProviderAccountResponseObject, error) {
	acct, err := s.deps.Accounts.ForUser(ctx, currentUser(ctx).ID)
	if errors.Is(err, provider.ErrNotLinked) {
		return api.GetProviderAccount200JSONResponse{Linked: false}, nil
	}
	if err != nil {
		return nil, err
	}
	status := api.ProviderAccountStatus(acct.Status)
	res := api.GetProviderAccount200JSONResponse{
		Linked:      true,
		Provider:    ptr(api.ProviderAccountProvider(acct.Provider)),
		DisplayName: &acct.DisplayName,
		LinkedAt:    &acct.CreatedAt,
		Status:      &status,
	}
	if acct.Status == provider.StatusActive {
		if sp, err := s.deps.Providers.For(acct.Account); err == nil {
			qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			used, total, err := sp.Quota(qctx, acct.Account)
			switch {
			case errors.Is(err, provider.ErrNeedsReauth):
				if err := s.deps.Accounts.MarkNeedsReauth(ctx, acct.ID); err != nil {
					return nil, err
				}
				status = api.NeedsReauth
			case err != nil:
				s.log.WarnContext(ctx, "quota lookup failed", "err", err)
			default:
				res.Quota = &api.Quota{UsedBytes: used, TotalBytes: total}
			}
		}
	}
	return res, nil
}

func (s *Server) UnlinkProviderAccount(ctx context.Context, _ api.UnlinkProviderAccountRequestObject) (api.UnlinkProviderAccountResponseObject, error) {
	userID := currentUser(ctx).ID
	acct, err := s.deps.Accounts.ForUser(ctx, userID)
	if errors.Is(err, provider.ErrNotLinked) {
		return api.UnlinkProviderAccount404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse(apiErr("not_linked", "No storage account is linked."))}, nil
	}
	if err != nil {
		return nil, err
	}
	if s.deps.Connector != nil {
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if err := s.deps.Connector.Revoke(rctx, acct.Account); err != nil {
			s.log.WarnContext(ctx, "revoke dropbox token failed; unlinking anyway", "err", err)
		}
		cancel()
	}
	if err := s.deps.Accounts.Unlink(ctx, userID); err != nil && !errors.Is(err, provider.ErrNotLinked) {
		return nil, err
	}
	return api.UnlinkProviderAccount204Response{}, nil
}

func ptr[T any](v T) *T { return &v }
