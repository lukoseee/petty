// Package box is the Box adapter: a small client for the Box Content API
// (no SDK) implementing provider.StorageProvider, provider.Connector,
// provider.DeltaSource, provider.FolderStater and the download interfaces.
//
// Box has no app-only folder: the app sees the whole account (scope "Read and
// write all files and folders") and keeps originals in a "Petty" folder at
// the root, created on the first sync. An existing root folder of that name
// is used as is. Files added to it through Box itself are imported. Trashing
// the folder hides its photos until it is restored; deleting it permanently
// disconnects the account (provider.ErrFolderGone), as with Google Drive.
//
// Box refresh tokens are single use: every refresh returns a new one and
// invalidates the old. The client keeps the newest per account and saves it
// through a provider.TokenStore.
//
// Box's docs do not mention PKCE, so the code challenge is not sent: the
// exchange is authenticated with the client secret, which never leaves the
// server.
package box

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"petty/internal/config"
	"petty/internal/provider"
)

// Name is the provider id stored in provider_accounts.provider.
const Name = "box"

// FolderName is the folder at the root of the user's Box holding originals.
const FolderName = "Petty"

// legacyFolderName is the folder's name before the app was renamed; a folder
// found under it is renamed to FolderName.
const legacyFolderName = "Unicloud"

const (
	// SingleUploadLimit is the largest file sent in one request; Box takes up
	// to 50 MB that way and needs an upload session above it.
	SingleUploadLimit = 50 << 20
	// downloadLinkTTL is how long we treat a dl.boxcloud.com link as valid.
	// Box does not say ("not persistent"), so stay short.
	downloadLinkTTL = 2 * time.Minute
	// eventsLimit is the most events Box returns per page.
	eventsLimit = 500
	// maxRateLimitWait is the longest Retry-After we sleep on inline; longer
	// waits are returned to the caller as a *provider.RateLimitError.
	maxRateLimitWait = 30 * time.Second
	maxAttempts      = 3
	// commitAttempts bounds waiting for Box to assemble an upload session.
	commitAttempts = 10
)

// Box endpoints.
const (
	authorizeURL = "https://account.box.com/api/oauth2/authorize"
	apiURL       = "https://api.box.com"
	uploadURL    = "https://upload.box.com/api"
)

// Client talks to Box. It is safe for concurrent use.
type Client struct {
	app    config.OAuthApp
	tokens provider.TokenStore
	http   *http.Client
	// noRedirect returns a 302 as is, to hand out its download link.
	noRedirect *http.Client
	now        func() time.Time

	// Endpoints and upload sizes; set from the constants above.
	authURL, apiURL, uploadURL string
	singleUploadLimit          int64

	mu       sync.Mutex
	accounts map[uuid.UUID]*accountState
}

// accountState is one account's tokens and folder. mu serializes refreshes;
// folderMu serializes looking up or creating the folder.
type accountState struct {
	mu          sync.Mutex
	refresh     string // newest refresh token we hold
	seen        string // the stored token the caller last passed us
	unsaved     bool   // refresh could not be saved yet
	access      string
	accessUntil time.Time

	folderMu sync.Mutex
	folder   string // id of the Petty folder, once known
}

var (
	_ provider.StorageProvider = (*Client)(nil)
	_ provider.Connector       = (*Client)(nil)
	_ provider.DeltaSource     = (*Client)(nil)
	_ provider.Downloader      = (*Client)(nil)
	_ provider.RangeDownloader = (*Client)(nil)
	_ provider.FolderStater    = (*Client)(nil)
)

// New returns a client for the given Box app. tokens receives the
// replacement refresh tokens Box issues on every refresh.
func New(app config.OAuthApp, tokens provider.TokenStore) *Client {
	// No overall timeout: uploads can be long. Requests carry contexts.
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
	}
	return &Client{
		app:    app,
		tokens: tokens,
		http:   &http.Client{Transport: tr},
		noRedirect: &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		now:               time.Now,
		authURL:           authorizeURL,
		apiURL:            apiURL,
		uploadURL:         uploadURL,
		singleUploadLimit: SingleUploadLimit,
		accounts:          map[uuid.UUID]*accountState{},
	}
}

// ---------------------------------------------------------------------------
// OAuth (provider.Connector)

// AuthorizeURL builds the consent URL. The scopes are the ones enabled for
// the app in the Box developer console.
func (c *Client) AuthorizeURL(state, _ string) string {
	q := url.Values{
		"client_id":     {c.app.ClientID},
		"response_type": {"code"},
		"redirect_uri":  {c.app.RedirectURI},
		"state":         {state},
	}
	return c.authURL + "?" + q.Encode()
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
}

