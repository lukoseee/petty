// Package dropbox is the Dropbox adapter: a small client for the Dropbox HTTP
// API (no SDK) implementing provider.StorageProvider and provider.Connector.
//
// The app is expected to use "App folder" access, so every path is relative
// to /Apps/<app name>/ in the user's Dropbox.
package dropbox

import (
	"bytes"
	"context"
	"crypto/sha256"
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

	"unicloud/internal/config"
	"unicloud/internal/provider"
)

// Name is the provider id stored in provider_accounts.provider.
const Name = "dropbox"

const (
	// SingleUploadLimit is the largest file sent with one files/upload call.
	SingleUploadLimit = 150 << 20
	// ChunkSize is the upload-session chunk size for larger files.
	ChunkSize = 8 << 20
	// temporaryLinkTTL is how long files/get_temporary_link links stay valid.
	temporaryLinkTTL = 4 * time.Hour
	// maxRateLimitWait is the longest Retry-After we sleep on inline; longer
	// waits are returned to the caller as a *provider.RateLimitError.
	maxRateLimitWait = 30 * time.Second
	maxAttempts      = 3
)

// Dropbox endpoints.
const (
	authorizeURL = "https://www.dropbox.com/oauth2/authorize"
	apiURL       = "https://api.dropboxapi.com"
	contentURL   = "https://content.dropboxapi.com"
)

// Client talks to Dropbox. It is safe for concurrent use.
type Client struct {
	app  config.OAuthApp
	http *http.Client
	now  func() time.Time

	// Files up to singleUploadLimit go in one files/upload call; larger ones
	// use an upload session in chunkSize pieces.
	singleUploadLimit int64
	chunkSize         int

	mu     sync.Mutex
	tokens map[[32]byte]*cachedToken // keyed by sha256(refresh token)
}

type cachedToken struct {
	mu        sync.Mutex // serializes refreshes for one account
	token     string
	expiresAt time.Time
}

var (
	_ provider.StorageProvider = (*Client)(nil)
	_ provider.Connector       = (*Client)(nil)
	_ provider.DeltaSource     = (*Client)(nil)
	_ provider.Downloader      = (*Client)(nil)
)

// New returns a client for the given Dropbox app.
func New(app config.OAuthApp) *Client {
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
		http:              hc,
		now:               time.Now,
		singleUploadLimit: SingleUploadLimit,
		chunkSize:         ChunkSize,
		tokens:            map[[32]byte]*cachedToken{},
	}
}

// ---------------------------------------------------------------------------
// OAuth (provider.Connector)

// AuthorizeURL builds the authorization-code + PKCE URL. token_access_type=offline
// asks Dropbox for a refresh token.
func (c *Client) AuthorizeURL(state, codeChallenge string) string {
	q := url.Values{
		"client_id":             {c.app.ClientID},
		"response_type":         {"code"},
		"redirect_uri":          {c.app.RedirectURI},
		"state":                 {state},
		"token_access_type":     {"offline"},
		"code_challenge":        {codeChallenge},
		"code_challenge_method": {"S256"},
	}
	return authorizeURL + "?" + q.Encode()
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	AccountID    string `json:"account_id"`
}

// Exchange trades the code for tokens and looks up the account's display name.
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
		return provider.LinkResult{}, errors.New("dropbox: token response has no refresh_token (is token_access_type=offline set?)")
	}
	c.storeToken(tok.RefreshToken, tok.AccessToken, tok.ExpiresIn)

	var acct struct {
		AccountID string `json:"account_id"`
		Name      struct {
			DisplayName string `json:"display_name"`
		} `json:"name"`
		Email string `json:"email"`
	}
	tmp := provider.Account{RefreshToken: tok.RefreshToken}
	if err := c.rpc(ctx, tmp, "/2/users/get_current_account", nil, &acct); err != nil {
		return provider.LinkResult{}, fmt.Errorf("dropbox: get_current_account: %w", err)
	}
	display := acct.Name.DisplayName
	if acct.Email != "" {
		display = fmt.Sprintf("%s (%s)", acct.Name.DisplayName, acct.Email)
	}
	id := acct.AccountID
	if id == "" {
		id = tok.AccountID
	}
	return provider.LinkResult{RefreshToken: tok.RefreshToken, ExternalAccountID: id, DisplayName: display}, nil
}

