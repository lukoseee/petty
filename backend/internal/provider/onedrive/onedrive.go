// Package onedrive is the OneDrive adapter: a small client for Microsoft Graph
// (no SDK) implementing provider.StorageProvider and provider.Connector for
// personal Microsoft accounts.
//
// Files live in the app folder (special/approot, i.e. Apps/<app name>/ in the
// user's OneDrive); the client never reads or writes outside it. It still asks
// for Files.ReadWrite (the whole drive): since August 2026, apps newly
// consented with only Files.ReadWrite.AppFolder get 403 accessDenied on every
// drive call (onedrive-api-docs #1929, #1930), and Files.ReadWrite is the only
// reported workaround. It also allows reading the drive quota.
//
// Microsoft issues a new refresh token on every refresh. The client keeps the
// newest one per account and saves it through a provider.TokenStore, so the
// stored token never ages out (they last 90 days).
package onedrive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"unicloud/internal/config"
	"unicloud/internal/provider"
)

// Name is the provider id stored in provider_accounts.provider.
const Name = "onedrive"

const (
	// scopes: drive access (see the package comment), refresh tokens, and /me
	// for the account name.
	scopes = "offline_access User.Read Files.ReadWrite"
	// SingleUploadLimit is the largest file sent with one PUT; Microsoft
	// recommends upload sessions above 10 MiB.
	SingleUploadLimit = 10 << 20
	// ChunkSize is the upload-session fragment size. It must be a multiple of
	// 320 KiB; Microsoft recommends 5-10 MiB.
	ChunkSize = 32 * 320 << 10 // 10 MiB
	// downloadLinkTTL is how long we treat a download URL as valid. Microsoft
	// says they "might expire within minutes", so stay well under that.
	downloadLinkTTL = time.Minute
	// maxRateLimitWait is the longest Retry-After we sleep on inline; longer
	// waits are returned to the caller as a *provider.RateLimitError.
	maxRateLimitWait = 30 * time.Second
	maxAttempts      = 3
)

// Microsoft endpoints. "consumers" limits sign-in to personal accounts, the
// only ones the app folder permission supports.
const (
	loginURL = "https://login.microsoftonline.com/consumers/oauth2/v2.0"
	graphURL = "https://graph.microsoft.com/v1.0"
)

// Client talks to Microsoft Graph. It is safe for concurrent use.
type Client struct {
	app    config.OAuthApp
	tokens provider.TokenStore
	http   *http.Client
	now    func() time.Time

	// Endpoints and upload sizes; set from the constants above.
	loginURL, graphURL string
	singleUploadLimit  int64
	chunkSize          int

	mu       sync.Mutex
	accounts map[uuid.UUID]*accountTokens
}

// accountTokens is one account's token state. mu serializes refreshes.
type accountTokens struct {
	mu          sync.Mutex
	refresh     string // newest refresh token we hold
	seen        string // the stored token the caller last passed us
	access      string
	accessUntil time.Time
}

var (
	_ provider.StorageProvider = (*Client)(nil)
	_ provider.Connector       = (*Client)(nil)
)

// New returns a client for the given app registration. tokens receives the
// replacement refresh tokens Microsoft issues.
func New(app config.OAuthApp, tokens provider.TokenStore) *Client {
	// No overall timeout: uploads can be long. Requests carry contexts.
	hc := &http.Client{Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
	}}
	return &Client{
		app:               app,
		tokens:            tokens,
		http:              hc,
		now:               time.Now,
		loginURL:          loginURL,
		graphURL:          graphURL,
		singleUploadLimit: SingleUploadLimit,
		chunkSize:         ChunkSize,
		accounts:          map[uuid.UUID]*accountTokens{},
	}
}

// ---------------------------------------------------------------------------
// OAuth (provider.Connector)

// AuthorizeURL builds the consent URL. prompt=select_account lets the user
// pick (or add) a different account than the one signed in, for linking a
// second OneDrive.
func (c *Client) AuthorizeURL(state, codeChallenge string) string {
	q := url.Values{
		"client_id":             {c.app.ClientID},
		"response_type":         {"code"},
		"redirect_uri":          {c.app.RedirectURI},
		"response_mode":         {"query"},
		"scope":                 {scopes},
		"state":                 {state},
		"code_challenge":        {codeChallenge},
		"code_challenge_method": {"S256"},
		"prompt":                {"select_account"},
	}
	return c.loginURL + "/authorize?" + q.Encode()
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
}

