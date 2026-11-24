// Package provider defines the storage-provider abstraction. Each cloud
// (Dropbox today) is an adapter implementing StorageProvider and Connector.
package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"
)

// Account is a linked provider account with its decrypted refresh token.
// It is passed to adapters, which handle access-token refresh internally.
type Account struct {
	ID           uuid.UUID
	Provider     string
	RefreshToken string
}

// StorageProvider stores originals in a user's cloud account. Providers implement this.
type StorageProvider interface {
	// Upload stores r (exactly size bytes) at name and returns the provider's
	// stable file id. It is idempotent: if a complete file already exists at
	// name, its id is returned without re-uploading. It returns
	// ErrInsufficientSpace when the account has no room for the file.
	Upload(ctx context.Context, account Account, name string, r io.Reader, size int64) (remoteID string, err error)
	// TemporaryURL returns a short-lived direct download link.
	TemporaryURL(ctx context.Context, account Account, remoteID string) (url string, expires time.Time, err error)
	// Delete removes the file. Deleting a missing file is not an error.
	Delete(ctx context.Context, account Account, remoteID string) error
	// Quota returns used and total bytes for the account. A total of 0 means
	// the provider does not report a limit for this account.
	Quota(ctx context.Context, account Account) (used, total int64, err error)
}

// LinkResult is what a successful OAuth exchange yields.
type LinkResult struct {
	RefreshToken      string
	ExternalAccountID string
	DisplayName       string
}

// Connector performs the OAuth linking flow for a provider. providers implement this.
type Connector interface {
	// AuthorizeURL is where the user grants access. codeChallenge is the
	// PKCE S256 challenge.
	AuthorizeURL(state, codeChallenge string) string
	// Exchange trades an authorization code for tokens and account details.
	Exchange(ctx context.Context, code, codeVerifier string) (LinkResult, error)
	// Revoke invalidates the account's tokens (best effort on unlink).
	Revoke(ctx context.Context, account Account) error
}

// DeltaSource lists what changed in an account since a cursor. It is separate
// from change notification (package changes): notifiers only say *that* an
// account changed; the sync worker then calls Delta to find out *what*.
type DeltaSource interface {
	// Delta returns changes after cursor ("" means from the beginning: every
	// existing file is returned as a change) and the cursor to continue from.
	// It returns ErrCursorReset when the cursor is no longer valid.
	Delta(ctx context.Context, account Account, cursor string) (Delta, error)
}

// Delta is one page of changes.
type Delta struct {
	Changes []Change
	Cursor  string
	// HasMore means more changes are available right away: call Delta again
	// with Cursor.
	HasMore bool
}

// Change is one file that was added, modified or deleted at the provider.
type Change struct {
	Path     string
	RemoteID string // empty for deletions on providers that only report paths
	Size     int64
	Deleted  bool
}

// ErrFolderGone means the folder the app stores originals in was permanently
// deleted, which disconnects the account (like a revoked token): it is flagged
// for reconnecting and its library entries are removed. It wraps
// ErrNeedsReauth, so everything that handles that handles this too.
var ErrFolderGone = fmt.Errorf("%w: storage folder deleted", ErrNeedsReauth)

// ErrFolderTrashed means the app's folder is in the provider's trash: uploads
// to the account wait (like a full account) until it is restored.
var ErrFolderTrashed = errors.New("provider: storage folder is in the trash")

// FolderState is where the app's folder is.
type FolderState int

const (
	FolderPresent FolderState = iota // or not created yet
	FolderTrashed                    // in the trash / recycle bin: restorable
	FolderGone                       // permanently deleted
)

// FolderStater is implemented by providers that can tell, with a valid token,
// whether the app's folder recorded in a sync cursor is present, in the trash,
// or permanently deleted (Google Drive, OneDrive). The sync worker checks it
// before every sync: a trashed folder hides the account's files until it is
// restored; a deleted one disconnects the account.
type FolderStater interface {
	FolderState(ctx context.Context, account Account, cursor string) (FolderState, error)
}

// AccessLossClearsLibrary is implemented by providers where losing access
// usually means the app's folder was deleted (deleting a Dropbox app folder
// unlinks the app). When the sync worker finds the account's access gone, it
// removes the account's library entries; reconnecting lists the folder again
// and re-imports whatever is still there.
type AccessLossClearsLibrary interface {
	AccessLossClearsLibrary() bool
}

// Downloader streams an original back from the provider (used to import files
// added directly in the account). The caller closes the reader.
type Downloader interface {
	Download(ctx context.Context, account Account, remoteID string) (io.ReadCloser, error)
}

// ErrNoDirectLink is returned by TemporaryURL for providers that cannot hand
// out a link the browser can open without credentials (Google Drive). The
// original is then streamed through the server with a RangeDownloader.
var ErrNoDirectLink = errors.New("provider: no direct download link")

// Content is a streamed original, possibly partial (a Range request).
type Content struct {
	Body io.ReadCloser
	// Status is 200, or 206 with ContentRange set.
	Status        int
	ContentLength int64 // -1 if unknown
	ContentRange  string
}

// RangeDownloader streams an original with an optional HTTP Range header
// value, for providers without direct links (see ErrNoDirectLink).
type RangeDownloader interface {
	DownloadRange(ctx context.Context, account Account, remoteID, rangeHeader string) (Content, error)
}

// ErrCursorReset means a delta cursor expired; sync again from "".
var ErrCursorReset = errors.New("provider: delta cursor reset")

// TokenStore saves a replacement refresh token for a linked account. Adapters
// for providers that issue a new refresh token on every refresh (OneDrive)
// call it so the stored token never ages out.
type TokenStore interface {
	SaveRefreshToken(ctx context.Context, accountID uuid.UUID, refreshToken string) error
}

// ErrNeedsReauth means the stored credentials no longer work and the user
// must reconnect the account. It is not a transient failure.
var ErrNeedsReauth = errors.New("provider: account needs re-authorization")

// ErrNotFound means the remote file does not exist.
var ErrNotFound = errors.New("provider: file not found")

// ErrInsufficientSpace means the account has no room for the file.
var ErrInsufficientSpace = errors.New("provider: insufficient space")

// RateLimitError is returned when the provider throttles us.
type RateLimitError struct {
	RetryAfter time.Duration
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("provider: rate limited, retry after %s", e.RetryAfter)
}

// Registry maps provider names (provider_accounts.provider) to adapters.
type Registry map[string]StorageProvider

// For returns the adapter for the account's provider.
func (r Registry) For(account Account) (StorageProvider, error) {
	p, ok := r[account.Provider]
	if !ok {
		return nil, fmt.Errorf("provider: no adapter registered for %q", account.Provider)
	}
	return p, nil
}
