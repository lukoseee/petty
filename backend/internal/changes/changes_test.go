package changes

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"unicloud/internal/provider"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

type countingSyncer struct {
	mu    sync.Mutex
	calls map[uuid.UUID]int
}

func (s *countingSyncer) SyncAccount(_ context.Context, id uuid.UUID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[id]++
	return nil
}

func (s *countingSyncer) count(id uuid.UUID) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[id]
}

func TestDispatcherDebouncesPerAccount(t *testing.T) {
	syncer := &countingSyncer{calls: map[uuid.UUID]int{}}
	d := NewSyncDispatcher(discard, syncer, 50*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = d.Run(ctx) }()

	a, b := uuid.New(), uuid.New()
	// A burst for a, spread over longer than one debounce period (each event
	// restarts it), plus one event for b.
	for range 5 {
		d.Dispatch(AccountChanged{Provider: "dropbox", ProviderAccountID: a})
		time.Sleep(20 * time.Millisecond)
	}
	d.Dispatch(AccountChanged{Provider: "dropbox", ProviderAccountID: b})

	deadline := time.Now().Add(2 * time.Second)
	for (syncer.count(a) == 0 || syncer.count(b) == 0) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond) // a second sync would have happened by now
	if syncer.count(a) != 1 || syncer.count(b) != 1 {
		t.Fatalf("syncs: a=%d b=%d, want 1 each", syncer.count(a), syncer.count(b))
	}

	// A later event syncs again.
	d.Dispatch(AccountChanged{Provider: "dropbox", ProviderAccountID: a})
	for syncer.count(a) < 2 && time.Now().Before(deadline.Add(time.Second)) {
		time.Sleep(10 * time.Millisecond)
	}
	if syncer.count(a) != 2 {
		t.Fatalf("syncs for a after a new event = %d, want 2", syncer.count(a))
	}
}

// fakeStore is an AccountStore with one account.
type fakeStore struct {
	acct    provider.LinkedAccount
	cursors []string
}

func (s *fakeStore) MarkNeedsReauth(_ context.Context, _ uuid.UUID) error {
	s.acct.Status = provider.StatusNeedsReauth
	return nil
}

func (s *fakeStore) SetFolderTrashed(_ context.Context, _ uuid.UUID, trashed bool) error {
	s.acct.FolderTrashed = trashed
	return nil
}

func (s *fakeStore) Get(_ context.Context, id uuid.UUID) (provider.LinkedAccount, error) {
	if id != s.acct.ID {
		return provider.LinkedAccount{}, provider.ErrNotLinked
	}
	return s.acct, nil
}

func (s *fakeStore) SaveSyncCursor(_ context.Context, _ uuid.UUID, cursor string) error {
	s.cursors = append(s.cursors, cursor)
	s.acct.SyncCursor = cursor
	return nil
}

// fakeSource serves pages keyed by the cursor they are requested with.
type fakeSource struct {
	pages  map[string]provider.Delta
	reset  map[string]bool
	asked  []string
	revoke bool // every Delta call fails with ErrNeedsReauth
}

// statingSource is a fakeSource for a provider like Google Drive, which can
// tell where its folder is.
type statingSource struct {
	*fakeSource
	state provider.FolderState
}

func (s statingSource) FolderState(context.Context, provider.Account, string) (provider.FolderState, error) {
	return s.state, nil
}

// clearingSource is a fakeSource for a provider like Dropbox, where lost
// access clears the library.
type clearingSource struct{ *fakeSource }

func (clearingSource) AccessLossClearsLibrary() bool { return true }

func (s *fakeSource) Delta(_ context.Context, _ provider.Account, cursor string) (provider.Delta, error) {
	s.asked = append(s.asked, cursor)
	if s.revoke {
		return provider.Delta{}, provider.ErrNeedsReauth
	}
	if s.reset[cursor] {
		return provider.Delta{}, provider.ErrCursorReset
	}
	return s.pages[cursor], nil
}

type collect struct {
	changes []provider.Change
	forgot  int
}

func (c *collect) ForgetAccountFiles(context.Context, provider.LinkedAccount) error {
	c.forgot++
	return nil
}

func (c *collect) Apply(_ context.Context, _ provider.LinkedAccount, ch []provider.Change) error {
	c.changes = append(c.changes, ch...)
	return nil
}

