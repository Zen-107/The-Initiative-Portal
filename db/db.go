// Package db holds the SQL files and compiles them into the program, so a
// built binary can migrate a database without the db/ folder next to it.
package db

import "embed"

// Migrations are applied in order by goose. Each file has an Up and a Down part.
//
//go:embed migrations/*.sql
var Migrations embed.FS

// Seed holds sample data for local development.
//
//go:embed seed/*.sql
var Seed embed.FS
