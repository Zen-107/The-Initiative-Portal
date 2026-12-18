# The Initiative Portal

A table-booking system for a board game cafe, written in Go.
Customers see which tables are free, book a time slot and pay a deposit;
staff manage tables, bookings and payments from an admin side.

I am building this project to learn Go in depth, so the whole stack is Go:
the HTTP server, the booking logic, and the web pages (rendered by Go
templates with htmx).

> **Status: early.** Bookings and accounts are stored in PostgreSQL;
> payments and the real web pages are next. The plan is in
> [docs/roadmap.md](docs/roadmap.md).

## What works today

| Method and path | Who | What it does |
|---|---|---|
| `POST /api/auth/register` | anyone | create a customer account, log in, and email a 6-digit code |
| `POST /api/auth/verify-email` | logged in | enter the code (`{"code": "042917"}`); needed before booking |
| `POST /api/auth/verify-email/resend` | logged in | send a new code; at most one a minute and five an hour |
| `POST /api/auth/login` | anyone | log in; 5 wrong passwords per email and address lock it for 15 minutes |
| `POST /api/auth/logout` | anyone | end the session |
| `GET  /api/auth/me` | logged in | the current account |
| `GET  /api/tables/{id}/bookings` | anyone | when the table is taken; staff also see who booked it |
| `POST /api/tables/{id}/bookings` | verified email | book a table; staff may add `name` to book for a walk-in |
| `GET  /api/bookings/mine` | logged in | my bookings, latest first |

A booking request looks like this. It is priced when it is made and holds
the table for 15 minutes while the deposit (20%) is pending.

```json
{"partySize": 4, "start": "2026-12-20T18:00:00+07:00", "end": "2026-12-20T21:00:00+07:00"}
```

Also: schema migrations and sample data (`cmd/migrate`), and a load tool
(`cmd/rush`) that fires hundreds of identical bookings at the same instant.

## The interesting part: no double booking under concurrency

Two customers can press "book" for the same table at the same moment.
If the server checks "is it free?" and then saves as two separate steps,
both requests can pass the check before either saves, and the table is
booked twice.

[`internal/booking`](internal/booking/booking.go) keeps three versions side
by side so the bug and the fixes can be compared:

| Store | How it works | 100 bookings for one table at once |
|---|---|---|
| `NaiveStore` | check, then save, each under its own lock | more than 1 accepted (the bug) |
| `SafeStore` | check and save under one Go mutex | exactly 1 accepted, but only within one process |
| `PostgresStore` | no Go lock; an `EXCLUDE` constraint in the database | exactly 1 accepted, with any number of processes |

See it in the tests:

```bash
go test -v -run 'Naive|Safe' ./internal/booking
```

The server runs on `PostgresStore`, which leaves the rule to PostgreSQL:

```sql
CONSTRAINT bookings_no_overlap EXCLUDE USING gist (
    table_id WITH =,
    period   WITH &&
) WHERE (status IN ('pending_payment', 'confirmed', 'checked_in'))
```

Whichever insert commits first wins; every other one fails with error
`23P01`, which the API returns as `409 Conflict`.

The constraint alone had a flaw that only showed under load: hundreds of
simultaneous inserts each waited for the others' uncommitted rows, some
waited on each other in a circle, and Postgres killed them with
`40P01 deadlock detected`, a 500 for the customer. `Book` now locks the
table's row with `SELECT ... FOR NO KEY UPDATE` inside its transaction, so
bookings for the same table queue up while different tables still book in
parallel. `TestPostgresStoreRushOnlyConflicts` failed before the fix (199
deadlocks in one round, 185 s) and passes after (10 rounds of 200 in about
14 s). The full story is in [docs/database.md](docs/database.md).

Against the running server:

```bash
go run ./cmd/rush -n 300 -table 3
# 300 requests in 502ms
#   201 accepted : 1
#   409 conflict : 299
```

`rush` logs in as the seeded test customer first (`-email` and `-password`
to change it), because booking needs a verified account. If a table already
has a booking that evening, all 300 get `409`; pick another table with
`-table`. When the server runs directly on Windows rather than in Docker,
some of the 300 may show "no answer: connection actively refused": that is
Windows turning away connections while its accept queue is full, before
they reach the server.

