// Package database opens connections to PostgreSQL and applies the schema
// migrations and seed data embedded in package db.
package database

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" driver for database/sql, which goose needs
	"github.com/pressly/goose/v3"

	"github.com/Zen-107/The-Initiative-Portal/db"
)

// Open connects a pool and checks the database answers before returning.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to database: %w", err)
	}
	return pool, nil
}

// Migrate runs a goose command ("up", "down", "status", "reset", ...) with
// the migrations compiled into the program.
func Migrate(ctx context.Context, url, command string) error {
	conn, err := sql.Open("pgx", url)
	if err != nil {
		return err
	}
	defer conn.Close()

	goose.SetBaseFS(db.Migrations)
	if err := goose.SetDialect("postgres"); err != nil {
		return err
	}
	return goose.RunContext(ctx, command, conn, "migrations")
}

// Seed loads the sample data in db/seed. Every seed file is written so it
// can run more than once without making duplicates.
func Seed(ctx context.Context, url string) error {
	conn, err := sql.Open("pgx", url)
	if err != nil {
		return err
	}
	defer conn.Close()

	files, err := fs.Glob(db.Seed, "seed/*.sql")
	if err != nil {
		return err
	}
	for _, name := range files {
		script, err := fs.ReadFile(db.Seed, name)
		if err != nil {
			return err
		}
		// With no arguments pgx sends the text as is, so one file may hold
		// many statements.
		if _, err := conn.ExecContext(ctx, string(script)); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}
