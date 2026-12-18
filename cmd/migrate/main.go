// Command migrate updates the database schema and loads sample data.
//
//	go run ./cmd/migrate up       apply every migration not applied yet
//	go run ./cmd/migrate down     undo the last migration
//	go run ./cmd/migrate status   list migrations and whether each is applied
//	go run ./cmd/migrate seed     load sample tables, opening hours and games
//
// It reads the connection string from DATABASE_URL.
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/Zen-107/The-Initiative-Portal/internal/database"
)

func main() {
	log.SetFlags(0)
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: migrate up|down|status|reset|seed")
		os.Exit(2)
	}
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		log.Fatal("DATABASE_URL is not set, e.g. postgres://portal:portal@localhost:5432/portal?sslmode=disable")
	}

	ctx := context.Background()
	command := os.Args[1]

	var err error
	if command == "seed" {
		err = database.Seed(ctx, url)
	} else {
		err = database.Migrate(ctx, url, command)
	}
	if err != nil {
		log.Fatalf("migrate %s: %v", command, err)
	}
	log.Printf("migrate %s: done", command)
}
