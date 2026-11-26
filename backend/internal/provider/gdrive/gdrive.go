// Package gdrive is the Google Drive adapter: a small client for the Drive v3
// REST API (no SDK) implementing provider.StorageProvider, provider.Connector,
// provider.DeltaSource and the download interfaces.
//
// It asks for the full drive scope (restricted): drive.file would only show
// the app the files it created, so photos added to its folder through the
// Drive website or apps could never be imported. Only the "Petty" folder it
// creates at the root of My Drive is ever read; a folder of that name the user
// made is left alone. Trashing the folder hides its photos until it is
// restored; deleting it permanently disconnects the account
// (provider.ErrFolderGone), as with a Dropbox app folder.
//
// Drive has no pre-authenticated download links (access tokens in the URL are
// no longer accepted for downloads), so TemporaryURL returns
// provider.ErrNoDirectLink and originals are streamed through the server.
package gdrive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"petty/internal/config"
	"petty/internal/provider"
)

// Name is the provider id stored in provider_accounts.provider.
const Name = "gdrive"

const (
	scope = "https://www.googleapis.com/auth/drive"
	// FolderName is the folder originals are stored in, at the root of My Drive.
	FolderName = "Petty"
	// legacyFolderName is the folder's name before the app was renamed; a
	// folder found under it is renamed to FolderName.
	legacyFolderName = "Unicloud"
	folderMIME       = "application/vnd.google-apps.folder"
	// ChunkSize is the resumable-upload chunk size; Google requires a multiple
	// of 256 KiB.
	ChunkSize = 32 * 256 << 10 // 8 MiB
	// maxRateLimitWait is the longest Retry-After we sleep on inline; longer
	// waits are returned to the caller as a *provider.RateLimitError.
	maxRateLimitWait = 30 * time.Second
	maxAttempts      = 3
)

// Google endpoints.
const (
	authURL   = "https://accounts.google.com/o/oauth2/v2/auth"
	tokenURL  = "https://oauth2.googleapis.com/token"
	revokeURL = "https://oauth2.googleapis.com/revoke"
	apiURL    = "https://www.googleapis.com/drive/v3"
	uploadURL = "https://www.googleapis.com/upload/drive/v3"
)

// Client talks to Google Drive. It is safe for concurrent use.
type Client struct {
	app    config.OAuthApp
	tokens provider.TokenStore
	http   *http.Client
	now    func() time.Time

	// Endpoints and chunk size; set from the constants above.
	authURL, tokenURL, revokeURL, apiURL, uploadURL string
	chunkSize                                       int

	mu       sync.Mutex
	accounts map[uuid.UUID]*accountState
}

// accountState is one account's tokens and folder. mu serializes refreshes.
type accountState struct {
	mu          sync.Mutex
	refresh     string // newest refresh token we hold
	seen        string // the stored token the caller last passed us
	access      string
	accessUntil time.Time
	folder      string // id of the Petty folder, once found or created
	// folderMu makes finding-or-creating the folder one at a time, so
	// parallel uploads do not each create a Petty folder.
	folderMu sync.Mutex
}

var (
	_ provider.StorageProvider = (*Client)(nil)
	_ provider.Connector       = (*Client)(nil)
	_ provider.DeltaSource     = (*Client)(nil)
	_ provider.Downloader      = (*Client)(nil)
	_ provider.RangeDownloader = (*Client)(nil)
	_ provider.FolderStater    = (*Client)(nil)
)

// New returns a client for the given OAuth client. tokens receives a new
// refresh token if Google ever issues one on refresh.
func New(app config.OAuthApp, tokens provider.TokenStore) *Client {
	// No overall timeout: uploads and streamed downloads can be long.
	hc := &http.Client{Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
	}}
	return &Client{
		app: app, tokens: tokens, http: hc, now: time.Now,
		authURL: authURL, tokenURL: tokenURL, revokeURL: revokeURL, apiURL: apiURL, uploadURL: uploadURL,
		chunkSize: ChunkSize,
		accounts:  map[uuid.UUID]*accountState{},
	}
}

// ---------------------------------------------------------------------------
// OAuth (provider.Connector)

