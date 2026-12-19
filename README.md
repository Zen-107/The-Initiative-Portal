# The Initiative Portal

A table-booking system for a night-time board game cafe, written in Go.
Customers browse the shop's games, see which tables are free, book a time
slot with up to three games ready on the table, and pay at the shop when
they leave. Staff run the day from the back office: seat people, take
walk-ins at free tables, take cash, add time for a table that wants to keep
playing, look after the game shelf and confirm student cards at the counter.

I built this project to learn Go in depth, so the whole stack is Go: the
HTTP server, the booking logic, and the web pages (Go `html/template` with
htmx, no JavaScript framework). The site is in Thai.

> **Status: a learning demo.** Everything below runs locally against
> PostgreSQL. Payments go through a simulated provider (no real money) and
> the site is not deployed. Design notes are in [docs/](docs/).

## What it does

**Customers**
- Browse the game library: cover, genre, difficulty, players and play time,
  filtered by number of players, difficulty and genre without a page reload.
- Search free tables for a date, start time, length and party size. Each
  table shows its total price and how it was calculated.
- Pick up to 3 games for the booking. The page adds up the games' play time
  and compares it with the hours booked (enough, tight, or not enough).
  The server checks the same thing, and that a box of each game is free for
  that time (a game with 2 boxes can be on 2 tables at once).
- The booking rules are shown again right before the "book" buttons.
- A booking is confirmed at once and paid at the shop: people book from
  class or home and just walk in at their time. One account can hold at
  most 3 upcoming bookings, and cancel any of them before the start.
- Online deposits are built but switched off (`booking.DepositPercent` is
  0). Setting it to, say, 20 brings back the 15-minute hold, the PromptPay
  deposit (simulated by a demo provider with signed webhooks) and refunds
  for early cancellation; their tests run with the deposit turned on.
- Student price after verifying a university (`.ac.th`) email, or after
  staff check a student card at the counter.

**Staff** work in a separate back office with a side menu; they do not book
tables for themselves, and the shop's public pages show them a "preview"
bar instead.
- Today board: one card per table showing who is seated or coming next,
  party size, games and money owed, coloured by state (seated, overdue,
  waiting). It refreshes itself every minute (not while staff are filling
  in a form) and lists the games to put out in the next three hours.
- Walk-ins: a table that is free now shows how long it stays free (until
  its next booking or closing time) and a short form for name, party size,
  students, length and a game. The booking starts that minute, already
  seated.
- One button when a party leaves takes the cash still owed and finishes the
  booking.
- Day list for any date, with buttons to seat, take cash, mark no-show,
  finish and cancel.
- Add time to a confirmed or seated booking in 30-minute steps; the table
  must be free and the shop open, and the extra time is added to the bill.
  Seated parties past their end time are flagged.
- Add, edit and take games off the shelf.
- Search customers, see student status and expiry, confirm a student card
  (valid for a year) or clear it.
- Refunds to finish, and an audit log of who changed what.

**Admins** (the shop owner) use the same back office and also manage
tables and prices, opening hours, closures, accounts and roles, see a daily
revenue report, and can preview the storefront as customers see it.

The monthly membership (450 baht for 30 days) is shown on the home page as
information only; members sign up at the counter.

## Web pages and API

The web pages and a JSON API share the same rules. Main API routes:

| Method and path | Who | What it does |
|---|---|---|
| `POST /api/auth/register`, `/login`, `/logout` | anyone | accounts and sessions |
| `POST /api/auth/verify-email` | logged in | enter the 6-digit email code; needed before booking |
| `POST /api/auth/password/forgot`, `/reset` | anyone | reset a password by email code |
| `GET  /api/games`, `/api/games/{id}` | anyone | the game library |
| `GET  /api/availability` | anyone | free tables and prices for a time and party size |
| `POST /api/tables/{id}/bookings` | verified email | book a table, optionally with `gameIds` |
| `GET  /api/bookings/mine`, `/api/bookings/{id}` | logged in | my bookings |
| `POST /api/bookings/{id}/cancel` | logged in | cancel |
| `POST /api/bookings/{id}/pay` | logged in | pay the deposit (only when a deposit is switched on) |
| `POST /api/webhooks/{provider}` | provider | signed payment notification |
| `POST /api/staff/tables/{id}/walk-in` | staff | seat a walk-in now (`{"name":"...","partySize":2,"minutes":120}`) |
| `POST /api/staff/bookings/{id}/extend` | staff | add time (`{"minutes": 60}`) |
| `POST /api/staff/games`, `PUT /api/staff/games/{id}` | staff | add or change a game |
| `POST`/`DELETE /api/staff/customers/{id}/student` | staff | confirm or clear a student card |
| `GET  /api/admin/...` | staff or admin | day view, refunds, audit log, tables, hours, report |

A booking request looks like this. It is priced when it is made and is
confirmed at once (with a deposit switched on, it would hold the table for
15 minutes while the deposit is pending).

```json
{"partySize": 4, "start": "2026-12-20T18:00:00+07:00", "end": "2026-12-20T21:00:00+07:00", "gameIds": [5, 8]}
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
- **Brute-force limits**, counted per attempt: 5 wrong passwords per email
  and address, 10 per email from any address, 30 per address across all
  emails (15 minutes each); sign-ups and password resets are limited per
  address too. Over the limit the answer is 429 with `Retry-After`.
- Sign-up, login and reset forms have a hidden **honeypot** field that
  people never see; a bot that fills it is refused.
- **Security headers** on every response: a Content-Security-Policy with
  no inline scripts, `X-Frame-Options: DENY`, `nosniff` and a strict
  referrer policy. Request bodies are capped at 1 MB.
- A new account must enter a 6-digit code sent to its email before it can
  book. A code lasts 10 minutes, is used once and allows 5 wrong guesses.
- Go 1.25's `http.CrossOriginProtection` refuses POSTs that a browser sends
  from another website. Every SQL query uses parameters; templates escape
  output.
- Roles: `customer`, `staff`, `admin`. Sign-up always creates a customer.
  Every change by staff or admins is written to an audit log in the same
  transaction.

The full review, with what is still open, is in
[docs/security-review.md](docs/security-review.md) (Thai).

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
internal/httpapi/          routes, pages, cookies, permissions, rate limits, security headers
internal/auth/             accounts, password hashing, sessions, email codes, student status
internal/booking/          booking rules, prices, games, extending time, shop settings, reports
internal/payment/          cash at the counter, refunds, and the switched-off deposit with its demo provider and webhooks
internal/audit/            the audit log
internal/mail/             sending email over SMTP
internal/database/         connection pool, goose migrations, seeding
internal/database/dbtest/  a fresh database for each test
db/migrations/             SQL schema, one numbered file per change
db/seed/                   sample data for development (tables, hours, 10 games, test accounts)
web/templates/             Go templates, one per page, plus layout.html
web/static/                CSS, site.js, the hero picture and game covers
docs/                      database design, roadmap and security review
```

Game cover pictures come from Wikipedia and Wikimedia Commons. They are
copyrighted by each game's publisher (Codenames: photo by JIP, CC BY-SA
3.0) and are used here only for this non-commercial learning demo; each
game's page shows its credit.

## License

See [LICENSE](LICENSE).