// Revoke invalidates the refresh token (and all access tokens derived from it).
func (c *Client) Revoke(ctx context.Context, account provider.Account) error {
	err := c.rpc(ctx, account, "/2/auth/token/revoke", nil, nil)
	c.forgetToken(account.RefreshToken)
	if errors.Is(err, provider.ErrNeedsReauth) {
		return nil // already unusable
	}
	return err
}

func (c *Client) tokenRequest(ctx context.Context, form url.Values) (tokenResponse, error) {
	form.Set("client_id", c.app.ClientID)
	form.Set("client_secret", c.app.ClientSecret)
	for attempt := 1; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL+"/oauth2/token", strings.NewReader(form.Encode()))
		if err != nil {
			return tokenResponse{}, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := c.http.Do(req)
		if err != nil {
			return tokenResponse{}, fmt.Errorf("dropbox: token request: %w", err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()

		switch resp.StatusCode {
		case http.StatusOK:
			var tok tokenResponse
			if err := json.Unmarshal(body, &tok); err != nil {
				return tokenResponse{}, fmt.Errorf("dropbox: decode token response: %w", err)
			}
			return tok, nil
		case http.StatusTooManyRequests:
			if err := c.waitRateLimit(ctx, resp, attempt); err != nil {
				return tokenResponse{}, err
			}
			continue
		case http.StatusBadRequest, http.StatusUnauthorized:
			var oe struct {
				Error       string `json:"error"`
				Description string `json:"error_description"`
			}
			_ = json.Unmarshal(body, &oe)
			// invalid_grant: refresh token revoked/expired or code already used.
			if oe.Error == "invalid_grant" {
				return tokenResponse{}, fmt.Errorf("%w: %s", provider.ErrNeedsReauth, oe.Description)
			}
			return tokenResponse{}, fmt.Errorf("dropbox: token request failed (%d): %s %s", resp.StatusCode, oe.Error, oe.Description)
		default:
			return tokenResponse{}, &APIError{Status: resp.StatusCode, Summary: strings.TrimSpace(string(body))}
		}
	}
}

// ---------------------------------------------------------------------------
// Access tokens

func tokenKey(refreshToken string) [32]byte { return sha256.Sum256([]byte(refreshToken)) }

func (c *Client) entry(refreshToken string) *cachedToken {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := tokenKey(refreshToken)
	e, ok := c.tokens[k]
	if !ok {
		e = &cachedToken{}
		c.tokens[k] = e
	}
	return e
}

func (c *Client) storeToken(refreshToken, accessToken string, expiresIn int64) {
	e := c.entry(refreshToken)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.token = accessToken
	e.expiresAt = c.now().Add(time.Duration(expiresIn) * time.Second)
}

func (c *Client) forgetToken(refreshToken string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.tokens, tokenKey(refreshToken))
}

// accessToken returns a cached access token, refreshing it when it is
// missing, about to expire, or known to be stale.
func (c *Client) accessToken(ctx context.Context, account provider.Account, stale string) (string, error) {
	if account.RefreshToken == "" {
		return "", provider.ErrNeedsReauth
	}
	e := c.entry(account.RefreshToken)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.token != "" && e.token != stale && c.now().Before(e.expiresAt.Add(-time.Minute)) {
		return e.token, nil
	}
	tok, err := c.tokenRequest(ctx, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {account.RefreshToken},
	})
	if err != nil {
		return "", err
	}
	e.token = tok.AccessToken
	e.expiresAt = c.now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	return e.token, nil
}

// ---------------------------------------------------------------------------
// Request plumbing

// APIError is a non-auth, non-rate-limit error response from Dropbox.
type APIError struct {
	Status  int
	Summary string // e.g. "path/not_found/.."
}

func (e *APIError) Error() string {
	return fmt.Sprintf("dropbox: HTTP %d: %s", e.Status, e.Summary)
}

// Retryable reports whether the failure is likely transient.
func (e *APIError) Retryable() bool { return e.Status >= 500 }

// buildFunc creates a fresh request for each attempt (bodies are re-read).
type buildFunc func(ctx context.Context, accessToken string) (*http.Request, error)