## Accounts and security

- Passwords are hashed with **argon2id** (OWASP settings); the settings are
  stored with each hash so they can be raised later.
- Logging in sets an **HttpOnly, SameSite=Lax session cookie**. The
  database keeps only a SHA-256 hash of the session token, so a leaked
  database cannot be used to log in. Logging out revokes the session.
- A wrong email and a wrong password get the same answer and take the same
  time, so the login form does not reveal who has an account.
- A new account must enter a 6-digit code sent to its email before it can
  book, so nobody can hold tables with made-up addresses. A code lasts 10
  minutes, is used once and allows 5 wrong guesses; new codes are limited to
  one a minute and five an hour so the site cannot flood someone's inbox.
- Go 1.25's `http.CrossOriginProtection` refuses POSTs that a browser sends
  from another website.
- Roles: `customer`, `staff`, `admin`. Sign-up always creates a customer.

### Development accounts

`go run ./cmd/migrate seed` (and `docker compose up`) creates these, with
their emails already verified. The passwords are public, so never seed a
real shop's database.

| Email | Password | Role |
|---|---|---|
| admin@portal.test | admin-dev-pass | admin |
| staff@portal.test | staff-dev-pass | staff |
| customer@portal.test | customer-dev-pass | customer |

## Run it

What you need to install is listed in [requirements.txt](requirements.txt).

With Docker (starts PostgreSQL and Mailpit, applies migrations, loads
sample data, then starts the server):

```bash
docker compose up --build
```

Emails the app sends land in Mailpit's inbox at http://localhost:8025;
nothing reaches a real address.

Or run the Go code on your machine against the database from Docker:

```bash
docker compose up -d db mailpit
export DATABASE_URL="postgres://portal:portal@localhost:5432/portal?sslmode=disable"
export SMTP_ADDR=localhost:1025
go run ./cmd/migrate up
go run ./cmd/migrate seed
go run ./cmd/server
```

Then open http://localhost:8080.

| Variable | Meaning |
|---|---|
| `DATABASE_URL` | PostgreSQL connection string (required) |
| `PORT` | port to listen on, default 8080 |
| `COOKIE_SECURE` | `true` to send the session cookie over HTTPS only; leave unset on localhost |
| `SMTP_ADDR` | mail server `host:port`; unset prints each email to the server log instead |
| `SMTP_USERNAME`, `SMTP_PASSWORD` | mail server login, if it needs one (it is then sent only over TLS) |
| `SMTP_FROM` | sender, e.g. `The Initiative Portal <no-reply@example.com>` |

## Tests

```bash
go test ./...
```

Tests that need PostgreSQL are skipped unless `TEST_DATABASE_URL` is set.
Each such test creates its own database named `test_<random>` on that
server and drops it afterwards, so packages can run in parallel:

```bash
docker run -d --rm --name portal-test-db -e POSTGRES_PASSWORD=test -p 127.0.0.1:55432:5432 postgres:16-alpine
TEST_DATABASE_URL="postgres://postgres:test@localhost:55432/postgres?sslmode=disable" go test ./...
docker stop portal-test-db
```

The race detector (`go test -race ./...`) needs cgo, so on Windows it also
needs a C compiler such as MinGW; on Linux and macOS it works as is.

## Project layout

```
cmd/server/                HTTP server
cmd/migrate/               apply migrations and load sample data
cmd/rush/                  concurrent booking load tool
internal/httpapi/          routes, cookies, permissions, JSON
internal/auth/             accounts, password hashing, sessions, email codes, login limit
internal/mail/             sending email over SMTP
internal/booking/          booking rules, in-memory stores and PostgresStore
internal/database/         connection pool, goose migrations, seeding
internal/database/dbtest/  a fresh database for each test
db/migrations/             SQL schema, one numbered file per change
db/seed/                   sample data for development
web/                       static page (to be replaced by Go templates + htmx)
docs/                      database design and roadmap
```

## License

See [LICENSE](LICENSE).
