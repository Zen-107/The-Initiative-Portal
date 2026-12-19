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
    (0, '10:00', '22:00'),
    (1, '12:00', '22:00'),
    (2, '12:00', '22:00'),
    (3, '12:00', '22:00'),
    (4, '12:00', '22:00'),
    (5, '12:00', '22:00'),
    (6, '10:00', '22:00')
ON CONFLICT (weekday) DO NOTHING;

-- The game library. Cover pictures are in web/static/games; box covers
-- belong to their publishers and are used here for a learning demo, with
-- the owner named under each picture.
INSERT INTO games (title, category, difficulty, min_players, max_players, min_minutes, max_minutes, copies,
                   description, image, image_credit)
VALUES
    ('Catan', 'วางแผน แลกเปลี่ยน', 2, 3, 4, 60, 120, 2,
     'สร้างหมู่บ้านบนเกาะ เก็บไม้ อิฐ ข้าวสาลี แล้วต่อรองแลกของกับเพื่อนเพื่อขยายเมือง เกมนี้ชนะด้วยการเจรจา เหมาะกับกลุ่มที่ชอบคุยกันเยอะ',
     'catan.jpg', 'ภาพปกจาก Wikipedia ลิขสิทธิ์เป็นของ Catan GmbH'),
    ('Ticket to Ride', 'ครอบครัว', 1, 2, 5, 30, 60, 2,
     'สะสมการ์ดสีเพื่อวางรางรถไฟเชื่อมเมืองตามภารกิจลับของตัวเอง กติกาอธิบายจบในห้านาที เล่นได้ทั้งคนที่เพิ่งเริ่มและสายเกม',
     'ticket-to-ride.jpg', 'ภาพปกจาก Wikipedia ลิขสิทธิ์เป็นของ Days of Wonder'),
    ('Pandemic', 'ร่วมมือกัน', 2, 2, 4, 45, 60, 1,
     'ทุกคนอยู่ทีมเดียวกัน ช่วยกันหยุดโรคระบาดสี่ชนิดก่อนจะลามไปทั่วโลก ถ้าไม่ชอบเกมที่ต้องแข่งกัน เกมนี้คือคำตอบ',
     'pandemic.jpg', 'ภาพปกจาก Wikipedia ลิขสิทธิ์เป็นของ Z-Man Games'),
    ('Azul', 'วางแผน ภาพสวย', 1, 2, 4, 30, 45, 2,
     'เลือกกระเบื้องลวดลายสวยมาปูผนังพระราชวัง กติกาง่ายแต่ต้องคิดล่วงหน้าว่าจะเหลืออะไรให้คู่แข่ง เหมาะกับคู่รักและเพื่อนสองสามคน',
     'azul.jpg', 'ภาพปกจาก Wikipedia ลิขสิทธิ์เป็นของ Next Move Games'),
    ('Wingspan', 'สร้างระบบ ธรรมชาติ', 2, 1, 5, 40, 70, 1,
     'ดึงนกหลากชนิดเข้ามาอยู่ในเขตอนุรักษ์ของคุณ นกแต่ละตัวมีพลังพิเศษที่ต่อกันเป็นคอมโบ การ์ดสวยมาก เล่นคนเดียวก็ได้',
     'wingspan.jpg', 'ภาพปกจาก Wikipedia ลิขสิทธิ์เป็นของ Stonemaier Games'),
    ('Codenames', 'ปาร์ตี้ ทายคำ', 1, 4, 8, 15, 30, 3,
     'แบ่งเป็นสองทีม หัวหน้าทีมใบ้คำเดียวให้เพื่อนเดาการ์ดสายลับของทีมตัวเอง เล่นตาละสิบห้านาที เหมาะกับกลุ่มใหญ่ที่อยากหัวเราะ',
     'codenames.jpg', 'ภาพโดย JIP จาก Wikimedia Commons สัญญาอนุญาต CC BY-SA 3.0 เกมเป็นลิขสิทธิ์ของ Czech Games Edition'),
    ('Splendor', 'วางแผน สะสม', 1, 2, 4, 30, 40, 2,
     'เป็นพ่อค้าอัญมณีในยุคเรอเนสซองส์ เก็บเหรียญพลอยไปซื้อการ์ดเหมือง แล้วดึงขุนนางมาเป็นลูกค้า เกมสั้นที่เล่นซ้ำได้ไม่เบื่อ',
     'splendor.jpg', 'ภาพปกจาก Wikipedia ลิขสิทธิ์เป็นของ Space Cowboys'),
    ('Carcassonne', 'วางแผน ต่อแผ่น', 1, 2, 5, 30, 45, 2,
     'ผลัดกันหยิบแผ่นภาพมาต่อเป็นเมือง ถนน และทุ่งหญ้าแบบยุคกลาง แล้ววางคนไว้เก็บคะแนน แผนที่ไม่ซ้ำกันเลยสักตา',
     'carcassonne.jpg', 'ภาพปกจาก Wikipedia ลิขสิทธิ์เป็นของ Hans im Glück'),
    ('Dixit', 'ปาร์ตี้ จินตนาการ', 1, 3, 6, 30, 40, 1,
     'การ์ดเป็นภาพวาดแนวเหนือจริง ผู้เล่นเล่าเรื่องสั้นจากภาพแล้วให้คนอื่นทาย ต้องใบ้ไม่ง่ายไม่ยากเกินไป เล่นได้ทุกวัย',
     'dixit.jpg', 'ภาพปกจาก Wikipedia ลิขสิทธิ์เป็นของ Libellud'),
    ('7 Wonders', 'วางแผน สร้างอารยธรรม', 2, 3, 7, 30, 45, 1,
     'สร้างหนึ่งในเจ็ดสิ่งมหัศจรรย์ของโลกโบราณ ทุกคนเลือกการ์ดพร้อมกันแล้วส่งต่อให้คนข้าง ๆ คนเยอะก็ยังเล่นจบเร็ว',
     'seven-wonders.jpg', 'ภาพปกจาก Wikipedia ลิขสิทธิ์เป็นของ Repos Production')
