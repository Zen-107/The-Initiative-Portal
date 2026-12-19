package httpapi

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The stores and the JSON API speak English, so API clients get stable
// messages. The web pages show Thai: thaiMessage translates each known
// message, and anything unknown falls back to a general sentence.

var thaiMessages = map[string]string{
	"bookings start and end on the hour or half hour":                                       "เวลาเริ่มและเลิกต้องลงที่ต้นชั่วโมงหรือครึ่งชั่วโมง เช่น 18:00 หรือ 18:30",
	"booking must end after it starts":                                                      "เวลาเลิกต้องอยู่หลังเวลาเริ่ม",
	"that time has already started":                                                         "เวลานี้เลยมาแล้ว เลือกเวลาที่ยังไม่ถึง",
	"party size does not fit this table":                                                    "จำนวนคนไม่พอดีกับโต๊ะนี้ ลองเลือกโต๊ะที่รับจำนวนคนนี้ได้",
	"table already booked for that time":                                                    "มีคนจองโต๊ะนี้ในช่วงเวลานี้ไปแล้ว ลองเลือกโต๊ะอื่นหรือเวลาอื่น",
	"table not found":                                                                       "ไม่พบโต๊ะนี้ หรือโต๊ะนี้ปิดใช้งานอยู่",
	"booking not found":                                                                     "ไม่พบการจองนี้",
	"payment not found":                                                                     "ไม่พบรายการเงินนี้",
	"user not found":                                                                        "ไม่พบผู้ใช้นี้",
	"the number of students must be between 0 and the party size":                           "จำนวนนักศึกษาต้องไม่เกินจำนวนคนทั้งหมด",
	"an account with this email already exists":                                             "อีเมลนี้มีบัญชีอยู่แล้ว ลองเข้าสู่ระบบ หรือกดลืมรหัสผ่าน",
	"too many attempts, please try again later":                                             "ลองหลายครั้งเกินไปจากเครื่องนี้ รอสักครู่แล้วลองใหม่",
	"the form could not be accepted, please try again":                                      "ส่งฟอร์มไม่สำเร็จ ลองใหม่อีกครั้ง",
	"email or password is incorrect":                                                        "อีเมลหรือรหัสผ่านไม่ถูกต้อง",
	"email is not a valid address":                                                          "รูปแบบอีเมลไม่ถูกต้อง ตัวอย่างที่ถูกคือ name@example.com",
	"password must be at least 8 characters":                                                "รหัสผ่านต้องยาวอย่างน้อย 8 ตัวอักษร",
	"password must be at most 256 bytes":                                                    "รหัสผ่านยาวเกินไป",
	"display name must be 1 to 100 characters":                                              "ใส่ชื่อที่จะให้ร้านเรียก ยาวไม่เกิน 100 ตัวอักษร",
	"phone is too long":                                                                     "เบอร์โทรยาวเกินไป",
	"the code is not correct":                                                               "รหัสไม่ถูกต้อง ลองดูรหัสในอีเมลล่าสุดอีกครั้ง",
	"the code has expired or was never sent; ask for a new one":                             "รหัสหมดอายุแล้ว หรือยังไม่ได้ขอรหัส กดขอรหัสใหม่",
	"too many wrong codes; ask for a new one":                                               "กรอกรหัสผิดหลายครั้งเกินไป กดขอรหัสใหม่",
	"a student email must be a university address ending in .ac.th":                         "ต้องเป็นอีเมลมหาวิทยาลัยที่ลงท้ายด้วย .ac.th",
	"this university email already gives another account the student price":                 "อีเมลมหาวิทยาลัยนี้ถูกใช้กับบัญชีอื่นแล้ว",
	"verify a university email (.ac.th) on your account first to get the student price":     "ต้องยืนยันอีเมลมหาวิทยาลัย (.ac.th) ในหน้าบัญชีก่อน จึงจะได้ราคานักศึกษา",
	"verify your email with the 6-digit code first, then you can book":                      "ยืนยันอีเมลด้วยรหัส 6 หลักก่อน แล้วจึงจองได้",
	"only staff can book under another name":                                                "จองในชื่อคนอื่นได้เฉพาะพนักงาน",
	"you cannot change your own role":                                                       "เปลี่ยนสิทธิ์ของตัวเองไม่ได้ ให้แอดมินคนอื่นเปลี่ยนให้",
	"role must be customer, staff or admin":                                                 "สิทธิ์ต้องเป็นลูกค้า พนักงาน หรือแอดมิน",
	"this booking belongs to someone else":                                                  "การจองนี้เป็นของคนอื่น",
	"this booking is not waiting for a deposit":                                             "การจองนี้ไม่ได้รอจ่ายมัดจำแล้ว",
	"the table was held for 15 minutes and that time has passed; please book again":         "ระบบกันโต๊ะไว้ให้ 15 นาทีและเลยเวลาแล้ว กรุณาจองใหม่",
	"only a booking that is waiting for payment or confirmed can be cancelled":              "ยกเลิกได้เฉพาะการจองที่รอจ่ายเงินหรือยืนยันแล้วเท่านั้น",
	"a deposit is only taken while the booking waits for one":                               "รับมัดจำได้เฉพาะตอนที่การจองยังรอมัดจำอยู่",
	"the rest is paid once the booking is confirmed or the customer has arrived":            "รับเงินส่วนที่เหลือได้เมื่อการจองยืนยันแล้วหรือลูกค้ามาถึงแล้ว",
	"kind must be deposit or balance":                                                       "เลือกว่าเป็นเงินมัดจำหรือเงินส่วนที่เหลือ",
	"amount must be more than 0":                                                            "จำนวนเงินต้องมากกว่า 0",
	"this payment has no charge to pay":                                                     "รายการนี้ยังไม่มีรายการเรียกเก็บเงิน",
	"unknown status change":                                                                 "เปลี่ยนสถานะแบบนี้ไม่ได้",
	"table code must be 1 to 20 characters":                                                 "รหัสโต๊ะต้องยาว 1 ถึง 20 ตัวอักษร",
	"seats must be at least 1, and max must not be below min (50 at most)":                  "จำนวนที่นั่งต่ำสุดต้องอย่างน้อย 1 และสูงสุดต้องไม่น้อยกว่าต่ำสุด (ไม่เกิน 50)",
	"prices must not be negative, and the student price must not be above the normal price": "ราคาต้องไม่ติดลบ และราคานักศึกษาต้องไม่แพงกว่าราคาปกติ",
	"another table already has this code":                                                   "มีโต๊ะอื่นใช้รหัสนี้แล้ว",
	"each weekday (0 to 6) may appear once":                                                 "แต่ละวันตั้งเวลาได้ครั้งเดียว",
	"times must be on the hour or half hour, between 00:00 and 24:00":                       "เวลาต้องลงที่ต้นชั่วโมงหรือครึ่งชั่วโมง ระหว่าง 00:00 ถึง 24:00",
	"opening and closing time must differ":                                                  "เวลาเปิดกับเวลาปิดต้องไม่ใช่เวลาเดียวกัน",
	"no such closure":                                                                       "ไม่พบวันปิดนี้",
	"something went wrong on our side; please try again":                                    "ระบบขัดข้อง ลองใหม่อีกครั้ง ถ้ายังไม่ได้ให้ติดต่อร้าน",
}

