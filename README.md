# The Initiative Portal

A table-booking system for a board game cafe, written in Go.
Customers see which tables are free, book a time slot and pay a deposit;
staff manage tables, bookings and payments from an admin side.

I am building this project to learn Go in depth, so the whole stack is Go:
the HTTP server, the booking logic, and the web pages (rendered by Go
templates with htmx).

> **Status: early.** Bookings are stored in PostgreSQL; accounts, payments
> and the real web pages are next. The plan is in [docs/roadmap.md](docs/roadmap.md).

## What works today

- `GET  /api/tables/{id}/bookings` lists bookings for one table.
- `POST /api/tables/{id}/bookings` books a table for a time range and
  answers `409 Conflict` if that table is already taken for any part of it.
  It prices the booking and holds the table for 15 minutes while the deposit
  (20%) is pending.

  ```json
  {"name": "Ploy", "partySize": 4, "start": "2026-12-20T18:00:00+07:00", "end": "2026-12-20T21:00:00+07:00"}
  ```
- Schema migrations and sample data (`cmd/migrate`).
- A load tool, `cmd/rush`, that fires many identical booking requests at
  the same instant to prove no table is ever double-booked.

## The interesting part: no double booking under concurrency

Two customers can press "book" for the same table at the same moment.
If the server checks "is it free?" and then saves as two separate steps,
both requests can pass the check before either saves, and the table is
booked twice.

[`internal/booking`](internal/booking/booking.go) keeps both versions side
by side so the bug can be seen and compared:

| Store | How it works | Result with 300 requests at once over HTTP |
|---|---|---|
| `NaiveStore` | check, then save, each under its own lock | 4 to 7 accepted in my runs (bug) |
| `SafeStore` | check and save under one lock | exactly 1 accepted |
| `PostgresStore` | no Go lock; an `EXCLUDE` constraint in the database | exactly 1 accepted |

Try it yourself:

```bash
# terminal 1: start the server with the buggy store
BOOKING_STORE=naive go run ./cmd/server

# terminal 2: 300 people book table 1 for the same evening
go run ./cmd/rush -n 300
```

Run the server again without `BOOKING_STORE=naive` and only one request
gets `201 Created`; the other 299 get `409 Conflict`.

The unit tests in `internal/booking` show the same thing without HTTP, so
they do not depend on how fast the network is.

A mutex only protects one server process, so the store the shop really
runs on, `PostgresStore`, leaves the rule to PostgreSQL:

```sql
CONSTRAINT bookings_no_overlap EXCLUDE USING gist (
    table_id WITH =,
    period   WITH &&
) WHERE (status IN ('pending_payment', 'confirmed', 'checked_in'))
```

Whichever insert commits first wins; every other one fails with error
`23P01`, which the API returns as `409 Conflict`. This holds with any
number of server processes. With `docker compose up` running, the same
`go run ./cmd/rush -n 300` gives 1 accepted and 299 conflicts.
More on the design in [docs/database.md](docs/database.md).

## Run it

What you need to install is listed in [requirements.txt](requirements.txt).

With Docker (starts PostgreSQL, applies migrations, loads sample tables,
then starts the server):

```bash
docker compose up --build
```

Or run the Go code on your machine against the database from Docker:

```bash
docker compose up -d db
export DATABASE_URL="postgres://portal:portal@localhost:5432/portal?sslmode=disable"
go run ./cmd/migrate up
go run ./cmd/migrate seed
go run ./cmd/server
```

Without `DATABASE_URL` the server still starts, but keeps bookings in memory.

Then open http://localhost:8080.

Run the tests:

```bash
go test ./...
```

The PostgreSQL tests are skipped unless `TEST_DATABASE_URL` is set. They
**wipe that database**, so give them a throwaway one:

```bash
docker run -d --rm --name portal-test-db -e POSTGRES_PASSWORD=test -p 127.0.0.1:55432:5432 postgres:16-alpine
TEST_DATABASE_URL="postgres://postgres:test@localhost:55432/postgres?sslmode=disable" go test ./...
docker stop portal-test-db
```

The race detector (`go test -race ./...`) needs cgo, so on Windows it also
needs a C compiler such as MinGW; on Linux and macOS it works as is.

## Project layout

```
cmd/server/         HTTP server
cmd/migrate/        apply migrations and load sample data
cmd/rush/           concurrent booking load tool
internal/booking/   booking rules, in-memory stores and PostgresStore
internal/database/  connection pool, goose migrations, seeding
db/migrations/      SQL schema, one numbered file per change
db/seed/            sample data for development
web/                static page (to be replaced by Go templates + htmx)
docs/               database design and roadmap
```

## License

See [LICENSE](LICENSE).
