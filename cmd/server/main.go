// Command server runs the booking website and its JSON API.
//
// Settings come from environment variables:
//
//	DATABASE_URL         PostgreSQL connection string (required)
//	PORT                 port to listen on, default 8080
//	COOKIE_SECURE        "true" to send the session cookie over HTTPS only;
//	                     leave unset for http://localhost
//	TRUST_PROXY          "true" when behind a reverse proxy that sets
//	                     X-Forwarded-For (Fly.io, Render, nginx)
//	SMTP_ADDR            mail server host:port; unset prints emails to the log
//	SMTP_USERNAME        mail server login, if it needs one
//	SMTP_PASSWORD
//	SMTP_FROM            sender, e.g. The Initiative Portal <no-reply@example.com>
//	DEMO_WEBHOOK_SECRET  key that signs demo payment webhooks; a random one
//	                     is made at start when unset
//	LOG_FORMAT           "json" for one JSON object per line (for log services)
package main

import (
	"context"
	"crypto/rand"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Zen-107/The-Initiative-Portal/internal/auth"
	"github.com/Zen-107/The-Initiative-Portal/internal/booking"
	"github.com/Zen-107/The-Initiative-Portal/internal/database"
	"github.com/Zen-107/The-Initiative-Portal/internal/httpapi"
	"github.com/Zen-107/The-Initiative-Portal/internal/mail"
	"github.com/Zen-107/The-Initiative-Portal/internal/payment"
)

func main() {
	if os.Getenv("LOG_FORMAT") == "json" {
		// log.Printf calls elsewhere go through this handler too.
		slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	}

	url := os.Getenv("DATABASE_URL")
	if url == "" {
		log.Fatal("DATABASE_URL is not set, e.g. postgres://portal:portal@localhost:5432/portal?sslmode=disable")
	}

	// ctx ends on Ctrl+C or when the host asks the app to stop (SIGTERM).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := database.Open(ctx, url)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()

	users, err := auth.NewStore(pool)
	if err != nil {
		log.Fatal(err)
	}
	bookings := booking.NewPostgresStore(pool)

	var mailer mail.Mailer = mail.Log{}
	if addr := os.Getenv("SMTP_ADDR"); addr != "" {
		from := os.Getenv("SMTP_FROM")
		if from == "" {
			from = "The Initiative Portal <no-reply@portal.test>"
		}
		mailer = mail.SMTP{
			Addr:     addr,
			Username: os.Getenv("SMTP_USERNAME"),
			Password: os.Getenv("SMTP_PASSWORD"),
			From:     from,
		}
	} else {
		slog.Warn("SMTP_ADDR not set: emails are printed to this log instead of sent")
	}

	secret := []byte(os.Getenv("DEMO_WEBHOOK_SECRET"))
	if len(secret) == 0 {
		secret = make([]byte, 32)
		rand.Read(secret)
	}
	payments := payment.NewService(pool, payment.Demo{Secret: secret})

	api := httpapi.New(httpapi.Config{
		Bookings:      bookings,
		Users:         users,
		Payments:      payments,
		Mailer:        mailer,
		SecureCookies: os.Getenv("COOKIE_SECURE") == "true",
		TrustProxy:    os.Getenv("TRUST_PROXY") == "true",
	})

	// Release tables whose 15-minute hold ran out without payment.
	go bookings.RunExpiry(ctx, 30*time.Second, log.Printf)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	srv := &http.Server{
		Addr:    ":" + port,
		Handler: logRequests(api),
		// Without these, a client that opens a connection and sends nothing
		// would hold it open forever.
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		<-ctx.Done()
		// Stop taking new requests and give the ones running 10 seconds to
		// finish, so a deploy never cuts a payment off halfway.
		slog.Info("shutting down")
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()

	slog.Info("server running", "url", "http://localhost:"+port)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

// statusWriter remembers the status code for the request log.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		if r.URL.Path == "/healthz" || len(r.URL.Path) > 7 && r.URL.Path[:8] == "/static/" {
			return
		}
		slog.Info("request", "method", r.Method, "path", r.URL.Path, "status", sw.status,
			"ms", time.Since(start).Milliseconds())
	})
}
