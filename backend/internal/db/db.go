// Package db holds the goose migrations and the sqlc-generated queries (package dbq).
package db

import "embed"

//go:generate sqlc generate

// Migrations are embedded so the server binary can migrate on startup.
//
//go:embed migrations/*.sql
var Migrations embed.FS
