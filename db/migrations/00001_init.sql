-- The Initiative Portal: first schema (PostgreSQL 16+)
--
-- Never edit this file after it has been applied anywhere; add a new
-- numbered migration instead.
--
-- Conventions
--   * Money is stored as integer satang (1 baht = 100 satang), never as float.
--   * Every timestamp is timestamptz, stored in UTC, shown in Asia/Bangkok.
--   * A booking's time is one tstzrange column, so the database itself can
--     refuse two overlapping bookings on the same table (see bookings_no_overlap).

-- +goose Up
CREATE EXTENSION IF NOT EXISTS citext;      -- case-insensitive email
CREATE EXTENSION IF NOT EXISTS btree_gist;  -- lets "table_id WITH =" sit in a GiST exclusion constraint

-- ---------------------------------------------------------------------------
-- Enums
-- ---------------------------------------------------------------------------

CREATE TYPE user_role AS ENUM ('customer', 'staff', 'admin');

CREATE TYPE booking_status AS ENUM (
    'pending_payment', -- seat is held until hold_expires_at, waiting for the deposit
    'confirmed',       -- deposit paid
    'checked_in',      -- customer arrived and is playing
    'completed',       -- finished and fully paid
    'cancelled',       -- cancelled by customer or staff
    'no_show',         -- never arrived
    'expired'          -- hold ran out before the deposit was paid
);

CREATE TYPE payment_kind   AS ENUM ('deposit', 'balance', 'refund');
CREATE TYPE payment_method AS ENUM ('promptpay', 'card', 'cash');
CREATE TYPE payment_status AS ENUM ('pending', 'succeeded', 'failed', 'cancelled');

-- ---------------------------------------------------------------------------
-- Accounts
-- ---------------------------------------------------------------------------

CREATE TABLE users (
    id             bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    email          citext      NOT NULL UNIQUE,
    password_hash  text        NOT NULL,            -- argon2id or bcrypt, never the password
    display_name   text        NOT NULL,
    phone          text,
    role           user_role   NOT NULL DEFAULT 'customer',
    email_verified_at timestamptz,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    deleted_at     timestamptz                       -- soft delete keeps old bookings readable
);

-- Login sessions. Only a hash of the token is stored, so a leaked
-- database dump cannot be used to log in.
CREATE TABLE sessions (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id     bigint      NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash  bytea       NOT NULL UNIQUE,
    user_agent  text,
    ip          inet,
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL,
    revoked_at  timestamptz
);
CREATE INDEX sessions_user_idx ON sessions (user_id);

-- ---------------------------------------------------------------------------
-- The shop: tables, opening hours, closed days
-- ---------------------------------------------------------------------------

CREATE TABLE zones (
    id    smallint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name  text NOT NULL UNIQUE                      -- e.g. "ชั้น 1", "ห้อง VIP"
);

CREATE TABLE game_tables (
    id                    int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    code                  text     NOT NULL UNIQUE, -- label on the physical table, e.g. "A1"
    zone_id               smallint REFERENCES zones(id),
    min_seats             smallint NOT NULL DEFAULT 1,
    max_seats             smallint NOT NULL,
    price_per_person_hour int      NOT NULL,        -- satang
    is_active             boolean  NOT NULL DEFAULT true,
    CHECK (min_seats >= 1 AND max_seats >= min_seats),
    CHECK (price_per_person_hour >= 0)
);

-- One row per weekday (0 = Sunday ... 6 = Saturday).
CREATE TABLE opening_hours (
    weekday     smallint PRIMARY KEY CHECK (weekday BETWEEN 0 AND 6),
    opens_at    time NOT NULL,
    closes_at   time NOT NULL                       -- may be earlier than opens_at when open past midnight
);

-- Days the whole shop is closed (holidays, private events).
CREATE TABLE closures (
    id        int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    period    tstzrange NOT NULL,
    reason    text,
    created_by bigint REFERENCES users(id)
);

-- ---------------------------------------------------------------------------
-- Bookings
-- ---------------------------------------------------------------------------

