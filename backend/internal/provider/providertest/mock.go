// Package providertest is an in-memory provider.StorageProvider and
// provider.Connector for tests. It implements the interface contract (stable
// ids, idempotent uploads, ErrNeedsReauth after revocation, ErrInsufficientSpace
// when full, PKCE on the code exchange) without any network. One Mock stands for
// one provider account's storage: use a Mock per account in routing tests.
package providertest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sync"
	"time"

	"unicloud/internal/provider"
)

// DownloadURL prefixes every TemporaryURL the mock returns.
const DownloadURL = "https://storage.test/download/"

type file struct {
	id   string
	data []byte
}

// Mock is safe for concurrent use.
type Mock struct {
	mu         sync.Mutex
	files      map[string]file   // by name
	byID       map[string]string // id -> name
	tokens     map[string]bool   // refresh token -> valid
	challenges map[string]string // auth code -> PKCE challenge
	uploads    int
	fail       error
	seq        int
	capacity   int64
	hideQuota  bool
	noLinks    bool
}

func New() *Mock {
	return &Mock{
		files:      map[string]file{},
		byID:       map[string]string{},
		tokens:     map[string]bool{},
		challenges: map[string]string{},
		capacity:   2 << 30,
	}
}

var (
	_ provider.StorageProvider = (*Mock)(nil)
	_ provider.Connector       = (*Mock)(nil)
	_ provider.Downloader      = (*Mock)(nil)
	_ provider.RangeDownloader = (*Mock)(nil)
)

// IssueRefreshToken returns a valid refresh token, as a completed link would.
func (m *Mock) IssueRefreshToken() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.newTokenLocked()
}

func (m *Mock) newTokenLocked() string {
	m.seq++
	t := fmt.Sprintf("refresh-%d", m.seq)
	m.tokens[t] = true
	return t
}

// RevokeAll invalidates every refresh token, as if the user revoked access.
func (m *Mock) RevokeAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for t := range m.tokens {
		m.tokens[t] = false
	}
}

// SetFailure makes every storage call return err (nil restores normal
// behaviour). Use it to simulate an unavailable provider.
func (m *Mock) SetFailure(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fail = err
}

// SetCapacity sets the account's total space.
func (m *Mock) SetCapacity(bytes int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.capacity = bytes
}

// HideQuota makes Quota report no limit (a total of 0). Uploads still enforce
// the capacity, as when space disappears after a quota check.
func (m *Mock) HideQuota() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hideQuota = true
}

// File returns the stored content at name.
func (m *Mock) File(name string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.files[name]
	return f.data, ok
}

// FileCount is the number of stored files.
func (m *Mock) FileCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.files)
}

// Used is the number of bytes stored.
func (m *Mock) Used() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.usedLocked()
}

// Uploads counts uploads that actually stored bytes (idempotent hits on an
// existing file are not counted).
func (m *Mock) Uploads() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.uploads
}

func (m *Mock) usedLocked() int64 {
	var used int64
	for _, f := range m.files {
		used += int64(len(f.data))
	}
	return used
}

// check validates the account's token; callers hold m.mu.
func (m *Mock) check(account provider.Account) error {
	if m.fail != nil {
		return m.fail
	}
	if !m.tokens[account.RefreshToken] {
		return provider.ErrNeedsReauth
	}
	return nil
}

// --- provider.Connector ----------------------------------------------------

// AuthorizeURL returns the URL the provider would redirect back with after
// the user approves: it carries a fresh code and the given state.
func (m *Mock) AuthorizeURL(state, codeChallenge string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	code := fmt.Sprintf("code-%d", m.seq)
	m.challenges[code] = codeChallenge
	return "https://storage.test/authorize?" + url.Values{"code": {code}, "state": {state}}.Encode()
}

func (m *Mock) Exchange(_ context.Context, code, codeVerifier string) (provider.LinkResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	challenge, ok := m.challenges[code]
	delete(m.challenges, code) // codes are single-use
	sum := sha256.Sum256([]byte(codeVerifier))
	if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
		return provider.LinkResult{}, errors.New("providertest: invalid code or PKCE verifier")
	}
	token := m.newTokenLocked()
	return provider.LinkResult{RefreshToken: token, ExternalAccountID: "acct-" + token, DisplayName: "Test User"}, nil
}

