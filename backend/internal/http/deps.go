package httpapi

import (
	"runtime/debug"

	"unicloud/internal/auth"
	"unicloud/internal/media"
	"unicloud/internal/provider"
)

// Deps are the services the handlers use.
type Deps struct {
	Signer    *auth.Signer
	Accounts  *provider.Accounts
	Providers provider.Registry
	// Connectors run the OAuth flow, keyed by provider name. A provider in
	// Providers but missing here is not configured (no app credentials).
	Connectors map[string]provider.Connector
	Media      *media.Service
	// Wake nudges in-process workers when new work may be available (optional).
	Wake func()
}

// Notify wakes the workers, if any run in this process.
func (d Deps) Notify() {
	if d.Wake != nil {
		d.Wake()
	}
}

func debugStack() []byte { return debug.Stack() }