CREATE TABLE bookings (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id          bigint         REFERENCES users(id),   -- NULL when staff book for a walk-in or phone customer
    guest_name       text,                                   -- name to call out at the counter when there is no account
    table_id         int            NOT NULL REFERENCES game_tables(id),
    party_size       smallint       NOT NULL CHECK (party_size >= 1),
    period           tstzrange      NOT NULL,       -- [start, end): ending at 18:00 does not clash with starting at 18:00
    status           booking_status NOT NULL DEFAULT 'pending_payment',
    hold_expires_at  timestamptz,                   -- unpaid holds are released after this
    total_amount     int            NOT NULL CHECK (total_amount >= 0),   -- satang, price frozen at booking time
    deposit_amount   int            NOT NULL CHECK (deposit_amount >= 0), -- satang
    note             text,
    cancelled_at     timestamptz,
    cancel_reason    text,
    created_at       timestamptz    NOT NULL DEFAULT now(),
    updated_at       timestamptz    NOT NULL DEFAULT now(),

    CHECK (NOT isempty(period) AND lower(period) IS NOT NULL AND upper(period) IS NOT NULL),
    CHECK (deposit_amount <= total_amount),
    CHECK (user_id IS NOT NULL OR guest_name IS NOT NULL),

    -- The rule that matters most: one table cannot hold two live bookings
    -- whose times overlap. This replaces SafeStore's mutex once data lives
    -- in Postgres, and it still holds with many app servers running.
    CONSTRAINT bookings_no_overlap EXCLUDE USING gist (
        table_id WITH =,
        period   WITH &&
    ) WHERE (status IN ('pending_payment', 'confirmed', 'checked_in'))
);
CREATE INDEX bookings_user_idx   ON bookings (user_id, created_at DESC);
CREATE INDEX bookings_period_idx ON bookings USING gist (period);
CREATE INDEX bookings_hold_idx   ON bookings (hold_expires_at) WHERE status = 'pending_payment';

-- ---------------------------------------------------------------------------
-- Payments
-- ---------------------------------------------------------------------------

-- One row per attempt to move money. A booking can have a deposit, a balance
-- payment at the counter, and a refund.
CREATE TABLE payments (
    id               bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    booking_id       bigint         NOT NULL REFERENCES bookings(id),
    kind             payment_kind   NOT NULL,
    method           payment_method NOT NULL,
    amount           int            NOT NULL CHECK (amount > 0), -- satang; a refund is a positive amount with kind = 'refund'
    status           payment_status NOT NULL DEFAULT 'pending',
    provider         text,                          -- e.g. 'omise', 'stripe'; NULL for cash
    provider_ref     text,                          -- charge id at the provider
    idempotency_key  uuid           NOT NULL UNIQUE,-- a double-clicked "pay" button creates one charge, not two
    recorded_by      bigint REFERENCES users(id),   -- staff who took cash or issued a refund
    created_at       timestamptz    NOT NULL DEFAULT now(),
    paid_at          timestamptz,
    UNIQUE (provider, provider_ref)
);
CREATE INDEX payments_booking_idx ON payments (booking_id);

-- Raw webhooks from the payment provider. The UNIQUE event id means a
-- webhook delivered twice is processed once.
CREATE TABLE payment_events (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    provider      text        NOT NULL,
    event_id      text        NOT NULL,
    payload       jsonb       NOT NULL,
    received_at   timestamptz NOT NULL DEFAULT now(),
    processed_at  timestamptz,
    UNIQUE (provider, event_id)
);

-- ---------------------------------------------------------------------------
-- Board game library (nice to have: reserve a game with the table)
-- ---------------------------------------------------------------------------

CREATE TABLE games (
    id            int GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    title         text     NOT NULL,
    min_players   smallint NOT NULL,
    max_players   smallint NOT NULL,
    play_minutes  smallint,
    copies        smallint NOT NULL DEFAULT 1 CHECK (copies >= 0),
    is_active     boolean  NOT NULL DEFAULT true,
    CHECK (max_players >= min_players)
);

CREATE TABLE booking_games (
    booking_id  bigint NOT NULL REFERENCES bookings(id) ON DELETE CASCADE,
    game_id     int    NOT NULL REFERENCES games(id),
    PRIMARY KEY (booking_id, game_id)
);

-- ---------------------------------------------------------------------------
-- Admin audit trail: who changed what
-- ---------------------------------------------------------------------------

CREATE TABLE audit_logs (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    actor_id     bigint REFERENCES users(id),       -- NULL when the system did it (e.g. expiring holds)
    action       text        NOT NULL,              -- e.g. 'booking.cancel', 'table.update', 'payment.refund'
    entity       text        NOT NULL,              -- e.g. 'booking'
    entity_id    bigint      NOT NULL,
    before       jsonb,
    after        jsonb,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX audit_logs_entity_idx ON audit_logs (entity, entity_id);

-- +goose Down
DROP TABLE IF EXISTS audit_logs, booking_games, games, payment_events, payments,
    bookings, closures, opening_hours, game_tables, zones, sessions, users;
DROP TYPE IF EXISTS payment_status, payment_method, payment_kind, booking_status, user_role;
DROP EXTENSION IF EXISTS btree_gist;
DROP EXTENSION IF EXISTS citext;