// do executes a request with auth, one refresh-and-retry on 401, and inline
// waits for short 429s. out (may be nil) receives the decoded JSON result, or
// the raw body if it is an *io.ReadCloser.
func (c *Client) do(ctx context.Context, account provider.Account, build buildFunc, out any) error {
	var stale string
	refreshed := false
	for attempt := 1; ; attempt++ {
		token, err := c.accessToken(ctx, account, stale)
		if err != nil {
			return err
		}
		req, err := build(ctx, token)
		if err != nil {
			return err
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return fmt.Errorf("dropbox: %s: %w", req.URL.Path, err)
		}

		switch resp.StatusCode {
		case http.StatusOK:
			if body, ok := out.(*io.ReadCloser); ok {
				*body = resp.Body // the caller streams and closes it
				return nil
			}
			defer func() { _ = resp.Body.Close() }()
			if out == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
				return nil
			}
			if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
				return fmt.Errorf("dropbox: decode %s: %w", req.URL.Path, err)
			}
			return nil

		case http.StatusUnauthorized:
			summary := readSummary(resp)
			// Token expired or was revoked: refresh once, then give up.
			if !refreshed && (strings.HasPrefix(summary, "expired_access_token") || strings.HasPrefix(summary, "invalid_access_token")) {
				refreshed, stale = true, token
				continue
			}
			c.forgetToken(account.RefreshToken)
			return fmt.Errorf("%w: %s", provider.ErrNeedsReauth, summary)

		case http.StatusTooManyRequests:
			err := c.waitRateLimit(ctx, resp, attempt)
			_ = resp.Body.Close()
			if err != nil {
				return err
			}

		default:
			summary := readSummary(resp)
			apiErr := &APIError{Status: resp.StatusCode, Summary: summary}
			if resp.StatusCode == http.StatusConflict && isNotFound(summary) {
				return fmt.Errorf("%w: %s", provider.ErrNotFound, summary)
			}
			if resp.StatusCode == http.StatusConflict && strings.HasPrefix(summary, "reset") {
				return fmt.Errorf("%w: %s", provider.ErrCursorReset, summary)
			}
			if resp.StatusCode == http.StatusConflict && strings.Contains(summary, "insufficient_space") {
				return fmt.Errorf("%w: %s", provider.ErrInsufficientSpace, summary)
			}
			if apiErr.Retryable() && attempt < maxAttempts {
				if err := sleep(ctx, time.Duration(attempt)*500*time.Millisecond); err != nil {
					return err
				}
				continue
			}
			return apiErr
		}
	}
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

func readSummary(resp *http.Response) string {
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var e struct {
		Summary string `json:"error_summary"`
	}
	if json.Unmarshal(body, &e) == nil && e.Summary != "" {
		return e.Summary
	}
	return strings.TrimSpace(string(body))
}

func isNotFound(summary string) bool {
	for _, p := range []string{"path/not_found", "path_lookup/not_found", "not_found"} {
		if strings.HasPrefix(summary, p) {
			return true
		}
	}
	return false
}

// rpc calls an RPC-style endpoint on the API host with a JSON body.
func (c *Client) rpc(ctx context.Context, account provider.Account, path string, args, out any) error {
	var body []byte
	if args != nil {
		var err error
		if body, err = json.Marshal(args); err != nil {
			return err
		}
	}
	return c.do(ctx, account, func(ctx context.Context, token string) (*http.Request, error) {
		var r io.Reader = http.NoBody
		if body != nil {
			r = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL+path, r)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		return req, nil
	}, out)
}

// content calls a content-upload endpoint: args go in the Dropbox-API-Arg
// header and body() supplies a fresh reader for each attempt.
func (c *Client) content(ctx context.Context, account provider.Account, path string, args any, body func() (io.Reader, int64, error), out any) error {
	argHeader, err := apiArg(args)
	if err != nil {
		return err
	}
	return c.do(ctx, account, func(ctx context.Context, token string) (*http.Request, error) {
		r, n, err := body()
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, contentURL+path, r)
		if err != nil {
			return nil, err
		}
		req.ContentLength = n
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Dropbox-API-Arg", argHeader)
		req.Header.Set("Content-Type", "application/octet-stream")
		return req, nil
	}, out)
}