func TestDeltaSyncerPagesAndSavesCursor(t *testing.T) {
	id := uuid.New()
	store := &fakeStore{acct: provider.LinkedAccount{Account: provider.Account{ID: id, Provider: "dropbox"}, Status: provider.StatusActive, SyncCursor: "c1"}}
	src := &fakeSource{pages: map[string]provider.Delta{
		"c1": {Changes: []provider.Change{{Path: "/a.jpg"}}, Cursor: "c2", HasMore: true},
		"c2": {Changes: []provider.Change{{Path: "/b.jpg", Deleted: true}}, Cursor: "c3"},
	}}
	h := &collect{}
	s := NewDeltaSyncer(discard, store, map[string]provider.DeltaSource{"dropbox": src}, h)

	if err := s.SyncAccount(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if len(h.changes) != 2 || store.acct.SyncCursor != "c3" {
		t.Fatalf("changes=%+v cursor=%q", h.changes, store.acct.SyncCursor)
	}
	// Unknown account and provider without a DeltaSource: nothing happens.
	if err := s.SyncAccount(context.Background(), uuid.New()); err != nil {
		t.Fatal(err)
	}
}

func TestDeltaSyncerRestartsAfterCursorReset(t *testing.T) {
	id := uuid.New()
	store := &fakeStore{acct: provider.LinkedAccount{Account: provider.Account{ID: id, Provider: "dropbox"}, Status: provider.StatusActive, SyncCursor: "old"}}
	src := &fakeSource{
		reset: map[string]bool{"old": true},
		pages: map[string]provider.Delta{"": {Changes: []provider.Change{{Path: "/a.jpg"}}, Cursor: "fresh"}},
	}
	s := NewDeltaSyncer(discard, store, map[string]provider.DeltaSource{"dropbox": src}, &collect{})
	if err := s.SyncAccount(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if store.acct.SyncCursor != "fresh" || len(src.asked) != 2 || src.asked[1] != "" {
		t.Fatalf("cursor=%q asked=%q", store.acct.SyncCursor, src.asked)
	}
}

func TestDeltaSyncerSkipsInactiveAccounts(t *testing.T) {
	id := uuid.New()
	store := &fakeStore{acct: provider.LinkedAccount{Account: provider.Account{ID: id, Provider: "dropbox"}, Status: provider.StatusNeedsReauth}}
	src := &fakeSource{}
	s := NewDeltaSyncer(discard, store, map[string]provider.DeltaSource{"dropbox": src}, &collect{})
	if err := s.SyncAccount(context.Background(), id); err != nil || len(src.asked) != 0 {
		t.Fatalf("err=%v asked=%q; want no delta call", err, src.asked)
	}
}

type lister []provider.LinkedAccount

func (l lister) List(context.Context) ([]provider.LinkedAccount, error) { return l, nil }

type sink struct{ events []AccountChanged }

func (s *sink) Dispatch(ev AccountChanged) { s.events = append(s.events, ev) }

func TestPollerEmitsForEveryAccount(t *testing.T) {
	a := provider.LinkedAccount{Account: provider.Account{ID: uuid.New(), Provider: "dropbox"}}
	b := provider.LinkedAccount{Account: provider.Account{ID: uuid.New(), Provider: "onedrive"}}
	s := &sink{}
	NewPoller(discard, lister{a, b}, s, nil, time.Hour).Poll(context.Background())
	if len(s.events) != 2 || s.events[0].ProviderAccountID != a.ID || s.events[1].Provider != "onedrive" {
		t.Fatalf("events = %+v", s.events)
	}
}

func TestPollerChecksAccessOfActiveAccountsOnly(t *testing.T) {
	active := provider.LinkedAccount{Account: provider.Account{ID: uuid.New(), Provider: "dropbox"}, Status: provider.StatusActive}
	flagged := provider.LinkedAccount{Account: provider.Account{ID: uuid.New(), Provider: "dropbox"}, Status: provider.StatusNeedsReauth}
	other := provider.LinkedAccount{Account: provider.Account{ID: uuid.New(), Provider: "gdrive"}, Status: provider.StatusActive}
	s := &sink{}
	p := NewPoller(discard, lister{active, flagged, other}, s, nil, time.Hour)
	p.CheckAccessEvery(time.Minute, "dropbox")
	p.checkAccess(context.Background())
	if len(s.events) != 1 || s.events[0].ProviderAccountID != active.ID {
		t.Fatalf("events = %+v; want only the active Dropbox account", s.events)
	}
}

func TestLostAccessMarksAccountAndClearsOnlyWhereFolderIsGone(t *testing.T) {
	newAcct := func() *fakeStore {
		return &fakeStore{acct: provider.LinkedAccount{Account: provider.Account{ID: uuid.New(), Provider: "p"}, Status: provider.StatusActive, SyncCursor: "c1"}}
	}

	// A provider whose tokens also expire for ordinary reasons: flagged, kept.
	store, h := newAcct(), &collect{}
	s := NewDeltaSyncer(discard, store, map[string]provider.DeltaSource{"p": &fakeSource{revoke: true}}, h)
	if err := s.SyncAccount(context.Background(), store.acct.ID); err != nil {
		t.Fatal(err)
	}
	if store.acct.Status != provider.StatusNeedsReauth || h.forgot != 0 || store.acct.SyncCursor != "c1" {
		t.Fatalf("status=%s forgot=%d cursor=%q; want flagged, kept", store.acct.Status, h.forgot, store.acct.SyncCursor)
	}

	// Dropbox-like: flagged, library cleared, cursor reset for a full relist.
	store, h = newAcct(), &collect{}
	src := clearingSource{&fakeSource{revoke: true}}
	s = NewDeltaSyncer(discard, store, map[string]provider.DeltaSource{"p": src}, h)
	if err := s.SyncAccount(context.Background(), store.acct.ID); err != nil {
		t.Fatal(err)
	}
	if store.acct.Status != provider.StatusNeedsReauth || h.forgot != 1 || store.acct.SyncCursor != "" {
		t.Fatalf("status=%s forgot=%d cursor=%q; want flagged, cleared", store.acct.Status, h.forgot, store.acct.SyncCursor)
	}

	// Access already lost elsewhere (e.g. an upload): the next sync still clears.
	store, h = newAcct(), &collect{}
	store.acct.Status = provider.StatusNeedsReauth
	src = clearingSource{&fakeSource{}}
	s = NewDeltaSyncer(discard, store, map[string]provider.DeltaSource{"p": src}, h)
	if err := s.SyncAccount(context.Background(), store.acct.ID); err != nil {
		t.Fatal(err)
	}
	if h.forgot != 1 || len(src.asked) != 0 {
		t.Fatalf("forgot=%d asked=%q; want cleared without a delta call", h.forgot, src.asked)
	}
}

func TestFolderStateDrivesSync(t *testing.T) {
	newAcct := func(status string, trashed bool) *fakeStore {
		return &fakeStore{acct: provider.LinkedAccount{
			Account: provider.Account{ID: uuid.New(), Provider: "p"}, Status: status, SyncCursor: "f|c1", FolderTrashed: trashed,
		}}
	}
	run := func(store *fakeStore, state provider.FolderState) (*collect, *fakeSource) {
		t.Helper()
		h, src := &collect{}, &fakeSource{pages: map[string]provider.Delta{"f|c1": {Cursor: "f|c2"}}}
		s := NewDeltaSyncer(discard, store, map[string]provider.DeltaSource{"p": statingSource{src, state}}, h)
		if err := s.SyncAccount(context.Background(), store.acct.ID); err != nil {
			t.Fatal(err)
		}
		return h, src
	}

	// Permanently deleted: disconnected and cleared (also if an upload
	// flagged the account first).
	for _, status := range []string{provider.StatusActive, provider.StatusNeedsReauth} {
		store := newAcct(status, false)
		h, src := run(store, provider.FolderGone)
		if store.acct.Status != provider.StatusNeedsReauth || h.forgot != 1 || store.acct.SyncCursor != "" || len(src.asked) != 0 {
			t.Fatalf("gone (%s): status=%s forgot=%d cursor=%q asked=%v", status, store.acct.Status, h.forgot, store.acct.SyncCursor, src.asked)
		}
	}

	// In the trash: hidden, still connected, nothing forgotten, no delta.
	store := newAcct(provider.StatusActive, false)
	h, src := run(store, provider.FolderTrashed)
	if !store.acct.FolderTrashed || store.acct.Status != provider.StatusActive || h.forgot != 0 || len(src.asked) != 0 {
		t.Fatalf("trashed: hidden=%v status=%s forgot=%d asked=%v", store.acct.FolderTrashed, store.acct.Status, h.forgot, src.asked)
	}

	// Restored: shown again and synced.
	h, src = run(store, provider.FolderPresent)
	if store.acct.FolderTrashed || len(src.asked) != 1 || store.acct.SyncCursor != "f|c2" {
		t.Fatalf("restored: hidden=%v asked=%v cursor=%q", store.acct.FolderTrashed, src.asked, store.acct.SyncCursor)
	}

	// Flagged for another reason (an expired token), folder present: kept.
	store = newAcct(provider.StatusNeedsReauth, false)
	if h, _ = run(store, provider.FolderPresent); h.forgot != 0 {
		t.Fatalf("expired token: forgot=%d, want kept", h.forgot)
	}
}