var weekdaysThai = map[string]string{
	"Sunday": "วันอาทิตย์", "Monday": "วันจันทร์", "Tuesday": "วันอังคาร", "Wednesday": "วันพุธ",
	"Thursday": "วันพฤหัสบดี", "Friday": "วันศุกร์", "Saturday": "วันเสาร์",
}

var statusThai = map[string]string{
	"pending_payment": "รอจ่ายมัดจำ",
	"confirmed":       "ยืนยันแล้ว",
	"checked_in":      "มาถึงร้านแล้ว",
	"completed":       "เสร็จแล้ว",
	"cancelled":       "ยกเลิกแล้ว",
	"no_show":         "ไม่มาตามนัด",
	"expired":         "หมดเวลาจ่าย",
}

var thaiPatterns = []struct {
	re *regexp.Regexp
	f  func(m []string) string
}{
	{regexp.MustCompile(`^a booking must be at least (.+) long$`), func(m []string) string { return "จองได้อย่างน้อย " + thaiDuration(m[1]) }},
	{regexp.MustCompile(`^a booking can be at most (.+) long$`), func(m []string) string { return "จองได้นานสุด " + thaiDuration(m[1]) }},
	{regexp.MustCompile(`^bookings open (\d+) days ahead$`), func(m []string) string {
		return "จองล่วงหน้าได้ไม่เกิน " + m[1] + " วัน"
	}},
	{regexp.MustCompile(`^the shop is open (\S+) to (\S+) that day$`), func(m []string) string {
		return "วันนั้นร้านเปิด " + m[1] + " ถึง " + m[2] + " น. เลือกเวลาให้อยู่ในช่วงนี้"
	}},
	{regexp.MustCompile(`^the shop is closed on (\w+)$`), func(m []string) string { return "ร้านปิดทุก" + weekdaysThai[m[1]] }},
	{regexp.MustCompile(`^the shop is closed then: ?(.*)$`), func(m []string) string {
		if m[1] == "" {
			return "ร้านปิดพิเศษในช่วงเวลานั้น"
		}
		return "ร้านปิดพิเศษในช่วงเวลานั้น (" + m[1] + ")"
	}},
	{regexp.MustCompile(`^please wait (\d+) seconds before asking for another code$`), func(m []string) string {
		return "เพิ่งส่งรหัสไป รออีก " + m[1] + " วินาทีแล้วค่อยขอใหม่"
	}},
	{regexp.MustCompile(`^that is more than the (\d+) satang still owed$`), func(m []string) string {
		n, _ := strconv.ParseInt(m[1], 10, 64)
		return "ยอดนี้เกินยอดที่ยังค้างอยู่ " + baht(n)
	}},
	{regexp.MustCompile(`^(\d+) satang is still owed$`), func(m []string) string {
		n, _ := strconv.ParseInt(m[1], 10, 64)
		return "ยังค้างจ่ายอีก " + baht(n) + " รับเงินให้ครบก่อน"
	}},
	{regexp.MustCompile(`^only a (\w+) booking can become (\w+); this one is (\w+)$`), func(m []string) string {
		return "เปลี่ยนเป็น \"" + statusThai[m[2]] + "\" ได้เฉพาะการจองที่ \"" + statusThai[m[1]] + "\" แต่การจองนี้ \"" + statusThai[m[3]] + "\""
	}},
}

