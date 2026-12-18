// Command server runs the booking website and its JSON API.
//
// Settings come from environment variables:
//
//	DATABASE_URL    PostgreSQL connection string (required)
//	PORT            port to listen on, default 8080
//	COOKIE_SECURE   "true" to send the session cookie over HTTPS only;
//	                leave unset for http://localhost
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/Zen-107/The-Initiative-Portal/internal/auth"
	"github.com/Zen-107/The-Initiative-Portal/internal/booking"
	"github.com/Zen-107/The-Initiative-Portal/internal/database"
	"github.com/Zen-107/The-Initiative-Portal/internal/httpapi"
)

func main() {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		log.Fatal("DATABASE_URL is not set, e.g. postgres://portal:portal@localhost:5432/portal?sslmode=disable")
	}

	ctx := context.Background()
	pool, err := database.Open(ctx, url)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()

	users, err := auth.NewStore(pool)
	if err != nil {
		log.Fatal(err)
	}

	handler := httpapi.New(httpapi.Config{
		Bookings:      booking.NewPostgresStore(pool),
		Users:         users,
		SecureCookies: os.Getenv("COOKIE_SECURE") == "true",
		WebDir:        "./web",
	})

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	srv := &http.Server{
		Addr:    ":" + port,
		Handler: handler,
		// Without these, a client that opens a connection and sends nothing
		// would hold it open forever.
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	log.Printf("Server running on http://localhost:%s", port)
	if err := srv.ListenAndServe(); err != nil {
		log.Print(err)
	}
}