// apiArg encodes the Dropbox-API-Arg header. HTTP headers must be ASCII, so
// non-ASCII characters are escaped as \uXXXX, as Dropbox requires.
func apiArg(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	var sb strings.Builder
	for _, r := range string(b) {
		if r < 0x80 {
			sb.WriteRune(r)
			continue
		}
		if r > 0xFFFF {
			r1, r2 := surrogates(r)
			fmt.Fprintf(&sb, `\u%04x\u%04x`, r1, r2)
			continue
		}
		fmt.Fprintf(&sb, `\u%04x`, r)
	}
	return sb.String(), nil
}

func surrogates(r rune) (rune, rune) {
	r -= 0x10000
	return 0xD800 + (r>>10)&0x3FF, 0xDC00 + r&0x3FF
}

// ---------------------------------------------------------------------------
// Files (provider.StorageProvider)

type fileMetadata struct {
	Tag  string `json:".tag"`
	ID   string `json:"id"`
	Size int64  `json:"size"`
}

type commitInfo struct {
	Path       string `json:"path"`
	Mode       string `json:"mode"`
	Autorename bool   `json:"autorename"`
	Mute       bool   `json:"mute"`
}

// Upload stores the file at name (inside the app folder). If a file of the
// same size already exists there (e.g. a previous attempt uploaded it but
// crashed before recording the id), its id is returned without re-uploading.
func (c *Client) Upload(ctx context.Context, account provider.Account, name string, r io.Reader, size int64) (string, error) {
	var meta fileMetadata
	err := c.rpc(ctx, account, "/2/files/get_metadata", map[string]string{"path": name}, &meta)
	switch {
	case err == nil && meta.Tag == "file" && meta.Size == size:
		return meta.ID, nil
	case err != nil && !errors.Is(err, provider.ErrNotFound):
		return "", err
	}

	commit := commitInfo{Path: name, Mode: "overwrite", Autorename: false, Mute: true}
	if size <= c.singleUploadLimit {
		return c.uploadSingle(ctx, account, commit, r, size)
	}
	return c.uploadSession(ctx, account, commit, r, size)
}

func (c *Client) uploadSingle(ctx context.Context, account provider.Account, commit commitInfo, r io.Reader, size int64) (string, error) {
	// Retries need to re-send the body: rewind if the reader supports it,
	// otherwise allow exactly one send.
	seeker, canSeek := r.(io.Seeker)
	sent := false
	var meta fileMetadata
	err := c.content(ctx, account, "/2/files/upload", commit, func() (io.Reader, int64, error) {
		if sent {
			if !canSeek {
				return nil, 0, errors.New("dropbox: cannot retry upload of a non-seekable reader")
			}
			if _, err := seeker.Seek(0, io.SeekStart); err != nil {
				return nil, 0, err
			}
		}
		sent = true
		return io.LimitReader(r, size), size, nil
	}, &meta)
	if err != nil {
		return "", err
	}
	if meta.Size != size {
		return "", fmt.Errorf("dropbox: uploaded size %d != expected %d", meta.Size, size)
	}
	return meta.ID, nil
}

// uploadSession uploads large files in ChunkSize pieces. Each chunk is held
// in memory, so any request can be retried safely.
func (c *Client) uploadSession(ctx context.Context, account provider.Account, commit commitInfo, r io.Reader, size int64) (string, error) {
	var start struct {
		SessionID string `json:"session_id"`
	}
	empty := func() (io.Reader, int64, error) { return bytes.NewReader(nil), 0, nil }
	if err := c.content(ctx, account, "/2/files/upload_session/start", map[string]bool{"close": false}, empty, &start); err != nil {
		return "", err
	}

	type cursor struct {
		SessionID string `json:"session_id"`
		Offset    int64  `json:"offset"`
	}
	buf := make([]byte, c.chunkSize)
	var offset int64
	for {
		n := min(int64(len(buf)), size-offset)
		if _, err := io.ReadFull(r, buf[:n]); err != nil {
			return "", fmt.Errorf("dropbox: read chunk at offset %d: %w", offset, err)
		}
		chunk := buf[:n]
		body := func() (io.Reader, int64, error) { return bytes.NewReader(chunk), int64(len(chunk)), nil }
		cur := cursor{SessionID: start.SessionID, Offset: offset}

		if offset+n == size {
			var meta fileMetadata
			args := map[string]any{"cursor": cur, "commit": commit}
			if err := c.content(ctx, account, "/2/files/upload_session/finish", args, body, &meta); err != nil {
				return "", err
			}
			if meta.Size != size {
				return "", fmt.Errorf("dropbox: uploaded size %d != expected %d", meta.Size, size)
			}
			return meta.ID, nil
		}
		args := map[string]any{"cursor": cur, "close": false}
		if err := c.content(ctx, account, "/2/files/upload_session/append_v2", args, body, nil); err != nil {
			return "", err
		}
		offset += n
	}
}