func (m *Mock) Revoke(_ context.Context, account provider.Account) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tokens[account.RefreshToken] = false
	return nil
}

// --- provider.StorageProvider ----------------------------------------------

func (m *Mock) Upload(_ context.Context, account provider.Account, name string, r io.Reader, size int64) (string, error) {
	m.mu.Lock()
	if err := m.check(account); err != nil {
		m.mu.Unlock()
		return "", err
	}
	if f, ok := m.files[name]; ok && int64(len(f.data)) == size {
		m.mu.Unlock()
		return f.id, nil
	}
	if m.usedLocked()+size > m.capacity {
		m.mu.Unlock()
		return "", provider.ErrInsufficientSpace
	}
	m.mu.Unlock()

	data, err := io.ReadAll(io.LimitReader(r, size))
	if err != nil {
		return "", err
	}
	if int64(len(data)) != size {
		return "", fmt.Errorf("providertest: read %d bytes, want %d", len(data), size)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	id := fmt.Sprintf("id:%d", m.seq)
	m.files[name] = file{id: id, data: data}
	m.byID[id] = name
	m.uploads++
	return id, nil
}

// NoDirectLinks makes TemporaryURL return ErrNoDirectLink, like Google Drive,
// so originals are streamed with DownloadRange.
func (m *Mock) NoDirectLinks() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.noLinks = true
}

// DownloadRange returns a stored file's content; a "bytes=a-b" range returns
// that part with status 206.
func (m *Mock) DownloadRange(ctx context.Context, account provider.Account, remoteID, rangeHeader string) (provider.Content, error) {
	body, err := m.Download(ctx, account, remoteID)
	if err != nil {
		return provider.Content{}, err
	}
	data, _ := io.ReadAll(body)
	var start, end int
	if _, err := fmt.Sscanf(rangeHeader, "bytes=%d-%d", &start, &end); err == nil && start <= end && end < len(data) {
		part := data[start : end+1]
		return provider.Content{
			Body: io.NopCloser(bytes.NewReader(part)), Status: 206, ContentLength: int64(len(part)),
			ContentRange: fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)),
		}, nil
	}
	return provider.Content{Body: io.NopCloser(bytes.NewReader(data)), Status: 200, ContentLength: int64(len(data))}, nil
}

// Download returns a stored file's content.
func (m *Mock) Download(_ context.Context, account provider.Account, remoteID string) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.check(account); err != nil {
		return nil, err
	}
	name, ok := m.byID[remoteID]
	if !ok {
		return nil, provider.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(m.files[name].data)), nil
}

// Put stores a file directly, as if the user added it in the account outside
// Unicloud, and returns its id. Overwriting a name keeps its id, as Dropbox does.
func (m *Mock) Put(name string, data []byte) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := m.files[name].id
	if id == "" {
		m.seq++
		id = fmt.Sprintf("id:%d", m.seq)
	}
	m.files[name] = file{id: id, data: data}
	m.byID[id] = name
	return id
}

func (m *Mock) TemporaryURL(_ context.Context, account provider.Account, remoteID string) (string, time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.check(account); err != nil {
		return "", time.Time{}, err
	}
	if m.noLinks {
		return "", time.Time{}, provider.ErrNoDirectLink
	}
	if _, ok := m.byID[remoteID]; !ok {
		return "", time.Time{}, provider.ErrNotFound
	}
	return DownloadURL + url.PathEscape(remoteID), time.Now().Add(4 * time.Hour), nil
}

func (m *Mock) Delete(_ context.Context, account provider.Account, remoteID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.check(account); err != nil {
		return err
	}
	name, ok := m.byID[remoteID]
	if !ok {
		return provider.ErrNotFound
	}
	delete(m.byID, remoteID)
	delete(m.files, name)
	return nil
}

func (m *Mock) Quota(_ context.Context, account provider.Account) (int64, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.check(account); err != nil {
		return 0, 0, err
	}
	if m.hideQuota {
		return m.usedLocked(), 0, nil
	}
	return m.usedLocked(), m.capacity, nil
}
