-- The board game library: what each game is like, so customers can choose
-- before they come, and a play time range that the booking compares with
-- the hours booked.

-- +goose Up
ALTER TABLE games
    ADD COLUMN category     text     NOT NULL DEFAULT '',
    ADD COLUMN difficulty   smallint NOT NULL DEFAULT 1 CHECK (difficulty BETWEEN 1 AND 3),
    ADD COLUMN min_minutes  smallint,
    ADD COLUMN max_minutes  smallint,
    ADD COLUMN description  text     NOT NULL DEFAULT '',
    -- File name under web/static/games, or '' to draw a plain cover.
    ADD COLUMN image        text     NOT NULL DEFAULT '',
    -- Who owns the cover picture and where it came from, shown under it.
    ADD COLUMN image_credit text     NOT NULL DEFAULT '',
    ADD COLUMN updated_at   timestamptz NOT NULL DEFAULT now();

UPDATE games SET min_minutes = COALESCE(play_minutes, 30), max_minutes = COALESCE(play_minutes, 30);

ALTER TABLE games
    ALTER COLUMN min_minutes SET NOT NULL,
    ALTER COLUMN max_minutes SET NOT NULL,
    ADD CONSTRAINT games_minutes_check CHECK (min_minutes > 0 AND max_minutes >= min_minutes),
    DROP COLUMN play_minutes;

-- One row per game title, whatever the capital letters.
CREATE UNIQUE INDEX games_title_key ON games (lower(title));

-- Finding which games a set of bookings reserved, for the staff day view.
CREATE INDEX booking_games_game_idx ON booking_games (game_id);

-- +goose Down
DROP INDEX booking_games_game_idx;
DROP INDEX games_title_key;
ALTER TABLE games ADD COLUMN play_minutes smallint;
UPDATE games SET play_minutes = max_minutes;
ALTER TABLE games
    DROP CONSTRAINT games_minutes_check,
    DROP COLUMN category, DROP COLUMN difficulty, DROP COLUMN min_minutes, DROP COLUMN max_minutes,
    DROP COLUMN description, DROP COLUMN image, DROP COLUMN image_credit, DROP COLUMN updated_at;