// TemporaryURL returns a direct link valid for about four hours.
func (c *Client) TemporaryURL(ctx context.Context, account provider.Account, remoteID string) (string, time.Time, error) {
	issued := c.now()
	var res struct {
		Link string `json:"link"`
	}
	if err := c.rpc(ctx, account, "/2/files/get_temporary_link", map[string]string{"path": remoteID}, &res); err != nil {
		return "", time.Time{}, err
	}
	// Report a slightly earlier expiry than Dropbox's so callers never hand out a dead link.
	return res.Link, issued.Add(temporaryLinkTTL - 5*time.Minute), nil
}

// Delete removes the file; a missing file counts as deleted.
func (c *Client) Delete(ctx context.Context, account provider.Account, remoteID string) error {
	err := c.rpc(ctx, account, "/2/files/delete_v2", map[string]string{"path": remoteID}, nil)
	if errors.Is(err, provider.ErrNotFound) {
		return nil
	}
	return err
}

// Quota returns used and allocated bytes.
func (c *Client) Quota(ctx context.Context, account provider.Account) (int64, int64, error) {
	var res struct {
		Used       int64 `json:"used"`
		Allocation struct {
			Tag       string `json:".tag"`
			Allocated int64  `json:"allocated"`
		} `json:"allocation"`
	}
	if err := c.rpc(ctx, account, "/2/users/get_space_usage", nil, &res); err != nil {
		return 0, 0, err
	}
	return res.Used, res.Allocation.Allocated, nil
}

// AccessLossClearsLibrary: deleting the app folder unlinks the app, and that
// looks like any other revoked token, so lost access is treated as the folder
// being gone (see provider.AccessLossClearsLibrary).
func (c *Client) AccessLossClearsLibrary() bool { return true }

// ---------------------------------------------------------------------------
// Changes (provider.DeltaSource)

type listFolderResult struct {
	Entries []struct {
		Tag         string `json:".tag"`
		ID          string `json:"id"`
		PathDisplay string `json:"path_display"`
		Size        int64  `json:"size"`
	} `json:"entries"`
	Cursor  string `json:"cursor"`
	HasMore bool   `json:"has_more"`
}

// Delta lists changes in the app folder. With no cursor it lists every file
// (files/list_folder); with one, what changed since (files/list_folder/continue).
// Folders are skipped.
func (c *Client) Delta(ctx context.Context, account provider.Account, cursor string) (provider.Delta, error) {
	var res listFolderResult
	var err error
	if cursor == "" {
		err = c.rpc(ctx, account, "/2/files/list_folder", map[string]any{"path": "", "recursive": true}, &res)
	} else {
		err = c.rpc(ctx, account, "/2/files/list_folder/continue", map[string]string{"cursor": cursor}, &res)
	}
	if err != nil {
		return provider.Delta{}, err
	}
	d := provider.Delta{Cursor: res.Cursor, HasMore: res.HasMore}
	for _, e := range res.Entries {
		switch e.Tag {
		case "file":
			d.Changes = append(d.Changes, provider.Change{Path: e.PathDisplay, RemoteID: e.ID, Size: e.Size})
		case "deleted":
			d.Changes = append(d.Changes, provider.Change{Path: e.PathDisplay, Deleted: true})
		}
	}
	return d, nil
}

// Download streams a file's content (files/download).
func (c *Client) Download(ctx context.Context, account provider.Account, remoteID string) (io.ReadCloser, error) {
	arg, err := apiArg(map[string]string{"path": remoteID})
	if err != nil {
		return nil, err
	}
	var body io.ReadCloser
	err = c.do(ctx, account, func(ctx context.Context, token string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, contentURL+"/2/files/download", http.NoBody)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Dropbox-API-Arg", arg)
		return req, nil
	}, &body)
	return body, err
}