// Exchange trades the code for tokens and looks up the account.
func (c *Client) Exchange(ctx context.Context, code, codeVerifier string) (provider.LinkResult, error) {
	tok, err := c.tokenRequest(ctx, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {c.app.RedirectURI},
		"code_verifier": {codeVerifier},
	})
	if err != nil {
		return provider.LinkResult{}, err
	}
	if tok.RefreshToken == "" {
		return provider.LinkResult{}, errors.New("onedrive: token response has no refresh_token (is offline_access requested?)")
	}
	var me struct {
		ID                string `json:"id"`
		DisplayName       string `json:"displayName"`
		UserPrincipalName string `json:"userPrincipalName"`
		Mail              string `json:"mail"`
	}
	if err := c.call(ctx, tok.AccessToken, http.MethodGet, c.graphURL+"/me?$select=id,displayName,userPrincipalName,mail", nil, "", &me); err != nil {
		return provider.LinkResult{}, fmt.Errorf("onedrive: get /me: %w", err)
	}
	display := me.DisplayName
	if email := cmpOr(me.Mail, me.UserPrincipalName); email != "" {
		display = strings.TrimSpace(fmt.Sprintf("%s (%s)", me.DisplayName, email))
	}
	return provider.LinkResult{RefreshToken: tok.RefreshToken, ExternalAccountID: me.ID, DisplayName: display}, nil
}

// Revoke is a no-op: Microsoft has no endpoint for an app to revoke a
// personal account's refresh token. Users remove access themselves at
// https://account.live.com/consent/Manage; the stored token is deleted on
// unlink either way.
func (c *Client) Revoke(context.Context, provider.Account) error { return nil }

func (c *Client) tokenRequest(ctx context.Context, form url.Values) (tokenResponse, error) {
	form.Set("client_id", c.app.ClientID)
	form.Set("client_secret", c.app.ClientSecret)
	form.Set("scope", scopes)
	for attempt := 1; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.loginURL+"/token", strings.NewReader(form.Encode()))
		if err != nil {
			return tokenResponse{}, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := c.http.Do(req)
		if err != nil {
			return tokenResponse{}, fmt.Errorf("onedrive: token request: %w", err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()

		switch {
		case resp.StatusCode == http.StatusOK:
			var tok tokenResponse
			if err := json.Unmarshal(body, &tok); err != nil {
				return tokenResponse{}, fmt.Errorf("onedrive: decode token response: %w", err)
			}
			return tok, nil
		case resp.StatusCode == http.StatusTooManyRequests:
			if err := c.waitRateLimit(ctx, resp, attempt); err != nil {
				return tokenResponse{}, err
			}
			continue
		case resp.StatusCode >= 500 && attempt < maxAttempts:
			if err := sleep(ctx, time.Duration(attempt)*500*time.Millisecond); err != nil {
				return tokenResponse{}, err
			}
			continue
		}
		var oe struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		_ = json.Unmarshal(body, &oe)
		// invalid_grant: refresh token revoked or expired, or code already
		// used. interaction_required: the user must sign in again.
		if oe.Error == "invalid_grant" || oe.Error == "interaction_required" {
			return tokenResponse{}, fmt.Errorf("%w: %s", provider.ErrNeedsReauth, oe.Description)
		}
		return tokenResponse{}, fmt.Errorf("onedrive: token request failed (%d): %s %s", resp.StatusCode, oe.Error, oe.Description)
	}
}

// ---------------------------------------------------------------------------
// Access tokens

func (c *Client) state(id uuid.UUID) *accountTokens {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.accounts[id]
	if !ok {
		s = &accountTokens{}
		c.accounts[id] = s
	}
	return s
}

// accessToken returns a cached access token, refreshing it when it is
// missing, about to expire, or known to be stale. A refresh also yields a new
// refresh token, which is saved before the access token is used.
func (c *Client) accessToken(ctx context.Context, account provider.Account, stale string) (string, error) {
	if account.RefreshToken == "" {
		return "", provider.ErrNeedsReauth
	}
	s := c.state(account.ID)
	s.mu.Lock()
	defer s.mu.Unlock()

	// The caller passes the stored token. If it changed since we last saw it
	// and is not our own newest one, the account was relinked (or another
	// process refreshed): start from it.
	if account.RefreshToken != s.seen {
		if account.RefreshToken != s.refresh {
			s.refresh, s.access = account.RefreshToken, ""
		}
		s.seen = account.RefreshToken
	}
	if s.access != "" && s.access != stale && c.now().Before(s.accessUntil.Add(-time.Minute)) {
		return s.access, nil
	}

	tok, err := c.tokenRequest(ctx, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {s.refresh},
	})
	if err != nil {
		return "", err
	}
	if tok.RefreshToken != "" && tok.RefreshToken != s.refresh {
		// Microsoft does not revoke the old token, so if saving fails the
		// stored one still works; refresh again next time and retry the save.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		err := c.tokens.SaveRefreshToken(sctx, account.ID, tok.RefreshToken)
		cancel()
		if err != nil {
			return "", fmt.Errorf("onedrive: save rotated refresh token: %w", err)
		}
		s.refresh = tok.RefreshToken
	}
	s.access = tok.AccessToken
	s.accessUntil = c.now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	return s.access, nil
}

