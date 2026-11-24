package changes

import (
	"context"
	"log/slog"
	"slices"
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

	// Providers checked more often, see CheckAccessEvery.
	accessCheck     time.Duration
	accessProviders []string
}

func NewPoller(log *slog.Logger, accounts AccountLister, sink Dispatcher, notifiers []ChangeNotifier, interval time.Duration) *Poller {
	return &Poller{log: log, accounts: accounts, sink: sink, notifiers: notifiers, interval: interval}
}

// CheckAccessEvery also emits AccountChanged every interval for the active
// accounts of the given providers. It is for providers that send no
// notification when access is lost: Dropbox unlinks the app when its folder
// is deleted, and no webhook follows, so only a sync finds out.
func (p *Poller) CheckAccessEvery(interval time.Duration, providers ...string) {
	p.accessCheck, p.accessProviders = interval, providers
}

// Run polls until ctx is cancelled.
func (p *Poller) Run(ctx context.Context) error {
	t := time.NewTicker(p.interval)
	defer t.Stop()
	var check <-chan time.Time
	if p.accessCheck > 0 && len(p.accessProviders) > 0 {
		c := time.NewTicker(p.accessCheck)
		defer c.Stop()
		check = c.C
	}
	p.Poll(ctx)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			p.Poll(ctx)
		case <-check:
			p.checkAccess(ctx)
		}
	}
}

// checkAccess emits AccountChanged for the active accounts of accessProviders.
func (p *Poller) checkAccess(ctx context.Context) {
	accounts, err := p.accounts.List(ctx)
	if err != nil {
		if ctx.Err() == nil {
			p.log.Warn("list accounts for access check", "err", err)
		}
		return
	}
	for _, a := range accounts {
		if a.Status == provider.StatusActive && slices.Contains(p.accessProviders, a.Provider) {
			p.sink.Dispatch(AccountChanged{Provider: a.Provider, ProviderAccountID: a.ID})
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
