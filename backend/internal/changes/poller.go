package changes

import (
	"context"
	"log/slog"
	"time"

	"unicloud/internal/provider"
)

// AccountLister lists linked accounts (provider.Accounts implements it).
type AccountLister interface {
	List(ctx context.Context) ([]provider.LinkedAccount, error)
}

// Poller is the fallback for missed notifications: on start and then every
// interval it emits AccountChanged for every linked account, and renews the
// notifiers' subscriptions.
type Poller struct {
	log       *slog.Logger
	accounts  AccountLister
	sink      Dispatcher
	notifiers []ChangeNotifier
	interval  time.Duration
}

func NewPoller(log *slog.Logger, accounts AccountLister, sink Dispatcher, notifiers []ChangeNotifier, interval time.Duration) *Poller {
	return &Poller{log: log, accounts: accounts, sink: sink, notifiers: notifiers, interval: interval}
}

// Run polls until ctx is cancelled.
func (p *Poller) Run(ctx context.Context) error {
	t := time.NewTicker(p.interval)
	defer t.Stop()
	for {
		p.Poll(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Poll emits AccountChanged for every linked account and renews subscriptions.
func (p *Poller) Poll(ctx context.Context) {
	for _, n := range p.notifiers {
		if err := n.RenewSubscriptions(ctx); err != nil && ctx.Err() == nil {
			p.log.Warn("renew change subscriptions", "provider", n.Name(), "err", err)
		}
	}
	accounts, err := p.accounts.List(ctx)
	if err != nil {
		if ctx.Err() == nil {
			p.log.Warn("list accounts for change poll", "err", err)
		}
		return
	}
	for _, a := range accounts {
		p.sink.Dispatch(AccountChanged{Provider: a.Provider, ProviderAccountID: a.ID})
	}
}