ON CONFLICT ((lower(title))) DO UPDATE SET
    category = EXCLUDED.category, difficulty = EXCLUDED.difficulty,
    min_players = EXCLUDED.min_players, max_players = EXCLUDED.max_players,
    min_minutes = EXCLUDED.min_minutes, max_minutes = EXCLUDED.max_minutes,
    description = EXCLUDED.description, image = EXCLUDED.image, image_credit = EXCLUDED.image_credit;

-- Development accounts. The passwords are listed in README.md, so this file
-- must never be run against a real shop's database. Their emails count as
-- verified, so they can book without receiving a code.
INSERT INTO users (email, password_hash, display_name, role, email_verified_at) VALUES
    ('admin@portal.test',    '$argon2id$v=19$m=19456,t=2,p=1$0tMa/I3YTed3l/BCNfeDtg$tLLwvWdW3nXMj6ZqhhHVwlhTVuy62NGim4vVa7PhIXM', 'แอดมินทดสอบ', 'admin', now()),
    ('staff@portal.test',    '$argon2id$v=19$m=19456,t=2,p=1$UfIs6/iOrhirstpGdhCtYA$LZNlSxaXfVhyuqUQezq4eUIaUqI/eqT+I2QutcQFZRY', 'พนักงานทดสอบ', 'staff', now()),
    ('customer@portal.test', '$argon2id$v=19$m=19456,t=2,p=1$lvjztaMNSS6gssPIv57V+A$+TE42nvfy8/SiBoVNN7Ls50uXek/scI2EBAoYhyaLLU', 'ลูกค้าทดสอบ', 'customer', now())
ON CONFLICT (email) DO UPDATE
    SET email_verified_at = COALESCE(users.email_verified_at, now()); -- databases seeded before verification existed
