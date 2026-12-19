-- Student prices. A customer proves they are a student by entering a code
-- sent to a university address ending in .ac.th; the status lasts a year.
-- Prices are per person: a booking says how many of its party are students.

-- +goose Up
ALTER TABLE users
    ADD COLUMN student_email          citext,
    ADD COLUMN student_verified_until timestamptz;

-- One university address can make only one account a student.
CREATE UNIQUE INDEX users_student_email_key ON users (student_email) WHERE student_email IS NOT NULL;

-- NULL means the table has no student price, so students pay the normal one.
ALTER TABLE game_tables
    ADD COLUMN student_price_per_person_hour int
        CHECK (student_price_per_person_hour >= 0 AND student_price_per_person_hour <= price_per_person_hour);

ALTER TABLE bookings
    ADD COLUMN student_count smallint NOT NULL DEFAULT 0;
ALTER TABLE bookings
    ADD CONSTRAINT bookings_student_count_check CHECK (student_count >= 0 AND student_count <= party_size);

-- +goose Down
ALTER TABLE bookings DROP COLUMN student_count;
ALTER TABLE game_tables DROP COLUMN student_price_per_person_hour;
DROP INDEX users_student_email_key;
ALTER TABLE users DROP COLUMN student_verified_until, DROP COLUMN student_email;
