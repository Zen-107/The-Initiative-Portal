-- Forgotten passwords are reset with the same emailed 6-digit codes.

-- +goose Up
ALTER TYPE email_code_purpose ADD VALUE IF NOT EXISTS 'reset_password';

-- +goose Down
-- Postgres cannot remove a value from an enum. Leaving it is harmless:
-- nothing uses it once the code that does is rolled back.
SELECT 1;