func (c *Client) forgetAccess(id uuid.UUID) {
	s := c.state(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.access = ""
}

// ---------------------------------------------------------------------------
// Requests

// graphError is Microsoft Graph's error body.
type graphError struct {
	Error struct {
		Code       string      `json:"code"`
		Message    string      `json:"message"`
		InnerError *innerError `json:"innerError"`
	} `json:"error"`
}

type innerError struct {
	Code       string      `json:"code"`
	InnerError *innerError `json:"innerError"`
}

// APIError is a non-success Graph response we do not map to a provider error.
type APIError struct {
	Status int
	Code   string
	Msg    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("onedrive: HTTP %d: %s: %s", e.Status, e.Code, e.Msg)
}

// readError decodes an error response and maps it: 404/itemNotFound to
// ErrNotFound, 507/quotaLimitReached to ErrInsufficientSpace.
func readError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var ge graphError
	_ = json.Unmarshal(body, &ge)
	codes := []string{ge.Error.Code}
	for in := ge.Error.InnerError; in != nil; in = in.InnerError {
		codes = append(codes, in.Code)
	}
	has := func(code string) bool {
		for _, c := range codes {
			if strings.EqualFold(c, code) {
				return true
			}
		}
		return false
	}
	summary := fmt.Sprintf("%d %s", resp.StatusCode, strings.Join(codes, "/"))
	switch {
	case resp.StatusCode == http.StatusInsufficientStorage || has("quotaLimitReached"):
		return fmt.Errorf("%w: %s", provider.ErrInsufficientSpace, summary)
	case resp.StatusCode == http.StatusNotFound || has("itemNotFound"):
		return fmt.Errorf("%w: %s", provider.ErrNotFound, summary)
	}
	return &APIError{Status: resp.StatusCode, Code: ge.Error.Code, Msg: ge.Error.Message}
}

// bodyFunc creates a fresh request body for each attempt.
type bodyFunc func() (io.Reader, int64, error)

// do sends an authenticated Graph request with one refresh-and-retry on 401,
// inline waits for short 429/503 Retry-After, and retries on other 5xx.
func (c *Client) do(ctx context.Context, account provider.Account, method, u string, body bodyFunc, contentType string, out any) error {
	var stale string
	refreshed := false
	for attempt := 1; ; attempt++ {
		token, err := c.accessToken(ctx, account, stale)
		if err != nil {
			return err
		}
		resp, err := c.send(ctx, token, method, u, body, contentType)
		if err != nil {
			return err
		}
		switch {
		case resp.StatusCode == http.StatusUnauthorized:
			_ = drain(resp)
			if !refreshed {
				refreshed, stale = true, token
				continue
			}
			c.forgetAccess(account.ID)
			return fmt.Errorf("%w: access token rejected", provider.ErrNeedsReauth)
		case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable:
			err := c.waitRateLimit(ctx, resp, attempt)
			_ = drain(resp)
			if err != nil {
				return err
			}
			continue
		case resp.StatusCode >= 500 && resp.StatusCode != http.StatusInsufficientStorage && attempt < maxAttempts:
			_ = drain(resp)
			if err := sleep(ctx, time.Duration(attempt)*500*time.Millisecond); err != nil {
				return err
			}
			continue
		}
		return decode(resp, out)
	}
}

