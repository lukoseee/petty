// Package dropboxtest is an in-memory fake of the subset of the Dropbox HTTP
// API that the adapter uses. It backs the adapter's unit tests and the
// offline dev server (cmd/fakedropbox).
package dropboxtest

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type file struct {
	id      string
	path    string
	content []byte
}

type session struct {
	data []byte
}

type codeGrant struct {
	challenge   string
	redirectURI string
}

// Fake is an http.Handler emulating Dropbox's auth, API and content hosts on
// a single base URL. All methods are safe for concurrent use.
type Fake struct {
	AppKey, AppSecret string
	AccountID         string
	DisplayName       string
	Email             string
	Allocated         int64
	// TokenTTL is the access-token lifetime reported to clients.
	TokenTTL time.Duration
	// BaseURL is used to build temporary links; set by NewServer callers.
	BaseURL string

	mu            sync.Mutex
	files         map[string]*file // by id
	byPath        map[string]string
	sessions      map[string]*session
	codes         map[string]codeGrant
	refreshTokens map[string]bool
	accessTokens  map[string]time.Time
	calls         map[string]int
	rateLimit     map[string][]int // endpoint -> queued Retry-After seconds
	failNext      map[string]int   // endpoint -> queued HTTP status codes
}

func New() *Fake {
	return &Fake{
		AppKey:        "test-key",
		AppSecret:     "test-secret",
		AccountID:     "dbid:fake-account",
		DisplayName:   "Fake User",
		Email:         "fake@example.com",
		Allocated:     2 << 30,
		TokenTTL:      4 * time.Hour,
		files:         map[string]*file{},
		byPath:        map[string]string{},
		sessions:      map[string]*session{},
		codes:         map[string]codeGrant{},
		refreshTokens: map[string]bool{},
		accessTokens:  map[string]time.Time{},
		calls:         map[string]int{},
		rateLimit:     map[string][]int{},
		failNext:      map[string]int{},
	}
}

// --- test controls ----------------------------------------------------------

// IssueRefreshToken creates a valid refresh token without the OAuth dance.
func (f *Fake) IssueRefreshToken() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	t := "rt-" + randHex(8)
	f.refreshTokens[t] = true
	return t
}

// RevokeAll invalidates every refresh and access token (simulates the user
// disconnecting the app in Dropbox).
func (f *Fake) RevokeAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshTokens = map[string]bool{}
	f.accessTokens = map[string]time.Time{}
}

// ExpireAccessTokens makes every issued access token expired.
func (f *Fake) ExpireAccessTokens() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k := range f.accessTokens {
		f.accessTokens[k] = time.Now().Add(-time.Second)
	}
}

// RateLimit makes the next call to endpoint (e.g. "/2/files/upload") return
// 429 with the given Retry-After seconds.
func (f *Fake) RateLimit(endpoint string, retryAfterSeconds int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rateLimit[endpoint] = append(f.rateLimit[endpoint], retryAfterSeconds)
}

// FailNext makes the next n calls to endpoint return 500.
func (f *Fake) FailNext(endpoint string, n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNext[endpoint] += n
}

// Calls returns how many times endpoint was called.
func (f *Fake) Calls(endpoint string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[endpoint]
}

// File returns the content stored at path.
func (f *Fake) File(path string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := f.byPath[strings.ToLower(path)]
	if !ok {
		return nil, false
	}
	return bytes.Clone(f.files[id].content), true
}

// FileCount returns the number of stored files.
func (f *Fake) FileCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.files)
}

// --- HTTP ---------------------------------------------------------------------

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ep := r.URL.Path
	if strings.HasPrefix(ep, "/download/") {
		f.download(w, r)
		return
	}

	f.mu.Lock()
	f.calls[ep]++
	if q := f.rateLimit[ep]; len(q) > 0 {
		f.rateLimit[ep] = q[1:]
		f.mu.Unlock()
		w.Header().Set("Retry-After", strconv.Itoa(q[0]))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error_summary": "too_many_requests/", "error": map[string]any{".tag": "too_many_requests"}})
		return
	}
	if f.failNext[ep] > 0 {
		f.failNext[ep]--
		f.mu.Unlock()
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	f.mu.Unlock()

	switch ep {
	case "/oauth2/authorize":
		f.authorize(w, r)
		return
	case "/oauth2/token":
		f.token(w, r)
		return
	}

	if !f.authorized(w, r) {
		return
	}
	switch ep {
	case "/2/users/get_current_account":
		writeJSON(w, 200, map[string]any{
			"account_id": f.AccountID,
			"name":       map[string]string{"display_name": f.DisplayName},
			"email":      f.Email,
		})
	case "/2/users/get_space_usage":
		f.mu.Lock()
		var used int64
		for _, fl := range f.files {
			used += int64(len(fl.content))
		}
		f.mu.Unlock()
		writeJSON(w, 200, map[string]any{"used": used, "allocation": map[string]any{".tag": "individual", "allocated": f.Allocated}})
	case "/2/auth/token/revoke":
		f.revoke(r)
		writeJSON(w, 200, nil)
	case "/2/files/get_metadata":
		f.getMetadata(w, r)
	case "/2/files/upload":
		f.upload(w, r)
	case "/2/files/upload_session/start":
		f.sessionStart(w, r)
	case "/2/files/upload_session/append_v2":
		f.sessionAppend(w, r)
	case "/2/files/upload_session/finish":
		f.sessionFinish(w, r)
	case "/2/files/get_temporary_link":
		f.temporaryLink(w, r)
	case "/2/files/delete_v2":
		f.delete(w, r)
	default:
		http.Error(w, "unknown endpoint "+ep, http.StatusNotFound)
	}
}

