# ผัง Database ของ The Initiative Portal

ไฟล์ SQL ตัวจริงอยู่ในโฟลเดอร์ [db/migrations](../db/migrations) ไฟล์แรกคือ [00001_init.sql](../db/migrations/00001_init.sql) ส่วนหน้านี้อธิบายภาพรวมและเหตุผลของการออกแบบ
ถ้าจะแก้โครงสร้างตาราง ให้เพิ่มไฟล์ migration ใหม่ต่อเลข ห้ามแก้ไฟล์เก่าที่รันไปแล้ว
(GitHub และ VS Code ที่ลงส่วนเสริม Mermaid จะวาดแผนผังข้างล่างให้เป็นรูปเอง)

## แผนผังความสัมพันธ์ (ER diagram)

```mermaid
erDiagram
    users ||--o{ sessions : "ล็อกอินได้หลายเครื่อง"
    users ||--o{ bookings : "จอง"
    users ||--o{ audit_logs : "แอดมินแก้ไข"
    zones ||--o{ game_tables : "มีโต๊ะ"
    game_tables ||--o{ bookings : "ถูกจอง"
    bookings ||--o{ payments : "จ่ายมัดจำ จ่ายส่วนที่เหลือ คืนเงิน"
    bookings ||--o{ booking_games : "จองเกมไว้"
    games ||--o{ booking_games : ""

    users {
        bigint id PK
        citext email UK
        text password_hash
        text display_name
        text phone
        user_role role "customer staff admin"
        timestamptz deleted_at
    }
    sessions {
        bigint id PK
        bigint user_id FK
        bytea token_hash UK
        timestamptz expires_at
        timestamptz revoked_at
    }
    zones {
        smallint id PK
        text name UK
    }
    game_tables {
        int id PK
        text code UK "เช่น A1"
        smallint zone_id FK
        smallint min_seats
        smallint max_seats
        int price_per_person_hour "สตางค์"
        boolean is_active
    }
    opening_hours {
        smallint weekday PK "0 อาทิตย์ ถึง 6 เสาร์"
        time opens_at
        time closes_at
    }
    closures {
        int id PK
        tstzrange period
        text reason
    }
    bookings {
        bigint id PK
        bigint user_id FK "ว่างได้"
        text guest_name "ชื่อลูกค้าที่ไม่มีบัญชี"
        int table_id FK
        smallint party_size
        tstzrange period "ช่วงเวลาที่จอง"
        booking_status status
        timestamptz hold_expires_at
        int total_amount "สตางค์"
        int deposit_amount "สตางค์"
    }
    payments {
        bigint id PK
        bigint booking_id FK
        payment_kind kind "deposit balance refund"
        payment_method method "promptpay card cash"
        int amount "สตางค์"
        payment_status status
        text provider_ref
        uuid idempotency_key UK
    }
    payment_events {
        bigint id PK
        text provider
        text event_id
        jsonb payload
        timestamptz processed_at
    }
    games {
        int id PK
        text title
        smallint min_players
        smallint max_players
        smallint copies
    }
    booking_games {
        bigint booking_id PK
        int game_id PK
    }
    audit_logs {
        bigint id PK
        bigint actor_id FK
        text action
        text entity
        bigint entity_id
        jsonb before
        jsonb after
    }
```

## แต่ละกลุ่มตารางทำหน้าที่อะไร

**บัญชีผู้ใช้ (`users`, `sessions`)**
ลูกค้า พนักงาน และแอดมินอยู่ในตาราง `users` ตารางเดียว แยกกันด้วยคอลัมน์ `role` เพราะทั้งสามกลุ่มล็อกอินแบบเดียวกัน ต่างกันแค่สิทธิ์ ส่วน `sessions` เก็บการล็อกอินแต่ละเครื่อง โดยเก็บแค่ค่า hash ของ token ถ้าฐานข้อมูลหลุดออกไป คนที่ได้ไปก็เอาไปล็อกอินแทนไม่ได้

