# The Initiative Portal

A table-booking system for a board game cafe, written in Go.
Customers see which tables are free, book a time slot and pay a deposit;
staff manage tables, bookings and payments from an admin side.

I am building this project to learn Go in depth, so the whole stack is Go:
the HTTP server, the booking logic, and the web pages (rendered by Go
templates with htmx).

> **Status: early.** Bookings are kept in memory and the web page is a
> placeholder. The plan is in [docs/roadmap.md](docs/roadmap.md).

## What works today

- `GET  /api/tables/{id}/bookings` lists bookings for one table.
- `POST /api/tables/{id}/bookings` books a table for a time range and
  answers `409 Conflict` if that table is already taken for any part of it.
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

A mutex only protects one server process. The next step moves this rule
into PostgreSQL with an exclusion constraint, so it holds with any number
of servers. See [docs/database.md](docs/database.md).

## Run it

What you need to install is listed in [requirements.txt](requirements.txt).

With Docker:

```bash
docker compose up --build
```

Or with Go 1.25.7+:

```bash
go run ./cmd/server
```

Then open http://localhost:8080.

Run the tests:

```bash
go test ./...
```

The race detector (`go test -race ./...`) needs cgo, so on Windows it also
needs a C compiler such as MinGW; on Linux and macOS it works as is.

## Project layout

```
cmd/server/         HTTP server
cmd/rush/           concurrent booking load tool
internal/booking/   booking rules and stores
web/                static page (to be replaced by Go templates + htmx)
db/schema.sql       PostgreSQL schema (planned)
docs/               database design and roadmap
```

## License

See [LICENSE](LICENSE).
