package httpapi

import (
	"runtime/debug"

	"unicloud/internal/auth"
)

// Deps are the services the handlers use.
type Deps struct {
	Auth *auth.Service
}

func debugStack() []byte { return debug.Stack() }