// Exchange trades the code for tokens and looks up the account.
func (c *Client) Exchange(ctx context.Context, code, _ string) (provider.LinkResult, error) {
	tok, err := c.tokenRequest(ctx, url.Values{
		"grant_type":   {"authorization_code"},
		"code":         {code},
		"redirect_uri": {c.app.RedirectURI},
	})
	if err != nil {
		return provider.LinkResult{}, err
	}
	if tok.RefreshToken == "" {
		return provider.LinkResult{}, errors.New("box: token response has no refresh_token")
	}
	var me struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Login string `json:"login"`
	}
	resp, err := c.send(ctx, c.http, tok.AccessToken, request{method: http.MethodGet, url: c.apiURL + "/2.0/users/me?fields=id,name,login"})
	if err == nil {
		_, err = decode(resp, &me)
	}
	if err != nil {
		return provider.LinkResult{}, fmt.Errorf("box: get users/me: %w", err)
	}
	display := me.Name
	if me.Login != "" {
		display = strings.TrimSpace(fmt.Sprintf("%s (%s)", me.Name, me.Login))
	}
	return provider.LinkResult{RefreshToken: tok.RefreshToken, ExternalAccountID: me.ID, DisplayName: display}, nil
}

// Revoke invalidates the account's tokens (revoking the refresh token also
// ends the access tokens issued from it).
func (c *Client) Revoke(ctx context.Context, account provider.Account) error {
	s := c.state(account.ID)
	s.mu.Lock()
	token := account.RefreshToken
	if s.refresh != "" && account.RefreshToken == s.seen {
		token = s.refresh // rotated since it was stored
	}
	s.refresh, s.seen, s.access, s.unsaved = "", "", "", false
	s.mu.Unlock()
	if token == "" {
		return nil
	}
	form := url.Values{"client_id": {c.app.ClientID}, "client_secret": {c.app.ClientSecret}, "token": {token}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiURL+"/oauth2/revoke", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("box: revoke: %w", err)
	}
	_ = drain(resp)
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusBadRequest { // 400: already invalid
		return fmt.Errorf("box: revoke: HTTP %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) tokenRequest(ctx context.Context, form url.Values) (tokenResponse, error) {
	form.Set("client_id", c.app.ClientID)
	form.Set("client_secret", c.app.ClientSecret)
	for attempt := 1; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiURL+"/oauth2/token", strings.NewReader(form.Encode()))
		if err != nil {
			return tokenResponse{}, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := c.http.Do(req)
		if err != nil {
			return tokenResponse{}, fmt.Errorf("box: token request: %w", err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()

		switch {
		case resp.StatusCode == http.StatusOK:
			var tok tokenResponse
			if err := json.Unmarshal(body, &tok); err != nil {
				return tokenResponse{}, fmt.Errorf("box: decode token response: %w", err)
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
		// invalid_grant: refresh token expired (60 days unused), already
		// used, or revoked; or the code was already used.
		if oe.Error == "invalid_grant" {
			return tokenResponse{}, fmt.Errorf("%w: %s", provider.ErrNeedsReauth, oe.Description)
		}
		return tokenResponse{}, fmt.Errorf("box: token request failed (%d): %s %s", resp.StatusCode, oe.Error, oe.Description)
	}
}

// ---------------------------------------------------------------------------
// Access tokens

func (c *Client) state(id uuid.UUID) *accountState {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.accounts[id]
	if !ok {
		s = &accountState{}
		c.accounts[id] = s
	}
	return s
}

// accessToken returns a cached access token, refreshing it when it is
// missing, about to expire, or known to be stale. A refresh invalidates the
// old refresh token, so the new one is kept in memory even if saving it
// fails, and saving is retried on the next call.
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
			s.refresh, s.access, s.unsaved = account.RefreshToken, "", false
		}
		s.seen = account.RefreshToken
	}
	if s.unsaved {
		if err := c.saveRefresh(ctx, account.ID, s.refresh); err != nil {
			return "", err
		}
		s.unsaved = false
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
	s.access = tok.AccessToken
	s.accessUntil = c.now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	if tok.RefreshToken != "" && tok.RefreshToken != s.refresh {
		s.refresh = tok.RefreshToken
		if err := c.saveRefresh(ctx, account.ID, tok.RefreshToken); err != nil {
			s.unsaved = true
			return "", err
		}
	}
	return s.access, nil
}

func (c *Client) saveRefresh(ctx context.Context, id uuid.UUID, token string) error {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := c.tokens.SaveRefreshToken(sctx, id, token); err != nil {
		return fmt.Errorf("box: save rotated refresh token: %w", err)
	}
	return nil
}

func (c *Client) forgetAccess(id uuid.UUID) {
	s := c.state(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.access = ""
}

// ---------------------------------------------------------------------------
// Requests

// APIError is a non-success Box response we do not map to a provider error.
type APIError struct {
	Status  int
	Code    string
	Message string
	// Conflicts is context_info.conflicts of a 409 (one item or a list).
	Conflicts json.RawMessage
}

func (e *APIError) Error() string {
	return fmt.Sprintf("box: HTTP %d: %s: %s", e.Status, e.Code, e.Message)
}

// conflictID returns the id of the item a 409 item_name_in_use names.
func (e *APIError) conflictID() string {
	var one struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(e.Conflicts, &one) == nil && one.ID != "" {
		return one.ID
	}
	var many []struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(e.Conflicts, &many) == nil && len(many) > 0 {
		return many[0].ID
	}
	return ""
}

// readError decodes a Box error and maps it: 404 to ErrNotFound, a full
// account or a file over the account's size limit to ErrInsufficientSpace
// (the file does not fit in this account; another may take it).
func readError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var be struct {
		Code        string `json:"code"`
		Message     string `json:"message"`
		ContextInfo struct {
			Conflicts json.RawMessage `json:"conflicts"`
		} `json:"context_info"`
	}
	_ = json.Unmarshal(body, &be)
	summary := fmt.Sprintf("%d %s", resp.StatusCode, be.Code)
	switch {
	case be.Code == "storage_limit_exceeded" || be.Code == "file_size_limit_exceeded" ||
		resp.StatusCode == http.StatusRequestEntityTooLarge:
		return fmt.Errorf("%w: %s", provider.ErrInsufficientSpace, summary)
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%w: %s", provider.ErrNotFound, summary)
	}
	return &APIError{Status: resp.StatusCode, Code: be.Code, Message: be.Message, Conflicts: be.ContextInfo.Conflicts}
}

// bodyFunc creates a fresh request body for each attempt.
type bodyFunc func() (io.Reader, int64, error)

type request struct {
	method, url string
	body        bodyFunc
	contentType string
	header      http.Header
	// noRedirect: return a redirect instead of following it.
	noRedirect bool
}

// result is a successful response's status and headers. With raw set, Body
// is the unread body and the caller closes it.
type result struct {
	Status int
	Header http.Header
	Body   io.ReadCloser
}

// do sends an authenticated request with one refresh-and-retry on 401,
// inline waits for short 429 Retry-After, and retries on 5xx. out (may be
// nil) receives the decoded JSON of a 2xx response; with raw, the body is
// handed over in the result instead.
func (c *Client) do(ctx context.Context, account provider.Account, r request, out any, raw bool) (result, error) {
	var stale string
	refreshed := false
	hc := c.http
	if r.noRedirect {
		hc = c.noRedirect
	}
	for attempt := 1; ; attempt++ {
		token, err := c.accessToken(ctx, account, stale)
		if err != nil {
			return result{}, err
		}
		resp, err := c.send(ctx, hc, token, r)
		if err != nil {
			return result{}, err
		}
		switch {
		case resp.StatusCode == http.StatusUnauthorized:
			_ = drain(resp)
			if !refreshed {
				refreshed, stale = true, token
				continue
			}
			c.forgetAccess(account.ID)
			return result{}, fmt.Errorf("%w: access token rejected", provider.ErrNeedsReauth)
		case resp.StatusCode == http.StatusTooManyRequests:
			err := c.waitRateLimit(ctx, resp, attempt)
			_ = drain(resp)
			if err != nil {
				return result{}, err
			}
			continue
		case resp.StatusCode >= 500 && attempt < maxAttempts:
			_ = drain(resp)
			if err := sleep(ctx, time.Duration(attempt)*500*time.Millisecond); err != nil {
				return result{}, err
			}
			continue
		}
		if raw && resp.StatusCode >= 200 && resp.StatusCode < 400 {
			return result{Status: resp.StatusCode, Header: resp.Header, Body: resp.Body}, nil
		}
		return decode(resp, out)
	}
}

func (c *Client) send(ctx context.Context, hc *http.Client, token string, r request) (*http.Response, error) {
	var body io.Reader = http.NoBody
	var n int64
	if r.body != nil {
		var err error
		if body, n, err = r.body(); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, r.method, r.url, body)
	if err != nil {
		return nil, err
	}
	for k, v := range r.header {
		req.Header[k] = v
	}
	if r.body != nil {
		req.ContentLength = n
		req.Header.Set("Content-Type", r.contentType)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("box: %s %s: %w", r.method, req.URL.Path, err)
	}
	return resp, nil
}

// decode reads a response into out (JSON). Redirects count as success (the
// caller reads Location).
func decode(resp *http.Response, out any) (result, error) {
	defer func() { _ = resp.Body.Close() }()
	res := result{Status: resp.StatusCode, Header: resp.Header}
	if resp.StatusCode < 200 || resp.StatusCode > 399 {
		return res, readError(resp)
	}
	if out == nil || resp.StatusCode == http.StatusNoContent || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return res, nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil && !errors.Is(err, io.EOF) { // EOF: empty body (a 202)
		return res, fmt.Errorf("box: decode response: %w", err)
	}
	return res, nil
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
	wait := retryAfter(resp, time.Second)
	if wait > maxRateLimitWait || attempt >= maxAttempts {
		return &provider.RateLimitError{RetryAfter: wait}
	}
	return sleep(ctx, wait)
}

func retryAfter(resp *http.Response, def time.Duration) time.Duration {
	if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s >= 0 {
		return time.Duration(s) * time.Second
	}
	return def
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

// ---------------------------------------------------------------------------
// The Petty folder

// folderID returns the Petty folder's id, creating the folder if needed.
func (c *Client) folderID(ctx context.Context, account provider.Account) (string, error) {
	st := c.state(account.ID)
	st.folderMu.Lock()
	defer st.folderMu.Unlock()
	id, err := c.findFolder(ctx, account)
	if err != nil || id != "" {
		return id, err
	}
	body, err := jsonBody(map[string]any{"name": FolderName, "parent": map[string]string{"id": "0"}})
	if err != nil {
		return "", err
	}
	var created struct {
		ID string `json:"id"`
	}
	_, err = c.do(ctx, account, request{method: http.MethodPost, url: c.apiURL + "/2.0/folders?fields=id", body: body, contentType: "application/json"}, &created, false)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Code == "item_name_in_use" && apiErr.conflictID() != "" {
		created.ID, err = apiErr.conflictID(), nil // made meanwhile, e.g. by another process
	}
	if err != nil {
		return "", fmt.Errorf("box: create folder: %w", err)
	}
	c.setFolder(account, created.ID)
	return created.ID, nil
}

// findFolder returns the Petty folder's id, or "" if there is none at the
// root (never created, or trashed/deleted). It does not create one.
func (c *Client) findFolder(ctx context.Context, account provider.Account) (string, error) {
	s := c.state(account.ID)
	s.mu.Lock()
	id := s.folder
	s.mu.Unlock()
	if id != "" {
		return id, nil
	}
	marker, legacy := "", ""
	for {
		u := c.apiURL + "/2.0/folders/0/items?fields=id,name,type&usemarker=true&limit=1000"
		if marker != "" {
			u += "&marker=" + url.QueryEscape(marker)
		}
		var page struct {
			Entries []struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"entries"`
			NextMarker string `json:"next_marker"`
		}
		if _, err := c.do(ctx, account, request{method: http.MethodGet, url: u}, &page, false); err != nil {
			return "", err
		}
		for _, e := range page.Entries {
			// Box names are unique per folder, ignoring case.
			if e.Type == "folder" && strings.EqualFold(e.Name, FolderName) {
				c.setFolder(account, e.ID)
				return e.ID, nil
			}
			if e.Type == "folder" && strings.EqualFold(e.Name, legacyFolderName) && legacy == "" {
				legacy = e.ID
			}
		}
		if marker = page.NextMarker; marker == "" {
			break
		}
	}
	if legacy == "" {
		return "", nil
	}
	// Made before the rename: give it the new name and keep using it.
	body, err := jsonBody(map[string]string{"name": FolderName})
	if err != nil {
		return "", err
	}
	if _, err := c.do(ctx, account, request{method: http.MethodPut, url: c.apiURL + "/2.0/folders/" + url.PathEscape(legacy) + "?fields=id", body: body, contentType: "application/json"}, nil, false); err != nil {
		return "", fmt.Errorf("box: rename folder: %w", err)
	}
	c.setFolder(account, legacy)
	return legacy, nil
}

func (c *Client) setFolder(account provider.Account, id string) {
	s := c.state(account.ID)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.folder = id
}

func (c *Client) forgetFolder(account provider.Account) { c.setFolder(account, "") }

// liveFolderID returns the folder to upload into: ErrFolderTrashed while it
// is in the trash, ErrFolderGone once it is permanently deleted.
func (c *Client) liveFolderID(ctx context.Context, account provider.Account) (string, error) {
	id, err := c.folderID(ctx, account)
	if err != nil {
		return "", err
	}
	switch state, err := c.folderState(ctx, account, id); {
	case err != nil:
		return "", err
	case state == provider.FolderTrashed:
		return "", provider.ErrFolderTrashed
	case state == provider.FolderGone:
		c.forgetFolder(account)
		return "", provider.ErrFolderGone
	}
	return id, nil
}

// folderState looks the folder up, then in the trash: a trashed folder may
// be reported as missing by the plain lookup.
func (c *Client) folderState(ctx context.Context, account provider.Account, id string) (provider.FolderState, error) {
	var f struct {
		ItemStatus string `json:"item_status"`
	}
	_, err := c.do(ctx, account, request{method: http.MethodGet, url: c.apiURL + "/2.0/folders/" + url.PathEscape(id) + "?fields=id,item_status"}, &f, false)
	switch {
	case err == nil && f.ItemStatus == "trashed":
		return provider.FolderTrashed, nil
	case err == nil && f.ItemStatus == "deleted":
		return provider.FolderGone, nil
	case err == nil:
		return provider.FolderPresent, nil
	case !errors.Is(err, provider.ErrNotFound):
		return provider.FolderPresent, err
	}
	_, err = c.do(ctx, account, request{method: http.MethodGet, url: c.apiURL + "/2.0/folders/" + url.PathEscape(id) + "/trash?fields=id,item_status"}, &f, false)
	switch {
	case errors.Is(err, provider.ErrNotFound) || (err == nil && f.ItemStatus == "deleted"):
		return provider.FolderGone, nil
	case err != nil:
		return provider.FolderPresent, err
	}
	return provider.FolderTrashed, nil
}

// FolderState reports where the folder recorded in cursor is
// (provider.FolderStater). Without one (not synced yet) it is present.
func (c *Client) FolderState(ctx context.Context, account provider.Account, cursor string) (provider.FolderState, error) {
	folder, _, ok := strings.Cut(cursor, "|")
	if !ok || folder == "" {
		return provider.FolderPresent, nil
	}
	state, err := c.folderState(ctx, account, folder)
	if state == provider.FolderGone {
		c.forgetFolder(account) // reconnecting creates a new one
	}
	return state, err
}

// ---------------------------------------------------------------------------
// Files (provider.StorageProvider)

type boxFile struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	ItemStatus string `json:"item_status"`
	Parent     *struct {
		ID string `json:"id"`
	} `json:"parent"`
}

type fileList struct {
	Entries []boxFile `json:"entries"`
}

// Upload stores the file in the Petty folder. If a file of that name and
// size is already there (a previous attempt uploaded it but crashed before
// recording the id), its id is returned without re-uploading; one of another
// size is replaced.
func (c *Client) Upload(ctx context.Context, account provider.Account, name string, r io.Reader, size int64) (string, error) {
	folder, err := c.liveFolderID(ctx, account)
	if err != nil {
		return "", err
	}
	name = strings.TrimPrefix(name, "/")
	for retried := false; ; retried = true {
		var id string
		if size <= c.singleUploadLimit {
			id, err = c.uploadSingle(ctx, account, folder, name, r, size)
		} else {
			id, err = c.uploadSession(ctx, account, folder, name, r, size)
		}
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Code != "item_name_in_use" || apiErr.conflictID() == "" || retried {
			return id, err
		}
		existing := apiErr.conflictID()
		var f boxFile
		if _, err := c.do(ctx, account, request{method: http.MethodGet, url: c.fileURL(existing) + "?fields=id,size"}, &f, false); err != nil {
			return "", err
		}
		if f.Size == size {
			return existing, nil
		}
		if err := c.Delete(ctx, account, existing); err != nil {
			return "", err
		}
		if err := rewind(r); err != nil {
			return "", err
		}
	}
}

func (c *Client) fileURL(id string) string { return c.apiURL + "/2.0/files/" + url.PathEscape(id) }

// rewind seeks r back to the start for another attempt.
func rewind(r io.Reader) error {
	seeker, ok := r.(io.Seeker)
	if !ok {
		return errors.New("box: cannot retry upload of a non-seekable reader")
	}
	_, err := seeker.Seek(0, io.SeekStart)
	return err
}

// uploadSingle sends the file in one multipart request: the attributes part
// must come before the file part.
func (c *Client) uploadSingle(ctx context.Context, account provider.Account, folder, name string, r io.Reader, size int64) (string, error) {
	attrs, err := json.Marshal(map[string]any{"name": name, "parent": map[string]string{"id": folder}})
	if err != nil {
		return "", err
	}
	var head bytes.Buffer
	mw := multipart.NewWriter(&head)
	if err := mw.WriteField("attributes", string(attrs)); err != nil {
		return "", err
	}
	h := textproto.MIMEHeader{}
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, name))
	h.Set("Content-Type", "application/octet-stream")
	if _, err := mw.CreatePart(h); err != nil {
		return "", err
	}
	prefix := bytes.Clone(head.Bytes())
	head.Reset()
	if err := mw.Close(); err != nil {
		return "", err
	}
	suffix := bytes.Clone(head.Bytes())

	// Retries need to re-send the body: rewind if the reader supports it,
	// otherwise allow exactly one send.
	sent := false
	body := func() (io.Reader, int64, error) {
		if sent {
			if err := rewind(r); err != nil {
				return nil, 0, err
			}
		}
		sent = true
		return io.MultiReader(bytes.NewReader(prefix), io.LimitReader(r, size), bytes.NewReader(suffix)),
			int64(len(prefix)) + size + int64(len(suffix)), nil
	}
	var out fileList
	if _, err := c.do(ctx, account, request{
		method: http.MethodPost, url: c.uploadURL + "/2.0/files/content?fields=id,size",
		body: body, contentType: mw.FormDataContentType(),
	}, &out, false); err != nil {
		return "", err
	}
	return uploaded(out, size)
}

func uploaded(out fileList, size int64) (string, error) {
	if len(out.Entries) == 0 {
		return "", errors.New("box: upload returned no file")
	}
	if f := out.Entries[0]; f.Size != size {
		return "", fmt.Errorf("box: uploaded size %d != expected %d", f.Size, size)
	}
	return out.Entries[0].ID, nil
}

// uploadSession uploads large files in the part size Box chooses. Declaring
// the size up front makes Box refuse a file that cannot fit before any bytes
// are sent. Each part is held in memory, so it can be retried.
func (c *Client) uploadSession(ctx context.Context, account provider.Account, folder, name string, r io.Reader, size int64) (string, error) {
	body, err := jsonBody(map[string]any{"folder_id": folder, "file_size": size, "file_name": name})
	if err != nil {
		return "", err
	}
	var session struct {
		ID       string `json:"id"`
		PartSize int64  `json:"part_size"`
	}
	if _, err := c.do(ctx, account, request{method: http.MethodPost, url: c.uploadURL + "/2.0/files/upload_sessions", body: body, contentType: "application/json"}, &session, false); err != nil {
		return "", err
	}
	if session.PartSize <= 0 {
		return "", errors.New("box: upload session has no part size")
	}
	sessionURL := c.uploadURL + "/2.0/files/upload_sessions/" + url.PathEscape(session.ID)
	id, err := c.sendParts(ctx, account, sessionURL, session.PartSize, r, size)
	if err != nil {
		// Best effort: free the partial upload now rather than at expiry.
		_, _ = c.do(context.WithoutCancel(ctx), account, request{method: http.MethodDelete, url: sessionURL}, nil, false)
		return "", err
	}
	return id, nil
}

func (c *Client) sendParts(ctx context.Context, account provider.Account, sessionURL string, partSize int64, r io.Reader, size int64) (string, error) {
	whole := sha1.New()
	buf := make([]byte, partSize)
	var parts []json.RawMessage
	for offset := int64(0); offset < size; {
		n := min(partSize, size-offset)
		if _, err := io.ReadFull(r, buf[:n]); err != nil {
			return "", fmt.Errorf("box: read part at offset %d: %w", offset, err)
		}
		chunk := buf[:n]
		whole.Write(chunk)
		sum := sha1.Sum(chunk)
		var out struct {
			Part json.RawMessage `json:"part"`
		}
		_, err := c.do(ctx, account, request{
			method: http.MethodPut, url: sessionURL,
			body:        func() (io.Reader, int64, error) { return bytes.NewReader(chunk), n, nil },
			contentType: "application/octet-stream",
			header: http.Header{
				"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", offset, offset+n-1, size)},
				"Digest":        {"sha=" + base64.StdEncoding.EncodeToString(sum[:])},
			},
		}, &out, false)
		if err != nil {
			return "", err
		}
		parts = append(parts, out.Part)
		offset += n
	}
	body, err := jsonBody(map[string]any{"parts": parts})
	if err != nil {
		return "", err
	}
	digest := "sha=" + base64.StdEncoding.EncodeToString(whole.Sum(nil))
	for attempt := 1; ; attempt++ {
		var out fileList
		res, err := c.do(ctx, account, request{
			method: http.MethodPost, url: sessionURL + "/commit",
			body: body, contentType: "application/json", header: http.Header{"Digest": {digest}},
		}, &out, false)
		if err != nil {
			return "", err
		}
		if res.Status != http.StatusAccepted {
			return uploaded(out, size)
		}
		// 202: Box is still assembling the parts.
		if attempt >= commitAttempts {
			return "", errors.New("box: upload session not committed in time")
		}
		if err := sleep(ctx, min(retryAfter(&http.Response{Header: res.Header}, time.Second), maxRateLimitWait)); err != nil {
			return "", err
		}
	}
}

// TemporaryURL returns the short-lived dl.boxcloud.com link /content
// redirects to. While Box is still processing a new upload (202) there is
// none yet, so the original is streamed instead (provider.ErrNoDirectLink).
func (c *Client) TemporaryURL(ctx context.Context, account provider.Account, remoteID string) (string, time.Time, error) {
	res, err := c.do(ctx, account, request{method: http.MethodGet, url: c.fileURL(remoteID) + "/content", noRedirect: true}, nil, true)
	if err != nil {
		return "", time.Time{}, err
	}
	_ = res.Body.Close()
	loc := res.Header.Get("Location")
	if res.Status/100 != 3 || loc == "" {
		return "", time.Time{}, provider.ErrNoDirectLink
	}
	return loc, c.now().Add(downloadLinkTTL), nil
}

// DownloadRange streams a file, following the redirect to its download link
// (the HTTP client drops the Authorization header there, as the host changes,
// and keeps Range).
func (c *Client) DownloadRange(ctx context.Context, account provider.Account, remoteID, rangeHeader string) (provider.Content, error) {
	var h http.Header
	if rangeHeader != "" {
		h = http.Header{"Range": {rangeHeader}}
	}
	res, err := c.do(ctx, account, request{method: http.MethodGet, url: c.fileURL(remoteID) + "/content", header: h}, nil, true)
	if err != nil {
		return provider.Content{}, err
	}
	if res.Status == http.StatusAccepted {
		_ = res.Body.Close()
		return provider.Content{}, &provider.RateLimitError{RetryAfter: retryAfter(&http.Response{Header: res.Header}, 5*time.Second)}
	}
	length := int64(-1)
	if n, err := strconv.ParseInt(res.Header.Get("Content-Length"), 10, 64); err == nil {
		length = n
	}
	return provider.Content{Body: res.Body, Status: res.Status, ContentLength: length, ContentRange: res.Header.Get("Content-Range")}, nil
}

// Download streams the whole file (for importing changes).
func (c *Client) Download(ctx context.Context, account provider.Account, remoteID string) (io.ReadCloser, error) {
	content, err := c.DownloadRange(ctx, account, remoteID, "")
	return content.Body, err
}

// Delete moves the file to the Box trash. A missing file is not an error.
func (c *Client) Delete(ctx context.Context, account provider.Account, remoteID string) error {
	_, err := c.do(ctx, account, request{method: http.MethodDelete, url: c.fileURL(remoteID)}, nil, false)
	if errors.Is(err, provider.ErrNotFound) {
		return nil
	}
	return err
}

// Quota returns used and total bytes of the Box account.
func (c *Client) Quota(ctx context.Context, account provider.Account) (int64, int64, error) {
	var me struct {
		SpaceAmount int64 `json:"space_amount"`
		SpaceUsed   int64 `json:"space_used"`
	}
	if _, err := c.do(ctx, account, request{method: http.MethodGet, url: c.apiURL + "/2.0/users/me?fields=space_amount,space_used"}, &me, false); err != nil {
		return 0, 0, err
	}
	return me.SpaceUsed, max(me.SpaceAmount, 0), nil
}

// ---------------------------------------------------------------------------
// Changes (provider.DeltaSource)

// Delta lists changes to files directly in the Petty folder. The cursor is
// "<folder id>|<event stream position>": the folder id lets FolderState find
// the folder after a restart, the sync worker checks it before calling Delta.
//
// The first call (cursor "") takes the current stream position, creates the
// folder if needed, then lists it. Later calls read the "changes" event
// stream. Box may repeat events or deliver them out of order, so a page's
// events only say which files changed: each is then looked up, and is an
// addition if it is now in the folder, otherwise (trashed, deleted, moved
// out) a deletion by id. Changes elsewhere in the account become deletions of
// ids the library does not have, which the importer ignores.
func (c *Client) Delta(ctx context.Context, account provider.Account, cursor string) (provider.Delta, error) {
	if cursor == "" {
		return c.initialDelta(ctx, account)
	}
	folder, pos, ok := strings.Cut(cursor, "|")
	if !ok || folder == "" || pos == "" {
		return provider.Delta{}, fmt.Errorf("%w: unexpected cursor", provider.ErrCursorReset)
	}
	var page struct {
		Entries []struct {
			EventType string `json:"event_type"`
			Source    *struct {
				Type string `json:"type"`
				ID   string `json:"id"`
			} `json:"source"`
		} `json:"entries"`
		NextStreamPosition json.Number `json:"next_stream_position"`
	}
	u := c.apiURL + "/2.0/events?stream_type=changes&limit=" + strconv.Itoa(eventsLimit) + "&stream_position=" + url.QueryEscape(pos)
	_, err := c.do(ctx, account, request{method: http.MethodGet, url: u}, &page, false)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusBadRequest {
		return provider.Delta{}, fmt.Errorf("%w: %v", provider.ErrCursorReset, err) // stream position no longer valid
	}
	if err != nil {
		return provider.Delta{}, err
	}
	next := page.NextStreamPosition.String()
	if next == "" {
		next = pos
	}
	d := provider.Delta{Cursor: folder + "|" + next, HasMore: len(page.Entries) > 0 && next != pos}
	seen := map[string]bool{}
	for _, e := range page.Entries {
		if e.Source == nil || e.Source.Type != "file" || e.Source.ID == "" || seen[e.Source.ID] {
			continue
		}
		seen[e.Source.ID] = true
		ch, err := c.fileChange(ctx, account, folder, e.Source.ID)
		if err != nil {
			return provider.Delta{}, err
		}
		d.Changes = append(d.Changes, ch)
	}
	return d, nil
}

// fileChange looks a changed file up: in the folder it is an addition,
// anywhere else (or gone) a deletion.
func (c *Client) fileChange(ctx context.Context, account provider.Account, folder, id string) (provider.Change, error) {
	var f boxFile
	_, err := c.do(ctx, account, request{method: http.MethodGet, url: c.fileURL(id) + "?fields=id,name,size,parent,item_status"}, &f, false)
	switch {
	case errors.Is(err, provider.ErrNotFound):
		return provider.Change{RemoteID: id, Deleted: true}, nil
	case err != nil:
		return provider.Change{}, err
	case f.ItemStatus == "active" && f.Parent != nil && f.Parent.ID == folder:
		return provider.Change{Path: "/" + f.Name, RemoteID: f.ID, Size: f.Size}, nil
	}
	return provider.Change{RemoteID: id, Deleted: true}, nil
}

func (c *Client) initialDelta(ctx context.Context, account provider.Account) (provider.Delta, error) {
	// Position first: anything changed while listing shows up in the next delta.
	var now struct {
		NextStreamPosition json.Number `json:"next_stream_position"`
	}
	if _, err := c.do(ctx, account, request{method: http.MethodGet, url: c.apiURL + "/2.0/events?stream_type=changes&stream_position=now"}, &now, false); err != nil {
		return provider.Delta{}, err
	}
	if now.NextStreamPosition == "" {
		return provider.Delta{}, errors.New("box: events returned no stream position")
	}
	folder, err := c.folderID(ctx, account)
	if err != nil {
		return provider.Delta{}, err
	}
	d := provider.Delta{Cursor: folder + "|" + now.NextStreamPosition.String()}
	marker := ""
	for {
		u := c.apiURL + "/2.0/folders/" + url.PathEscape(folder) + "/items?fields=id,name,size,type&usemarker=true&limit=1000"
		if marker != "" {
			u += "&marker=" + url.QueryEscape(marker)
		}
		var page struct {
			Entries    []boxFile `json:"entries"`
			NextMarker string    `json:"next_marker"`
		}
		if _, err := c.do(ctx, account, request{method: http.MethodGet, url: u}, &page, false); err != nil {
			return provider.Delta{}, err
		}
		for _, f := range page.Entries {
			if f.Type == "file" {
				d.Changes = append(d.Changes, provider.Change{Path: "/" + f.Name, RemoteID: f.ID, Size: f.Size})
			}
		}
		if marker = page.NextMarker; marker == "" {
			return d, nil
		}
	}
}