**ร้านและโต๊ะ (`zones`, `game_tables`, `opening_hours`, `closures`)**
เก็บว่าร้านมีโต๊ะอะไรบ้าง นั่งได้กี่คน ราคาต่อคนต่อชั่วโมงเท่าไร เปิดปิดกี่โมงในแต่ละวัน และวันไหนปิดร้านทั้งวัน ตารางชื่อ `game_tables` แทนที่จะเป็น `tables` เพราะคำว่า table เป็นคำสงวนใน SQL ถ้าใช้ตรงๆ จะต้องใส่เครื่องหมายคำพูดครอบทุกครั้ง

**การจอง (`bookings`)**
หัวใจของระบบ ช่วงเวลาที่จองเก็บเป็นคอลัมน์เดียวชนิด `tstzrange` แทนที่จะแยกเป็น `start_at` กับ `end_at` เหตุผลอยู่ในหัวข้อถัดไป

การจองมีได้สองแบบ แบบแรกลูกค้าจองเองผ่านบัญชีของตัวเอง จะมี `user_id` แบบที่สองพนักงานจองให้ลูกค้าที่โทรมาหรือเดินเข้าร้านโดยไม่มีบัญชี จะมีแค่ `guest_name` ตารางบังคับไว้ว่าต้องมีอย่างใดอย่างหนึ่งเสมอ ตอนนี้ยังไม่มีระบบล็อกอิน ทุกการจองจึงเป็นแบบที่สองไปก่อน

**การเงิน (`payments`, `payment_events`)**
ทุกครั้งที่มีเงินเข้าหรือออกจะเป็นหนึ่งแถวใน `payments` การจองหนึ่งครั้งอาจมีหลายแถว เช่น มัดจำผ่านพร้อมเพย์ จ่ายส่วนที่เหลือเป็นเงินสดที่เคาน์เตอร์ และคืนเงินเมื่อยกเลิก ส่วน `payment_events` เก็บข้อความที่ผู้ให้บริการชำระเงินส่งกลับมา (webhook) แบบดิบๆ ไว้ตรวจสอบย้อนหลัง

**คลังเกม (`games`, `booking_games`)**
ทำทีหลังได้ ให้ลูกค้าเลือกจองเกมที่อยากเล่นไว้พร้อมกับโต๊ะ

**บันทึกการแก้ไขของแอดมิน (`audit_logs`)**
ทุกครั้งที่แอดมินหรือพนักงานยกเลิกการจอง แก้ราคาโต๊ะ หรือคืนเงิน จะบันทึกว่าใครทำ ทำเมื่อไร และค่าก่อนกับหลังแก้เป็นอะไร

## จุดที่ควรเล่าตอนสัมภาษณ์

### 1. ฐานข้อมูลเป็นคนกันจองซ้อนเอง ไม่ใช่โค้ด Go

ตอนนี้ในโค้ดมี `SafeStore` ที่ใช้ mutex กันไม่ให้สองคนจองโต๊ะเดียวกันเวลาเดียวกัน ซึ่งใช้ได้ก็ต่อเมื่อมีเซิร์ฟเวอร์ตัวเดียว ถ้าวันหนึ่งรันสองเครื่อง mutex ของแต่ละเครื่องจะไม่รู้จักกัน และจองซ้อนได้อีก

ใน schema นี้จึงย้ายกฎนี้ไปไว้ในฐานข้อมูลด้วย exclusion constraint

```sql
CONSTRAINT bookings_no_overlap EXCLUDE USING gist (
    table_id WITH =,
    period   WITH &&
) WHERE (status IN ('pending_payment', 'confirmed', 'checked_in'))
```

อ่านได้ว่า ห้ามมีสองแถวที่โต๊ะเดียวกัน และช่วงเวลาทับกัน โดยนับเฉพาะการจองที่ยังมีผลอยู่ การจองที่ยกเลิกหรือหมดเวลาแล้วไม่นับ ต่อให้มีคำขอจองเข้ามาพร้อมกันเป็นร้อยจากกี่เซิร์ฟเวอร์ก็ตาม Postgres จะยอมให้ผ่านแค่รายการเดียว ที่เหลือได้ error รหัส `23P01` ซึ่งฝั่ง Go แปลงเป็น HTTP 409 Conflict เหมือนที่ทำอยู่ตอนนี้ และยังใช้ `cmd/rush` ยิงทดสอบแบบเดิมได้ทันที