// AuthorizeURL builds the consent URL. access_type=offline gets a refresh
// token; prompt=consent makes Google return one on every link (it otherwise
// only does the first time), and select_account lets the user pick another
// Google account for a second link.
func (c *Client) AuthorizeURL(state, codeChallenge string) string {
	q := url.Values{
		"client_id":             {c.app.ClientID},
		"redirect_uri":          {c.app.RedirectURI},
		"response_type":         {"code"},
		"scope":                 {scope},
		"access_type":           {"offline"},
		"prompt":                {"consent select_account"},
		"state":                 {state},
		"code_challenge":        {codeChallenge},
		"code_challenge_method": {"S256"},
	}
	return c.authURL + "?" + q.Encode()
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	ExpiresIn    int64  `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
}

// Exchange trades the code for tokens and looks up the account (about.get).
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
		return provider.LinkResult{}, errors.New("gdrive: token response has no refresh_token (is access_type=offline set?)")
	}
	var about struct {
		User struct {
			DisplayName  string `json:"displayName"`
			EmailAddress string `json:"emailAddress"`
			PermissionID string `json:"permissionId"`
		} `json:"user"`
	}
	if err := c.call(ctx, tok.AccessToken, http.MethodGet, c.apiURL+"/about?fields=user(displayName,emailAddress,permissionId)", nil, "", &about); err != nil {
		return provider.LinkResult{}, fmt.Errorf("gdrive: about: %w", err)
	}
	display := about.User.DisplayName
	if about.User.EmailAddress != "" {
		display = strings.TrimSpace(fmt.Sprintf("%s (%s)", about.User.DisplayName, about.User.EmailAddress))
	}
	return provider.LinkResult{RefreshToken: tok.RefreshToken, ExternalAccountID: about.User.PermissionID, DisplayName: display}, nil
}

// Revoke revokes the refresh token (and with it the app's access).
func (c *Client) Revoke(ctx context.Context, account provider.Account) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.revokeURL,
		strings.NewReader(url.Values{"token": {account.RefreshToken}}.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	_ = drain(resp)
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusBadRequest { // 400: already invalid
		return fmt.Errorf("gdrive: revoke: HTTP %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) tokenRequest(ctx context.Context, form url.Values) (tokenResponse, error) {
	form.Set("client_id", c.app.ClientID)
	form.Set("client_secret", c.app.ClientSecret)
	for attempt := 1; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, strings.NewReader(form.Encode()))
		if err != nil {
			return tokenResponse{}, err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := c.http.Do(req)
		if err != nil {
			return tokenResponse{}, fmt.Errorf("gdrive: token request: %w", err)
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		switch {
		case resp.StatusCode == http.StatusOK:
			var tok tokenResponse
			if err := json.Unmarshal(body, &tok); err != nil {
				return tokenResponse{}, fmt.Errorf("gdrive: decode token response: %w", err)
			}
			return tok, nil
		case resp.StatusCode == http.StatusTooManyRequests:
			if err := waitRateLimit(ctx, resp, attempt); err != nil {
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
		// invalid_grant: refresh token revoked or expired (including the
		// 7-day expiry while the app's consent screen is in "Testing"), or
		// the code was already used.
		if oe.Error == "invalid_grant" {
			return tokenResponse{}, fmt.Errorf("%w: %s", provider.ErrNeedsReauth, oe.Description)
		}
		return tokenResponse{}, fmt.Errorf("gdrive: token request failed (%d): %s %s", resp.StatusCode, oe.Error, oe.Description)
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

// accessToken returns a cached access token, refreshing it when it is missing,
// about to expire, or known to be stale. Google normally keeps the refresh
// token; if it sends a new one, it is saved before use.
func (c *Client) accessToken(ctx context.Context, account provider.Account, stale string) (string, error) {
	if account.RefreshToken == "" {
		return "", provider.ErrNeedsReauth
	}
	s := c.state(account.ID)
	s.mu.Lock()
	defer s.mu.Unlock()
	// The caller passes the stored token. If it changed and is not ours, the
	// account was relinked: start from it.
	if account.RefreshToken != s.seen {
		if account.RefreshToken != s.refresh {
			s.refresh, s.access = account.RefreshToken, ""
		}
		s.seen = account.RefreshToken
	}
	if s.access != "" && s.access != stale && c.now().Before(s.accessUntil.Add(-time.Minute)) {
		return s.access, nil
	}
	tok, err := c.tokenRequest(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {s.refresh}})
	if err != nil {
		return "", err
	}
	if tok.RefreshToken != "" && tok.RefreshToken != s.refresh {
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		err := c.tokens.SaveRefreshToken(sctx, account.ID, tok.RefreshToken)
		cancel()
		if err != nil {
			return "", fmt.Errorf("gdrive: save new refresh token: %w", err)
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

// googleError is Drive's error body.
type googleError struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Errors  []struct {
			Reason string `json:"reason"`
		} `json:"errors"`
	} `json:"error"`
}

// APIError is a non-success Drive response not mapped to a provider error.
type APIError struct {
	Status int
	Reason string
	Msg    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("gdrive: HTTP %d: %s: %s", e.Status, e.Reason, e.Msg)
}

// readError decodes an error response: storageQuotaExceeded to
// ErrInsufficientSpace, 404 to ErrNotFound, rate limits to RateLimitError.
func readError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var ge googleError
	_ = json.Unmarshal(body, &ge)
	var reasons []string
	for _, e := range ge.Error.Errors {
		reasons = append(reasons, e.Reason)
	}
	summary := fmt.Sprintf("%d %s", resp.StatusCode, strings.Join(reasons, "/"))
	switch {
	case slices.Contains(reasons, "storageQuotaExceeded"):
		return fmt.Errorf("%w: %s", provider.ErrInsufficientSpace, summary)
	case resp.StatusCode == http.StatusNotFound:
		return fmt.Errorf("%w: %s", provider.ErrNotFound, summary)
	case isRateLimit(resp.StatusCode, reasons):
		return &provider.RateLimitError{RetryAfter: retryAfter(resp)}
	}
	return &APIError{Status: resp.StatusCode, Reason: strings.Join(reasons, ","), Msg: ge.Error.Message}
}

func isRateLimit(status int, reasons []string) bool {
	return status == http.StatusTooManyRequests ||
		(status == http.StatusForbidden && (slices.Contains(reasons, "userRateLimitExceeded") || slices.Contains(reasons, "rateLimitExceeded")))
}

type bodyFunc func() (io.Reader, int64, error)

// response is what do hands back when the caller needs more than JSON.
type response struct {
	Header http.Header
	Status int
	Body   io.ReadCloser // set only if Raw: the caller closes it
	Raw    bool
}

// do sends an authenticated request with one refresh-and-retry on 401,
// inline waits for short rate limits, and retries on 5xx. out receives the
// decoded JSON, or is a *response.
func (c *Client) do(ctx context.Context, account provider.Account, method, u string, body bodyFunc, contentType string, extra http.Header, out any) error {
	var stale string
	refreshed := false
	for attempt := 1; ; attempt++ {
		token, err := c.accessToken(ctx, account, stale)
		if err != nil {
			return err
		}
		resp, err := c.send(ctx, token, method, u, body, contentType, extra)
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
		case resp.StatusCode >= 500 && attempt < maxAttempts:
			_ = drain(resp)
			if err := sleep(ctx, time.Duration(attempt)*500*time.Millisecond); err != nil {
				return err
			}
			continue
		case resp.StatusCode >= 400:
			err := readError(resp)
			_ = resp.Body.Close()
			var rl *provider.RateLimitError
			if errors.As(err, &rl) && rl.RetryAfter <= maxRateLimitWait && attempt < maxAttempts {
				if err := sleep(ctx, rl.RetryAfter); err != nil {
					return err
				}
				continue
			}
			return err
		}
		return decode(resp, out)
	}
}

// call sends one request with a known access token (no refresh), for Exchange.
func (c *Client) call(ctx context.Context, token, method, u string, body bodyFunc, contentType string, out any) error {
	resp, err := c.send(ctx, token, method, u, body, contentType, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		defer func() { _ = resp.Body.Close() }()
		return readError(resp)
	}
	return decode(resp, out)
}

func (c *Client) send(ctx context.Context, token, method, u string, body bodyFunc, contentType string, extra http.Header) (*http.Response, error) {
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
	for k, v := range extra {
		req.Header[k] = v
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("gdrive: %s %s: %w", method, req.URL.Path, err)
	}
	return resp, nil
}

func decode(resp *http.Response, out any) error {
	if r, ok := out.(*response); ok {
		r.Header, r.Status = resp.Header, resp.StatusCode
		if r.Raw {
			r.Body = resp.Body
			return nil
		}
		return drain(resp)
	}
	defer func() { _ = resp.Body.Close() }()
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("gdrive: decode response: %w", err)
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

func retryAfter(resp *http.Response) time.Duration {
	if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s >= 0 {
		return time.Duration(s) * time.Second
	}
	return time.Second
}

func waitRateLimit(ctx context.Context, resp *http.Response, attempt int) error {
	wait := retryAfter(resp)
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

// quote escapes a value for a Drive search query ('...').
func quote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// ---------------------------------------------------------------------------
// Folder

// liveFolderID is folderID, but first checks a remembered folder: in the trash
// means wait (ErrFolderTrashed, so the upload goes elsewhere or waits);
// permanently deleted disconnects the account (ErrFolderGone).
func (c *Client) liveFolderID(ctx context.Context, account provider.Account) (string, error) {
	s := c.state(account.ID)
	s.mu.Lock()
	id := s.folder
	s.mu.Unlock()
	if id != "" {
		state, err := c.folderState(ctx, account, id)
		switch {
		case err != nil:
			return "", err
		case state == provider.FolderTrashed:
			return "", provider.ErrFolderTrashed
		case state == provider.FolderGone:
			c.forgetFolder(account)
			return "", provider.ErrFolderGone
		}
	}
	return c.folderID(ctx, account)
}

// folderState looks the folder up by id: trashed, or 404 when permanently
// deleted.
func (c *Client) folderState(ctx context.Context, account provider.Account, id string) (provider.FolderState, error) {
	var f driveFile
	err := c.do(ctx, account, http.MethodGet, c.apiURL+"/files/"+url.PathEscape(id)+"?fields=id,trashed", nil, "", nil, &f)
	switch {
	case errors.Is(err, provider.ErrNotFound):
		return provider.FolderGone, nil
	case err != nil:
		return provider.FolderPresent, err
	case f.Trashed:
		return provider.FolderTrashed, nil
	}
	return provider.FolderPresent, nil
}

// folderID returns the Petty folder's id, creating the folder if needed.
func (c *Client) folderID(ctx context.Context, account provider.Account) (string, error) {
	st := c.state(account.ID)
	st.folderMu.Lock()
	defer st.folderMu.Unlock()
	id, err := c.findFolder(ctx, account)
	if err != nil || id != "" {
		return id, err
	}
	body, err := jsonBody(map[string]any{"name": FolderName, "mimeType": folderMIME})
	if err != nil {
		return "", err
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := c.do(ctx, account, http.MethodPost, c.apiURL+"/files?fields=id", body, "application/json", nil, &created); err != nil {
		return "", fmt.Errorf("gdrive: create folder: %w", err)
	}
	s := c.state(account.ID)
	s.mu.Lock()
	s.folder = created.ID
	s.mu.Unlock()
	return created.ID, nil
}

// findFolder returns the Petty folder's id, or "" if there is none (never
// created, or trashed/deleted). It does not create one. Only a folder the app
// created counts (isAppAuthorized), not one the user named "Petty".
func (c *Client) findFolder(ctx context.Context, account provider.Account) (string, error) {
	s := c.state(account.ID)
	s.mu.Lock()
	id := s.folder
	s.mu.Unlock()
	if id != "" {
		return id, nil
	}
	q := "(name = " + quote(FolderName) + " or name = " + quote(legacyFolderName) + ") and mimeType = " + quote(folderMIME) +
		" and 'root' in parents and trashed = false"
	var list struct {
		Files []struct {
			ID              string `json:"id"`
			Name            string `json:"name"`
			IsAppAuthorized bool   `json:"isAppAuthorized"`
		} `json:"files"`
	}
	u := c.apiURL + "/files?spaces=drive&fields=" + url.QueryEscape("files(id,name,isAppAuthorized)") + "&q=" + url.QueryEscape(q)
	if err := c.do(ctx, account, http.MethodGet, u, nil, "", nil, &list); err != nil {
		return "", err
	}
	found, legacy := "", ""
	for _, f := range list.Files {
		switch {
		case !f.IsAppAuthorized:
		case f.Name == FolderName && found == "":
			found = f.ID
		case f.Name == legacyFolderName && legacy == "":
			legacy = f.ID
		}
	}
	if found == "" && legacy != "" {
		// Made before the rename: give it the new name and keep using it.
		body, err := jsonBody(map[string]string{"name": FolderName})
		if err != nil {
			return "", err
		}
		if err := c.do(ctx, account, http.MethodPatch, c.apiURL+"/files/"+url.PathEscape(legacy)+"?fields=id", body, "application/json", nil, nil); err != nil {
			return "", fmt.Errorf("gdrive: rename folder: %w", err)
		}
		found = legacy
	}
	if found != "" {
		s.mu.Lock()
		s.folder = found
		s.mu.Unlock()
	}
	return found, nil
}

func (c *Client) forgetFolder(account provider.Account) {
	s := c.state(account.ID)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.folder = ""
}

// ---------------------------------------------------------------------------
// Files (provider.StorageProvider)

type driveFile struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Size     int64    `json:"size,string"`
	MimeType string   `json:"mimeType"`
	Parents  []string `json:"parents"`
	Trashed  bool     `json:"trashed"`
}

// Upload stores the file in the Petty folder with a resumable upload (one
// PUT for small files, ChunkSize pieces for large ones). If a file of the
// same name and size is already there (a previous attempt that crashed before
// recording the id), its id is returned without re-uploading.
func (c *Client) Upload(ctx context.Context, account provider.Account, name string, r io.Reader, size int64) (string, error) {
	name = strings.TrimPrefix(name, "/")
	folder, err := c.liveFolderID(ctx, account)
	if err != nil {
		return "", err
	}
	q := quote(folder) + " in parents and name = " + quote(name) + " and trashed = false"
	var list struct {
		Files []driveFile `json:"files"`
	}
	err = c.do(ctx, account, http.MethodGet, c.apiURL+"/files?spaces=drive&fields=files(id,size)&q="+url.QueryEscape(q), nil, "", nil, &list)
	if err != nil {
		return "", err
	}
	for _, f := range list.Files {
		if f.Size == size {
			return f.ID, nil
		}
	}

	// Start the session; declaring the size makes Drive refuse a file that
	// cannot fit (storageQuotaExceeded) before any bytes are sent.
	meta, err := jsonBody(map[string]any{"name": name, "parents": []string{folder}})
	if err != nil {
		return "", err
	}
	var start response
	hdr := http.Header{"X-Upload-Content-Length": {strconv.FormatInt(size, 10)}}
	if err := c.do(ctx, account, http.MethodPost, c.uploadURL+"/files?uploadType=resumable&fields=id,size", meta, "application/json; charset=UTF-8", hdr, &start); err != nil {
		if errors.Is(err, provider.ErrNotFound) {
			// The folder went away since the check.
			c.forgetFolder(account)
			return "", provider.ErrFolderGone
		}
		return "", err
	}
	session := start.Header.Get("Location")
	if session == "" {
		return "", errors.New("gdrive: resumable upload returned no session URL")
	}
	return c.sendChunks(ctx, account, session, r, size)
}

// sendChunks PUTs the file to a resumable session. 308 means "send the
// next chunk"; the last chunk returns the file. Chunks are held in memory so
// a failed request can be repeated.
func (c *Client) sendChunks(ctx context.Context, account provider.Account, session string, r io.Reader, size int64) (string, error) {
	buf := make([]byte, min(int64(c.chunkSize), size))
	var offset int64
	for offset < size {
		n := min(int64(len(buf)), size-offset)
		if _, err := io.ReadFull(r, buf[:n]); err != nil {
			return "", fmt.Errorf("gdrive: read chunk at offset %d: %w", offset, err)
		}
		chunk := buf[:n]
		body := func() (io.Reader, int64, error) { return bytes.NewReader(chunk), int64(len(chunk)), nil }
		hdr := http.Header{"Content-Range": {fmt.Sprintf("bytes %d-%d/%d", offset, offset+n-1, size)}}
		var res response
		var file driveFile
		out := any(&res)
		if offset+n == size {
			out = &file
		}
		if err := c.do(ctx, account, http.MethodPut, session, body, "application/octet-stream", hdr, out); err != nil {
			return "", err
		}
		offset += n
		if offset < size {
			if res.Status != 308 {
				return "", fmt.Errorf("gdrive: chunk at offset %d: HTTP %d, want 308", offset-n, res.Status)
			}
			continue
		}
		if file.Size != size {
			return "", fmt.Errorf("gdrive: uploaded size %d != expected %d", file.Size, size)
		}
		return file.ID, nil
	}
	return "", errors.New("gdrive: empty upload")
}

// TemporaryURL: Drive has none (see the package comment).
func (c *Client) TemporaryURL(context.Context, provider.Account, string) (string, time.Time, error) {
	return "", time.Time{}, provider.ErrNoDirectLink
}

// DownloadRange streams the file's content, passing through a Range header.
func (c *Client) DownloadRange(ctx context.Context, account provider.Account, remoteID, rangeHeader string) (provider.Content, error) {
	var extra http.Header
	if rangeHeader != "" {
		extra = http.Header{"Range": {rangeHeader}}
	}
	res := response{Raw: true}
	if err := c.do(ctx, account, http.MethodGet, c.apiURL+"/files/"+url.PathEscape(remoteID)+"?alt=media", nil, "", extra, &res); err != nil {
		return provider.Content{}, err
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

// Delete moves the file to the Drive trash, where the user can still restore
// it for 30 days. A missing file is not an error.
func (c *Client) Delete(ctx context.Context, account provider.Account, remoteID string) error {
	body, err := jsonBody(map[string]bool{"trashed": true})
	if err != nil {
		return err
	}
	err = c.do(ctx, account, http.MethodPatch, c.apiURL+"/files/"+url.PathEscape(remoteID)+"?fields=id", body, "application/json", nil, nil)
	if errors.Is(err, provider.ErrNotFound) {
		return nil
	}
	return err
}

// Quota returns used and total bytes of the Google account (shared with Gmail
// and Photos). Accounts without a limit report total 0 (unknown).
func (c *Client) Quota(ctx context.Context, account provider.Account) (int64, int64, error) {
	var about struct {
		StorageQuota struct {
			Limit int64 `json:"limit,string"`
			Usage int64 `json:"usage,string"`
		} `json:"storageQuota"`
	}
	if err := c.do(ctx, account, http.MethodGet, c.apiURL+"/about?fields=storageQuota(limit,usage)", nil, "", nil, &about); err != nil {
		return 0, 0, err
	}
	return about.StorageQuota.Usage, about.StorageQuota.Limit, nil
}

// ---------------------------------------------------------------------------
// Changes (provider.DeltaSource)

const changeFields = "nextPageToken,newStartPageToken,changes(removed,fileId,file(id,name,size,mimeType,parents,trashed))"

// Delta lists changes to files in the Petty folder. The cursor is
// "<folder id>|<page token>", so the folder's state can be checked even after
// a restart (FolderState): the sync worker does that before calling Delta.
//
// The first call (cursor "") takes a start page token, then lists the folder,
// so a new link does not walk the whole change history. Later calls follow
// changes.list; removed or trashed files, and files now outside the folder
// (moved out), are deletions by id. Changes elsewhere in the Drive become
// deletions of ids the library does not have, which the importer ignores. The folder is
// only created by an upload, so a link with nothing uploaded yet has no folder.
func (c *Client) Delta(ctx context.Context, account provider.Account, cursor string) (provider.Delta, error) {
	if cursor == "" {
		return c.initialDelta(ctx, account)
	}
	folder, token, ok := strings.Cut(cursor, "|")
	if !ok {
		return provider.Delta{}, fmt.Errorf("%w: old cursor format", provider.ErrCursorReset)
	}
	if folder == "" {
		// No folder when the cursor was made; an upload may have created one.
		var err error
		if folder, err = c.findFolder(ctx, account); err != nil {
			return provider.Delta{}, err
		}
	}

	var page struct {
		NextPageToken     string `json:"nextPageToken"`
		NewStartPageToken string `json:"newStartPageToken"`
		Changes           []struct {
			Removed bool      `json:"removed"`
			FileID  string    `json:"fileId"`
			File    driveFile `json:"file"`
		} `json:"changes"`
	}
	u := c.apiURL + "/changes?spaces=drive&includeRemoved=true&pageSize=1000&fields=" + url.QueryEscape(changeFields) +
		"&pageToken=" + url.QueryEscape(token)
	err := c.do(ctx, account, http.MethodGet, u, nil, "", nil, &page)
	var apiErr *APIError
	if (errors.As(err, &apiErr) && apiErr.Status == http.StatusBadRequest) || errors.Is(err, provider.ErrNotFound) {
		return provider.Delta{}, fmt.Errorf("%w: %v", provider.ErrCursorReset, err) // invalid page token
	}
	if err != nil {
		return provider.Delta{}, err
	}
	d := provider.Delta{Cursor: folder + "|" + page.NewStartPageToken}
	if page.NextPageToken != "" {
		d.Cursor, d.HasMore = folder+"|"+page.NextPageToken, true
	}
	for _, ch := range page.Changes {
		switch {
		case ch.Removed || ch.File.Trashed:
			d.Changes = append(d.Changes, provider.Change{RemoteID: ch.FileID, Deleted: true})
		case ch.File.MimeType == folderMIME:
		case folder != "" && slices.Contains(ch.File.Parents, folder):
			d.Changes = append(d.Changes, provider.Change{Path: "/" + ch.File.Name, RemoteID: ch.File.ID, Size: ch.File.Size})
		default:
			d.Changes = append(d.Changes, provider.Change{RemoteID: ch.FileID, Deleted: true})
		}
	}
	return d, nil
}

// FolderState reports where the folder recorded in cursor is
// (provider.FolderStater). Without one (not created yet) it is present.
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

func (c *Client) initialDelta(ctx context.Context, account provider.Account) (provider.Delta, error) {
	// Token first: anything changed while listing shows up in the next delta.
	token, err := c.startPageToken(ctx, account)
	if err != nil {
		return provider.Delta{}, err
	}
	folder, err := c.findFolder(ctx, account)
	if err != nil {
		return provider.Delta{}, err
	}
	d := provider.Delta{Cursor: folder + "|" + token}
	if folder == "" {
		return d, nil // nothing uploaded yet
	}
	q := quote(folder) + " in parents and trashed = false and mimeType != " + quote(folderMIME)
	pageToken := ""
	for {
		u := c.apiURL + "/files?spaces=drive&pageSize=1000&fields=" + url.QueryEscape("nextPageToken,files(id,name,size)") + "&q=" + url.QueryEscape(q)
		if pageToken != "" {
			u += "&pageToken=" + url.QueryEscape(pageToken)
		}
		var list struct {
			NextPageToken string      `json:"nextPageToken"`
			Files         []driveFile `json:"files"`
		}
		if err := c.do(ctx, account, http.MethodGet, u, nil, "", nil, &list); err != nil {
			return provider.Delta{}, err
		}
		for _, f := range list.Files {
			d.Changes = append(d.Changes, provider.Change{Path: "/" + f.Name, RemoteID: f.ID, Size: f.Size})
		}
		if pageToken = list.NextPageToken; pageToken == "" {
			return d, nil
		}
	}
}

func (c *Client) startPageToken(ctx context.Context, account provider.Account) (string, error) {
	var res struct {
		StartPageToken string `json:"startPageToken"`
	}
	if err := c.do(ctx, account, http.MethodGet, c.apiURL+"/changes/startPageToken", nil, "", nil, &res); err != nil {
		return "", err
	}
	return res.StartPageToken, nil
}

// ---------------------------------------------------------------------------
// Change channels (used by Notifier)

type channel struct {
	ID         string `json:"id"`
	ResourceID string `json:"resourceId"`
	Expiration int64  `json:"expiration,string"` // Unix ms
}

// watchChanges opens a notification channel for the account's changes.
func (c *Client) watchChanges(ctx context.Context, account provider.Account, address, token string, expires time.Time) (channel, error) {
	pageToken, err := c.startPageToken(ctx, account)
	if err != nil {
		return channel{}, err
	}
	body, err := jsonBody(map[string]any{
		"id":         uuid.NewString(),
		"type":       "web_hook",
		"address":    address,
		"token":      token,
		"expiration": strconv.FormatInt(expires.UnixMilli(), 10),
	})
	if err != nil {
		return channel{}, err
	}
	var ch channel
	err = c.do(ctx, account, http.MethodPost, c.apiURL+"/changes/watch?pageToken="+url.QueryEscape(pageToken), body, "application/json", nil, &ch)
	return ch, err
}

// stopChannel stops a channel. A missing one is not an error.
func (c *Client) stopChannel(ctx context.Context, account provider.Account, id, resourceID string) error {
	body, err := jsonBody(map[string]string{"id": id, "resourceId": resourceID})
	if err != nil {
		return err
	}
	err = c.do(ctx, account, http.MethodPost, c.apiURL+"/channels/stop", body, "application/json", nil, nil)
	if errors.Is(err, provider.ErrNotFound) {
		return nil
	}
	return err
}
