-- One-time codes sent by email: 6 digits, valid for 10 minutes, used once.
-- Today they verify a new account's email; later the same table verifies a
-- student's university (.ac.th) address for the student price.

-- +goose Up
CREATE TYPE email_code_purpose AS ENUM ('verify_email', 'verify_student');

CREATE TABLE email_codes (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    user_id     bigint             NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    purpose     email_code_purpose NOT NULL,
    email       citext             NOT NULL,   -- where it was sent; a student email differs from the login email
    code_hash   bytea              NOT NULL,   -- SHA-256 of the code, never the code itself
    attempts    smallint           NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    created_at  timestamptz        NOT NULL DEFAULT now(),
    expires_at  timestamptz        NOT NULL,
    used_at     timestamptz
);
-- "the newest code for this user and purpose" and "how many were sent in
-- the last hour" both read this index.
CREATE INDEX email_codes_user_idx ON email_codes (user_id, purpose, created_at DESC);

-- +goose Down
DROP TABLE email_codes;
DROP TYPE email_code_purpose;