func thaiDuration(s string) string {
	d, err := time.ParseDuration(s)
	if err != nil {
		return s
	}
	h := d.Hours()
	if h == float64(int(h)) {
		return fmt.Sprintf("%d ชั่วโมง", int(h))
	}
	return fmt.Sprintf("%.1f ชั่วโมง", h)
}

// thaiMessage turns an English store message into Thai for the pages.
func thaiMessage(msg string) string {
	if th, ok := thaiMessages[msg]; ok {
		return th
	}
	for _, p := range thaiPatterns {
		if m := p.re.FindStringSubmatch(msg); m != nil {
			return p.f(m)
		}
	}
	return "ทำรายการไม่สำเร็จ (" + msg + ")"
}

// baht formats satang as Thai baht: 123456 becomes "1,234.56 บาท", and
// whole amounts drop the ".00".
func baht(satang int64) string {
	neg := satang < 0
	if neg {
		satang = -satang
	}
	whole := strconv.FormatInt(satang/100, 10)
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	s := b.String()
	if satang%100 != 0 {
		s += fmt.Sprintf(".%02d", satang%100)
	}
	if neg {
		s = "-" + s
	}
	return s + " บาท"
}

var monthsThai = []string{"", "ม.ค.", "ก.พ.", "มี.ค.", "เม.ย.", "พ.ค.", "มิ.ย.", "ก.ค.", "ส.ค.", "ก.ย.", "ต.ค.", "พ.ย.", "ธ.ค."}
var daysShortThai = []string{"อา.", "จ.", "อ.", "พ.", "พฤ.", "ศ.", "ส."}

// thaiDate writes a day the Thai way, Buddhist year: "ศ. 25 ธ.ค. 2569".
func thaiDate(t time.Time) string {
	t = t.In(bangkok)
	return fmt.Sprintf("%s %d %s %d", daysShortThai[t.Weekday()], t.Day(), monthsThai[t.Month()], t.Year()+543)
}

// thaiDayTime is a date and a time: "ศ. 25 ธ.ค. 2569 18:00".
func thaiDayTime(t time.Time) string {
	return thaiDate(t) + " " + t.In(bangkok).Format("15:04") + " น."
}