// authorize immediately "approves" and redirects back with a code.
func (f *Fake) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("client_id") != f.AppKey || q.Get("response_type") != "code" || q.Get("token_access_type") != "offline" ||
		q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		http.Error(w, "bad authorize request", http.StatusBadRequest)
		return
	}
	code := "code-" + randHex(8)
	f.mu.Lock()
	f.codes[code] = codeGrant{challenge: q.Get("code_challenge"), redirectURI: q.Get("redirect_uri")}
	f.mu.Unlock()
	u, err := url.Parse(q.Get("redirect_uri"))
	if err != nil {
		http.Error(w, "bad redirect_uri", http.StatusBadRequest)
		return
	}
	v := u.Query()
	v.Set("code", code)
	v.Set("state", q.Get("state"))
	u.RawQuery = v.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound) //nolint:gosec // test fake: redirect_uri is the caller's own
}

func (f *Fake) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil || r.PostForm.Get("client_id") != f.AppKey || r.PostForm.Get("client_secret") != f.AppSecret {
		writeJSON(w, 400, map[string]string{"error": "invalid_client"})
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		grant, ok := f.codes[r.PostForm.Get("code")]
		delete(f.codes, r.PostForm.Get("code"))
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if !ok || grant.redirectURI != r.PostForm.Get("redirect_uri") ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != grant.challenge {
			writeJSON(w, 400, map[string]string{"error": "invalid_grant", "error_description": "code or verifier mismatch"})
			return
		}
		rt := "rt-" + randHex(8)
		f.refreshTokens[rt] = true
		at := f.newAccessToken()
		writeJSON(w, 200, map[string]any{
			"access_token": at, "token_type": "bearer", "expires_in": int(f.TokenTTL.Seconds()),
			"refresh_token": rt, "account_id": f.AccountID, "uid": "12345",
		})
	case "refresh_token":
		if !f.refreshTokens[r.PostForm.Get("refresh_token")] {
			writeJSON(w, 400, map[string]string{"error": "invalid_grant", "error_description": "refresh token is invalid or revoked"})
			return
		}
		writeJSON(w, 200, map[string]any{"access_token": f.newAccessToken(), "token_type": "bearer", "expires_in": int(f.TokenTTL.Seconds())})
	default:
		writeJSON(w, 400, map[string]string{"error": "unsupported_grant_type"})
	}
}

// newAccessToken must be called with f.mu held.
func (f *Fake) newAccessToken() string {
	t := "at-" + randHex(8)
	f.accessTokens[t] = time.Now().Add(f.TokenTTL)
	return t
}

func (f *Fake) authorized(w http.ResponseWriter, r *http.Request) bool {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	exp, ok := f.accessTokens[tok]
	f.mu.Unlock()
	switch {
	case !ok:
		writeJSON(w, 401, map[string]any{"error_summary": "invalid_access_token/", "error": map[string]string{".tag": "invalid_access_token"}})
		return false
	case time.Now().After(exp):
		writeJSON(w, 401, map[string]any{"error_summary": "expired_access_token/", "error": map[string]string{".tag": "expired_access_token"}})
		return false
	}
	return true
}

func (f *Fake) revoke(r *http.Request) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.accessTokens, tok)
}

func (f *Fake) lookup(path string) *file {
	if strings.HasPrefix(path, "id:") {
		return f.files[path]
	}
	if id, ok := f.byPath[strings.ToLower(path)]; ok {
		return f.files[id]
	}
	return nil
}

func (f *Fake) getMetadata(w http.ResponseWriter, r *http.Request) {
	var args struct{ Path string }
	_ = json.NewDecoder(r.Body).Decode(&args)
	f.mu.Lock()
	fl := f.lookup(args.Path)
	f.mu.Unlock()
	if fl == nil {
		notFound(w, "path")
		return
	}
	writeJSON(w, 200, f.meta(fl))
}

func (f *Fake) meta(fl *file) map[string]any {
	return map[string]any{".tag": "file", "id": fl.id, "path_display": fl.path, "size": len(fl.content)}
}