// call sends one request with a known access token (no refresh), for Exchange.
func (c *Client) call(ctx context.Context, token, method, u string, body bodyFunc, contentType string, out any) error {
	resp, err := c.send(ctx, token, method, u, body, contentType)
	if err != nil {
		return err
	}
	return decode(resp, out)
}

func (c *Client) send(ctx context.Context, token, method, u string, body bodyFunc, contentType string) (*http.Response, error) {
	var r io.Reader = http.NoBody
	var n int64
	if body != nil {
		var err error
		if r, n, err = body(); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, u, r)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.ContentLength = n
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("onedrive: %s %s: %w", method, req.URL.Path, err)
	}
	return resp, nil
}

func decode(resp *http.Response, out any) error {
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return readError(resp)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("onedrive: decode response: %w", err)
	}
	return nil
}

func drain(resp *http.Response) error {
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	return resp.Body.Close()
}

func jsonBody(v any) (bodyFunc, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return func() (io.Reader, int64, error) { return bytes.NewReader(b), int64(len(b)), nil }, nil
}

// waitRateLimit honours Retry-After. Short waits are slept inline (then the
// caller retries); long waits, or too many attempts, become a RateLimitError.
func (c *Client) waitRateLimit(ctx context.Context, resp *http.Response, attempt int) error {
	wait := time.Second
	if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	}
	if wait > maxRateLimitWait || attempt >= maxAttempts {
		return &provider.RateLimitError{RetryAfter: wait}
	}
	return sleep(ctx, wait)
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ---------------------------------------------------------------------------
// Files (provider.StorageProvider)

type driveItem struct {
	ID          string    `json:"id"`
	Size        int64     `json:"size"`
	File        *struct{} `json:"file"`
	DownloadURL string    `json:"@microsoft.graph.downloadUrl"`
}

// itemURL addresses a file in the app folder by name ("/x.jpg" or "x.jpg").
func (c *Client) itemURL(name string) string {
	return c.graphURL + "/me/drive/special/approot:/" + url.PathEscape(strings.TrimPrefix(name, "/")) + ":"
}

// Upload stores the file at name inside the app folder. If a file of the same
// size already exists there (e.g. a previous attempt uploaded it but crashed
// before recording the id), its id is returned without re-uploading.
func (c *Client) Upload(ctx context.Context, account provider.Account, name string, r io.Reader, size int64) (string, error) {
	var existing driveItem
	err := c.do(ctx, account, http.MethodGet, c.itemURL(name)+"?$select=id,size,file", nil, "", &existing)
	switch {
	case err == nil && existing.File != nil && existing.Size == size:
		return existing.ID, nil
	case err != nil && !errors.Is(err, provider.ErrNotFound):
		return "", err
	}
	if size <= c.singleUploadLimit {
		return c.uploadSingle(ctx, account, name, r, size)
	}
	return c.uploadSession(ctx, account, name, r, size)
}

func (c *Client) uploadSingle(ctx context.Context, account provider.Account, name string, r io.Reader, size int64) (string, error) {
	// Retries need to re-send the body: rewind if the reader supports it,
	// otherwise allow exactly one send.
	seeker, canSeek := r.(io.Seeker)
	sent := false
	body := func() (io.Reader, int64, error) {
		if sent {
			if !canSeek {
				return nil, 0, errors.New("onedrive: cannot retry upload of a non-seekable reader")
			}
			if _, err := seeker.Seek(0, io.SeekStart); err != nil {
				return nil, 0, err
			}
		}
		sent = true
		return io.LimitReader(r, size), size, nil
	}
	var item driveItem
	u := c.itemURL(name) + "/content?@microsoft.graph.conflictBehavior=replace"
	if err := c.do(ctx, account, http.MethodPut, u, body, "application/octet-stream", &item); err != nil {
		return "", err
	}
	if item.Size != size {
		return "", fmt.Errorf("onedrive: uploaded size %d != expected %d", item.Size, size)
	}
	return item.ID, nil
}