ช่วงเวลาเขียนแบบ `[เริ่ม, จบ)` คือนับจุดเริ่มแต่ไม่นับจุดจบ การจองที่จบ 18:00 จึงไม่ชนกับการจองที่เริ่ม 18:00 ตรงกับฟังก์ชัน `Overlaps` ที่เขียนไว้แล้ว

### 2. ถือที่นั่งไว้ระหว่างรอจ่ายเงิน

เมื่อลูกค้ากดจอง สถานะจะเป็น `pending_payment` และกำหนด `hold_expires_at` ไว้ เช่น 15 นาทีข้างหน้า ระหว่างนั้นโต๊ะถูกกันไว้ให้ ถ้าไม่จ่ายมัดจำภายในเวลา งานเบื้องหลังจะเปลี่ยนสถานะเป็น `expired` แล้วโต๊ะก็ว่างให้คนอื่นจองต่อ

ลำดับสถานะทั้งหมด

| จากสถานะ | ไปสถานะ | เกิดเมื่อ |
|---|---|---|
| pending_payment | confirmed | มัดจำจ่ายสำเร็จ |
| pending_payment | expired | เลยเวลาถือที่นั่งแล้วยังไม่จ่าย |
| pending_payment หรือ confirmed | cancelled | ลูกค้าหรือพนักงานยกเลิก |
| confirmed | checked_in | ลูกค้ามาถึงร้าน พนักงานกดรับ |
| confirmed | no_show | เลยเวลาเริ่มไปนานแล้วลูกค้าไม่มา |
| checked_in | completed | เล่นเสร็จและจ่ายครบ |

### 3. เงินเก็บเป็นสตางค์แบบจำนวนเต็ม

300.50 บาท เก็บเป็น `30050` ไม่ใช้ทศนิยมแบบ float เพราะ float บวกลบกันแล้วเพี้ยนได้ ราคารวมถูกคำนวณและบันทึกลงการจองตอนที่จอง ถ้าแอดมินขึ้นราคาโต๊ะทีหลัง การจองเก่าก็ยังเป็นราคาเดิม

### 4. กดจ่ายสองครั้งก็ตัดเงินครั้งเดียว

`payments.idempotency_key` เป็น UNIQUE หน้าเว็บสร้างค่านี้ครั้งเดียวตอนเปิดหน้าจ่ายเงิน ถ้าลูกค้ากดปุ่มจ่ายซ้ำหรือเน็ตหลุดแล้วส่งใหม่ ฐานข้อมูลจะไม่ยอมให้มีแถวที่สอง ในทำนองเดียวกัน `payment_events` มี `UNIQUE (provider, event_id)` ถ้าผู้ให้บริการส่ง webhook เดิมมาซ้ำ ระบบจะประมวลผลแค่ครั้งเดียว

## สิ่งที่ยังไม่ได้ใส่และตั้งใจไว้

- ไม่ได้บังคับในฐานข้อมูลว่าการจองต้องอยู่ในเวลาเปิดร้าน เพราะเวลาเปิดปิดอาจข้ามเที่ยงคืนและมีวันปิดพิเศษ เช็กในโค้ด Go ง่ายกว่าและเขียนเทสต์ได้ชัดกว่า
- ไม่ได้บังคับว่า `party_size` ต้องไม่เกิน `max_seats` ของโต๊ะ เพราะต้องดูข้ามตาราง ให้โค้ด Go เช็กตอนรับคำขอจอง
- ยังไม่มีระบบสมาชิกหรือแต้มสะสม ถ้าอยากเพิ่มทีหลังค่อยเพิ่มตาราง `loyalty_points`
