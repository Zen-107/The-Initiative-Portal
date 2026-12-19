-- Sample data for local development and demos. Safe to run more than once.
-- Never run it against a real shop's database: it adds accounts whose
-- passwords are public.
-- Prices are in satang: 6000 = 60 baht per person per hour.

INSERT INTO zones (name) VALUES
    ('ชั้น 1'),
    ('ชั้น 2'),
    ('ห้อง VIP')
ON CONFLICT (name) DO NOTHING;

INSERT INTO game_tables (code, zone_id, min_seats, max_seats, price_per_person_hour)
SELECT t.code, z.id, t.min_seats, t.max_seats, t.price
FROM (VALUES
    ('A1', 'ชั้น 1', 2, 4, 6000),
    ('A2', 'ชั้น 1', 2, 4, 6000),
    ('A3', 'ชั้น 1', 2, 6, 6000),
    ('B1', 'ชั้น 2', 4, 8, 6000),
    ('B2', 'ชั้น 2', 4, 8, 6000),
    ('V1', 'ห้อง VIP', 6, 12, 9000)
) AS t(code, zone, min_seats, max_seats, price)
JOIN zones z ON z.name = t.zone
ON CONFLICT (code) DO NOTHING;

-- Student price: 50 baht instead of 60, 75 instead of 90 in the VIP room.
UPDATE game_tables SET student_price_per_person_hour = price_per_person_hour * 5 / 6
WHERE student_price_per_person_hour IS NULL;

-- Open 12:00 to 24:00 on weekdays, 10:00 to 24:00 at the weekend.
-- '24:00' is a valid Postgres time and means end of day.
INSERT INTO opening_hours (weekday, opens_at, closes_at) VALUES
    (0, '10:00', '24:00'),
    (1, '12:00', '24:00'),
    (2, '12:00', '24:00'),
    (3, '12:00', '24:00'),
    (4, '12:00', '24:00'),
    (5, '12:00', '24:00'),
    (6, '10:00', '24:00')
ON CONFLICT (weekday) DO NOTHING;

INSERT INTO games (title, min_players, max_players, play_minutes, copies)
SELECT * FROM (VALUES
    ('Catan', 3, 4, 90, 2),
    ('Ticket to Ride', 2, 5, 60, 2),
    ('Codenames', 4, 8, 20, 3),
    ('Azul', 2, 4, 40, 2),
    ('Splendor', 2, 4, 30, 2)
) AS g(title, min_players, max_players, play_minutes, copies)
WHERE NOT EXISTS (SELECT 1 FROM games WHERE games.title = g.title);

-- Development accounts. The passwords are listed in README.md, so this file
-- must never be run against a real shop's database. Their emails count as
-- verified, so they can book without receiving a code.
INSERT INTO users (email, password_hash, display_name, role, email_verified_at) VALUES
    ('admin@portal.test',    '$argon2id$v=19$m=19456,t=2,p=1$0tMa/I3YTed3l/BCNfeDtg$tLLwvWdW3nXMj6ZqhhHVwlhTVuy62NGim4vVa7PhIXM', 'แอดมินทดสอบ', 'admin', now()),
    ('staff@portal.test',    '$argon2id$v=19$m=19456,t=2,p=1$UfIs6/iOrhirstpGdhCtYA$LZNlSxaXfVhyuqUQezq4eUIaUqI/eqT+I2QutcQFZRY', 'พนักงานทดสอบ', 'staff', now()),
    ('customer@portal.test', '$argon2id$v=19$m=19456,t=2,p=1$lvjztaMNSS6gssPIv57V+A$+TE42nvfy8/SiBoVNN7Ls50uXek/scI2EBAoYhyaLLU', 'ลูกค้าทดสอบ', 'customer', now())
ON CONFLICT (email) DO UPDATE
    SET email_verified_at = COALESCE(users.email_verified_at, now()); -- databases seeded before verification existed