func (f *Fake) store(path string, content []byte) *file {
	key := strings.ToLower(path)
	if id, ok := f.byPath[key]; ok { // overwrite keeps the id
		fl := f.files[id]
		fl.content = content
		return fl
	}
	fl := &file{id: "id:" + randHex(10), path: path, content: content}
	f.files[fl.id] = fl
	f.byPath[key] = fl.id
	return fl
}

func apiArg(r *http.Request, v any) error {
	return json.Unmarshal([]byte(r.Header.Get("Dropbox-API-Arg")), v)
}

func (f *Fake) upload(w http.ResponseWriter, r *http.Request) {
	var args struct{ Path, Mode string }
	if err := apiArg(r, &args); err != nil || args.Path == "" {
		http.Error(w, "bad Dropbox-API-Arg", 400)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if r.ContentLength >= 0 && int64(len(body)) != r.ContentLength {
		http.Error(w, "short body", 400)
		return
	}
	f.mu.Lock()
	fl := f.store(args.Path, body)
	m := f.meta(fl)
	f.mu.Unlock()
	writeJSON(w, 200, m)
}

func (f *Fake) sessionStart(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	id := "sess-" + randHex(6)
	f.mu.Lock()
	f.sessions[id] = &session{data: body}
	f.mu.Unlock()
	writeJSON(w, 200, map[string]string{"session_id": id})
}

type cursorArg struct {
	Cursor struct {
		SessionID string `json:"session_id"`
		Offset    int    `json:"offset"`
	} `json:"cursor"`
	Commit struct{ Path string } `json:"commit"`
}

func (f *Fake) appendChunk(w http.ResponseWriter, r *http.Request) (*session, cursorArg, bool) {
	var args cursorArg
	if err := apiArg(r, &args); err != nil {
		http.Error(w, "bad Dropbox-API-Arg", 400)
		return nil, args, false
	}
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.sessions[args.Cursor.SessionID]
	if s == nil {
		writeJSON(w, 409, map[string]any{"error_summary": "lookup_failed/not_found/"})
		return nil, args, false
	}
	if args.Cursor.Offset != len(s.data) {
		writeJSON(w, 409, map[string]any{"error_summary": "lookup_failed/incorrect_offset/", "error": map[string]any{"correct_offset": len(s.data)}})
		return nil, args, false
	}
	s.data = append(s.data, body...)
	return s, args, true
}

func (f *Fake) sessionAppend(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := f.appendChunk(w, r); ok {
		writeJSON(w, 200, nil)
	}
}

func (f *Fake) sessionFinish(w http.ResponseWriter, r *http.Request) {
	s, args, ok := f.appendChunk(w, r)
	if !ok {
		return
	}
	f.mu.Lock()
	delete(f.sessions, args.Cursor.SessionID)
	fl := f.store(args.Commit.Path, s.data)
	m := f.meta(fl)
	f.mu.Unlock()
	writeJSON(w, 200, m)
}

func (f *Fake) temporaryLink(w http.ResponseWriter, r *http.Request) {
	var args struct{ Path string }
	_ = json.NewDecoder(r.Body).Decode(&args)
	f.mu.Lock()
	fl := f.lookup(args.Path)
	f.mu.Unlock()
	if fl == nil {
		notFound(w, "path")
		return
	}
	writeJSON(w, 200, map[string]any{"metadata": f.meta(fl), "link": f.BaseURL + "/download/" + url.PathEscape(fl.id)})
}

func (f *Fake) download(w http.ResponseWriter, r *http.Request) {
	id, _ := url.PathUnescape(strings.TrimPrefix(r.URL.Path, "/download/"))
	f.mu.Lock()
	fl := f.files[id]
	f.mu.Unlock()
	if fl == nil {
		http.NotFound(w, r)
		return
	}
	http.ServeContent(w, r, fl.path, time.Time{}, bytes.NewReader(fl.content))
}

func (f *Fake) delete(w http.ResponseWriter, r *http.Request) {
	var args struct{ Path string }
	_ = json.NewDecoder(r.Body).Decode(&args)
	f.mu.Lock()
	fl := f.lookup(args.Path)
	if fl != nil {
		delete(f.files, fl.id)
		delete(f.byPath, strings.ToLower(fl.path))
	}
	f.mu.Unlock()
	if fl == nil {
		notFound(w, "path_lookup")
		return
	}
	writeJSON(w, 200, map[string]any{"metadata": f.meta(fl)})
}

func notFound(w http.ResponseWriter, prefix string) {
	writeJSON(w, 409, map[string]any{"error_summary": prefix + "/not_found/..", "error": map[string]any{".tag": prefix}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v == nil {
		_, _ = w.Write([]byte("null"))
		return
	}
	_ = json.NewEncoder(w).Encode(v)
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// String describes the fake (handy in logs).
func (f *Fake) String() string {
	return fmt.Sprintf("dropboxtest.Fake(%s, %d files)", f.BaseURL, f.FileCount())
}