// uploadSession uploads large files in chunkSize fragments. Declaring the
// size up front makes OneDrive refuse a file that cannot fit (507) before any
// bytes are sent. Each fragment is held in memory, so it can be retried.
func (c *Client) uploadSession(ctx context.Context, account provider.Account, name string, r io.Reader, size int64) (string, error) {
	body, err := jsonBody(map[string]any{"item": map[string]any{
		"@microsoft.graph.conflictBehavior": "replace",
		"fileSize":                          size,
	}})
	if err != nil {
		return "", err
	}
	var session struct {
		UploadURL string `json:"uploadUrl"`
	}
	if err := c.do(ctx, account, http.MethodPost, c.itemURL(name)+"/createUploadSession", body, "application/json", &session); err != nil {
		return "", err
	}
	id, err := c.sendFragments(ctx, session.UploadURL, r, size)
	if err != nil {
		// Best effort: free the partial upload now rather than at expiry.
		if resp, derr := c.send(context.WithoutCancel(ctx), "", http.MethodDelete, session.UploadURL, nil, ""); derr == nil {
			_ = drain(resp)
		}
		return "", err
	}
	return id, nil
}

// sendFragments PUTs the file to a pre-authenticated upload URL. The URL must
// not get an Authorization header (Microsoft may answer 401 if it does).
func (c *Client) sendFragments(ctx context.Context, uploadURL string, r io.Reader, size int64) (string, error) {
	buf := make([]byte, c.chunkSize)
	var offset int64
	for offset < size {
		n := min(int64(len(buf)), size-offset)
		if _, err := io.ReadFull(r, buf[:n]); err != nil {
			return "", fmt.Errorf("onedrive: read chunk at offset %d: %w", offset, err)
		}
		chunk := buf[:n]
		var item driveItem
		var resp *http.Response
		for attempt := 1; ; attempt++ {
			req, err := http.NewRequestWithContext(ctx, http.MethodPut, uploadURL, bytes.NewReader(chunk))
			if err != nil {
				return "", err
			}
			req.ContentLength = n
			req.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, offset+n-1, size))
			if resp, err = c.http.Do(req); err != nil {
				return "", fmt.Errorf("onedrive: upload fragment at offset %d: %w", offset, err)
			}
			retryable := resp.StatusCode >= 500 && resp.StatusCode != http.StatusInsufficientStorage
			if !retryable || attempt >= maxAttempts {
				break
			}
			_ = drain(resp)
			if err := sleep(ctx, time.Duration(attempt)*500*time.Millisecond); err != nil {
				return "", err
			}
		}
		offset += n
		if offset < size {
			// 202 Accepted until the last fragment.
			if err := decode(resp, nil); err != nil {
				return "", err
			}
			continue
		}
		if err := decode(resp, &item); err != nil {
			return "", err
		}
		if item.Size != size {
			return "", fmt.Errorf("onedrive: uploaded size %d != expected %d", item.Size, size)
		}
		return item.ID, nil
	}
	return "", errors.New("onedrive: empty upload")
}

// TemporaryURL returns a pre-authenticated download link. Microsoft says
// these may expire within minutes, so the returned expiry is short.
func (c *Client) TemporaryURL(ctx context.Context, account provider.Account, remoteID string) (string, time.Time, error) {
	var item driveItem
	u := c.graphURL + "/me/drive/items/" + url.PathEscape(remoteID) + "?$select=id,@microsoft.graph.downloadUrl"
	if err := c.do(ctx, account, http.MethodGet, u, nil, "", &item); err != nil {
		return "", time.Time{}, err
	}
	if item.DownloadURL == "" {
		return "", time.Time{}, fmt.Errorf("%w: item has no download URL", provider.ErrNotFound)
	}
	return item.DownloadURL, c.now().Add(downloadLinkTTL), nil
}

// Delete removes the file. Deleting a missing file is not an error.
func (c *Client) Delete(ctx context.Context, account provider.Account, remoteID string) error {
	err := c.do(ctx, account, http.MethodDelete, c.graphURL+"/me/drive/items/"+url.PathEscape(remoteID), nil, "", nil)
	if errors.Is(err, provider.ErrNotFound) {
		return nil
	}
	return err
}

// Quota returns used and total bytes of the whole OneDrive (shared with other
// Microsoft services on personal accounts). If Microsoft refuses to read the
// drive (for an account linked when the app asked only for the app folder),
// the limit is reported as unknown (total 0) and uploads rely on OneDrive's 507.
func (c *Client) Quota(ctx context.Context, account provider.Account) (int64, int64, error) {
	var drive struct {
		Quota struct {
			Used  int64 `json:"used"`
			Total int64 `json:"total"`
		} `json:"quota"`
	}
	err := c.do(ctx, account, http.MethodGet, c.graphURL+"/me/drive?$select=quota", nil, "", &drive)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusForbidden {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	return drive.Quota.Used, drive.Quota.Total, nil
}
