package changes

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
)

// DefaultDebounce collapses a burst of notifications for one account into a
// single sync.
const DefaultDebounce = 5 * time.Second

// SyncDispatcher debounces events per account and runs the Syncer for each
// account in one worker goroutine. It is the in-process Dispatcher: nothing
// survives a restart, which the fallback Poller makes up for.
type SyncDispatcher struct {
	log      *slog.Logger
	syncer   Syncer
	debounce time.Duration

	mu     sync.Mutex
	timers map[uuid.UUID]*time.Timer
	ready  chan uuid.UUID
}

var _ Dispatcher = (*SyncDispatcher)(nil)

// NewSyncDispatcher returns a dispatcher; call Run to start syncing.
func NewSyncDispatcher(log *slog.Logger, syncer Syncer, debounce time.Duration) *SyncDispatcher {
	return &SyncDispatcher{
		log:      log,
		syncer:   syncer,
		debounce: debounce,
		timers:   map[uuid.UUID]*time.Timer{},
		ready:    make(chan uuid.UUID, 256),
	}
}

// Dispatch schedules a sync of the account once no further event for it has
// arrived for the debounce period. It never blocks.
func (d *SyncDispatcher) Dispatch(ev AccountChanged) {
	id := ev.ProviderAccountID
	d.mu.Lock()
	defer d.mu.Unlock()
	if t, ok := d.timers[id]; ok {
		t.Reset(d.debounce)
		return
	}
	d.timers[id] = time.AfterFunc(d.debounce, func() {
		d.mu.Lock()
		delete(d.timers, id)
		d.mu.Unlock()
		select {
		case d.ready <- id:
		default:
			// Only with hundreds of accounts syncing at once; the next
			// event or the fallback poll picks the account up again.
			d.log.Warn("sync queue full; dropping change event", "account_id", id)
		}
	})
}

// Run syncs accounts as their debounce periods end, until ctx is cancelled.
func (d *SyncDispatcher) Run(ctx context.Context) error {
	defer d.stopTimers()
	for {
		select {
		case <-ctx.Done():
			return nil
		case id := <-d.ready:
			if err := d.syncer.SyncAccount(ctx, id); err != nil && ctx.Err() == nil {
				d.log.Warn("account sync failed", "account_id", id, "err", err)
			}
		}
	}
}

func (d *SyncDispatcher) stopTimers() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, t := range d.timers {
		t.Stop()
		delete(d.timers, id)
	}
}
