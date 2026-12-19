package httpapi

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Zen-107/The-Initiative-Portal/internal/audit"
	"github.com/Zen-107/The-Initiative-Portal/internal/auth"
	"github.com/Zen-107/The-Initiative-Portal/internal/booking"
	"github.com/Zen-107/The-Initiative-Portal/internal/payment"
	"github.com/Zen-107/The-Initiative-Portal/web"
)

// The website: Go templates plus htmx. Every form also works without
// JavaScript (plain POST, then a redirect); htmx only makes the table search
// update in place and page changes feel quicker.

var bangkok = booking.Bangkok

// V is the data a page template gets.
type V map[string]any

// notices are the fixed messages a redirect can ask the next page to show
// (?msg=key). Only these keys work, so a link cannot put any text on the page.
var notices = map[string]string{
	"booked":         "จองแล้ว ระบบกันโต๊ะไว้ให้ 15 นาที จ่ายมัดจำภายในเวลานั้นเพื่อยืนยันการจอง",
	"paid":           "ได้รับเงินมัดจำแล้ว การจองยืนยันเรียบร้อย",
	"cancelled":      "ยกเลิกการจองแล้ว",
	"verified":       "ยืนยันอีเมลแล้ว ตอนนี้จองโต๊ะได้เลย",
	"sent":           "ส่งรหัสไปที่อีเมลแล้ว รหัสใช้ได้ 10 นาที",
	"reset":          "ตั้งรหัสผ่านใหม่แล้ว และออกจากระบบในเครื่องอื่นทั้งหมดให้แล้ว",
	"student":        "ยืนยันสถานะนักศึกษาแล้ว ใช้ราคานักศึกษาได้ 1 ปี",
	"studentok":      "ยืนยันนักศึกษาหน้าร้านแล้ว ลูกค้าใช้ราคานักศึกษาได้ 1 ปี",
	"studentcleared": "ยกเลิกสถานะนักศึกษาของลูกค้าแล้ว",
	"extended":       "เพิ่มเวลาให้โต๊ะนี้แล้ว ราคาส่วนที่เพิ่มรวมอยู่ในยอดค้างจ่าย",
	"saved":          "บันทึกแล้ว",
	"loggedout":      "ออกจากระบบแล้ว",
	"welcome":        "สร้างบัญชีแล้ว เราส่งรหัส 6 หลักไปที่อีเมลของคุณ กรอกรหัสด้านล่างเพื่อยืนยันอีเมล",
	"done":           "ทำรายการแล้ว",
	"needlogin":      "เข้าสู่ระบบก่อนเพื่อทำรายการนี้",
	"refundgiven":    "บันทึกว่าคืนเงินแล้ว",
	"walkin":         "รับลูกค้า walk-in แล้ว โต๊ะนี้เริ่มนับเวลาตั้งแต่ตอนนี้",
	"settled":        "รับเงินแล้ว และบันทึกว่าลูกค้ากลับแล้ว โต๊ะนี้ว่างแล้ว",
}

var roleThai = map[auth.Role]string{auth.RoleCustomer: "ลูกค้า", auth.RoleStaff: "พนักงาน", auth.RoleAdmin: "แอดมิน"}

var kindThai = map[string]string{"deposit": "มัดจำ", "balance": "ส่วนที่เหลือ", "refund": "คืนเงิน"}
var methodThai = map[string]string{"promptpay": "พร้อมเพย์", "card": "บัตร", "cash": "เงินสด"}
var payStatusThai = map[string]string{"pending": "รอดำเนินการ", "succeeded": "สำเร็จ", "failed": "ไม่สำเร็จ", "cancelled": "ยกเลิก"}

var actionThai = map[string]string{
	"booking.confirmed": "ยืนยันการจอง", "booking.checked_in": "เช็กอิน", "booking.completed": "จบการใช้โต๊ะ",
	"booking.no_show": "ไม่มาตามนัด", "booking.cancelled": "ยกเลิกการจอง", "booking.expire": "หมดเวลาจ่ายมัดจำ",
	"payment.cash": "รับเงินสด", "payment.refund": "คืนเงิน", "booking.walk_in": "รับลูกค้า walk-in",
	"user.set_role": "เปลี่ยนสิทธิ์", "user.reset_password": "ตั้งรหัสผ่านใหม่", "user.verify_student": "ยืนยันนักศึกษา",
	"user.verify_student_counter": "ยืนยันนักศึกษาหน้าร้าน",
	"game.create":                 "เพิ่มเกม", "game.update": "แก้ไขเกม", "booking.extend": "เพิ่มเวลาโต๊ะ", "user.clear_student": "ยกเลิกสถานะนักศึกษา",
	"table.create": "เพิ่มโต๊ะ", "table.update": "แก้ไขโต๊ะ",
	"shop.set_hours": "ตั้งเวลาเปิดปิด", "shop.add_closure": "เพิ่มวันปิดพิเศษ", "shop.remove_closure": "ลบวันปิดพิเศษ",
}

func lookup[K comparable](m map[K]string, k K) string {
	if v, ok := m[k]; ok {
		return v
	}
	return fmt.Sprint(k)
}

var funcs = template.FuncMap{
	"baht":      baht,
	"date":      thaiDate,
	"daytime":   thaiDayTime,
	"clock":     func(t time.Time) string { return t.In(bangkok).Format("15:04") },
	"status":    func(s string) string { return lookup(statusThai, s) },
	"role":      func(r auth.Role) string { return lookup(roleThai, r) },
	"kind":      func(s string) string { return lookup(kindThai, s) },
	"method":    func(s string) string { return lookup(methodThai, s) },
	"paystatus": func(s string) string { return lookup(payStatusThai, s) },
	"action":    func(s string) string { return lookup(actionThai, s) },
	"weekday": func(d int) string {
		return []string{"วันอาทิตย์", "วันจันทร์", "วันอังคาร", "วันพุธ", "วันพฤหัสบดี", "วันศุกร์", "วันเสาร์"}[d]
	},
	"minutes":    func(m int) string { return fmt.Sprintf("%02d:%02d", m/60, m%60) },
	"hoursf":     func(f float64) string { return strconv.FormatFloat(math.Round(f*10)/10, 'f', -1, 64) },
	"percent":    func(f float64) string { return strconv.FormatFloat(f, 'f', 1, 64) + "%" },
	"sub":        func(a, b int64) int64 { return a - b },
	"satangBaht": func(s int64) string { return strconv.FormatFloat(float64(s)/100, 'f', -1, 64) },
	"newKey":     payment.NewKey,
	"json":       func(b []byte) string { return string(b) },
}

type pages struct {
	s    *server
	tmpl map[string]*template.Template
}

func loadPages(s *server) (*pages, error) {
	p := &pages{s: s, tmpl: map[string]*template.Template{}}
	names, err := fs.Glob(web.Files, "templates/*.html")
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		base := strings.TrimPrefix(name, "templates/")
		if base == "layout.html" {
			continue
		}
		t, err := template.New(base).Funcs(funcs).ParseFS(web.Files, "templates/layout.html", name)
		if err != nil {
			return nil, err
		}
		p.tmpl[strings.TrimSuffix(base, ".html")] = t
	}
	return p, nil
}

// render draws a whole page, or only one named block for htmx requests
// that ask for it (block != "").
func (p *pages) render(w http.ResponseWriter, r *http.Request, status int, page, block string, v V) {
	t, ok := p.tmpl[page]
	if !ok {
		http.Error(w, "page not found: "+page, http.StatusInternalServerError)
		return
	}
	if v == nil {
		v = V{}
	}
	if u, ok := userFrom(r.Context()); ok {
		v["User"] = u
	}
	if _, ok := v["Notice"]; !ok {
		v["Notice"] = notices[r.URL.Query().Get("msg")]
	}
	v["Path"] = r.URL.Path
	// Staff and admins work in the back office. On the shop's public pages
	// they see the shop as customers do, under a bar that leads back.
	if u, ok := userFrom(r.Context()); ok && u.Role.IsStaff() {
		if storefront(r.URL.Path) {
			v["Preview"] = true
		} else {
			v["Backoffice"] = true
		}
	}
	name := "layout"
	if block != "" {
		name = block
	}
	// Render to a buffer first, so a template error gives a clean 500
	// instead of half a page.
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, name, v); err != nil {
		log.Printf("render %s: %v", page, err)
		http.Error(w, "ระบบแสดงหน้านี้ไม่ได้ ลองใหม่อีกครั้ง", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	buf.WriteTo(w)
}

// formError re-draws a form with a Thai message. 422 tells htmx (see the
// htmx-config meta tag) to still show the page.
func (p *pages) formError(w http.ResponseWriter, r *http.Request, page string, err error, v V) {
	code, msg := Status(err)
	if code == http.StatusInternalServerError {
		log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
	}
	if v == nil {
		v = V{}
	}
	v["Error"] = thaiMessage(msg)
	var rule *booking.RuleError
	if errors.As(err, &rule) && rule.Th != "" {
		v["Error"] = rule.Th
	}
	var limit *LimitError
	if errors.As(err, &limit) {
		v["Error"] = fmt.Sprintf("ลองหลายครั้งเกินไปจากเครื่องนี้ รออีกประมาณ %d นาทีแล้วลองใหม่", limit.Minutes())
	}
	p.render(w, r, http.StatusUnprocessableEntity, page, "", v)
}

func redirect(w http.ResponseWriter, r *http.Request, to, msg string) {
	if msg != "" {
		sep := "?"
		if strings.Contains(to, "?") {
			sep = "&"
		}
		to += sep + "msg=" + msg
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// storefront reports whether path is one of the shop's public pages, the
// ones an admin may want to preview as a customer sees them.
func storefront(path string) bool {
	return path == "/" || path == "/book" || path == "/games" || strings.HasPrefix(path, "/games/")
}

// staffHome sends staff and admins to the back office after they log in,
// unless they were on their way to a back-office page or a booking.
func staffHome(u auth.User, next string) string {
	if u.Role.IsStaff() && !strings.HasPrefix(next, "/admin") && !strings.HasPrefix(next, "/bookings/") {
		return "/admin"
	}
	return next
}

// safeNext only allows a path on this site, so ?next= cannot send people
// to another website after they log in.
func safeNext(next string) string {
	if strings.HasPrefix(next, "/") && !strings.HasPrefix(next, "//") && !strings.HasPrefix(next, "/\\") {
		return next
	}
	return "/"
}

func (p *pages) login(h userHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, ok := userFrom(r.Context())
		if !ok {
			redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), "needlogin")
			return
		}
		h(w, r, u)
	})
}

func (p *pages) role(roles ...auth.Role) func(userHandler) http.Handler {
	return func(h userHandler) http.Handler {
		return p.login(func(w http.ResponseWriter, r *http.Request, u auth.User) {
			for _, role := range roles {
				if u.Role == role {
					h(w, r, u)
					return
				}
			}
			p.render(w, r, http.StatusForbidden, "message", "", V{
				"Title": "ไม่มีสิทธิ์เข้าหน้านี้",
				"Text":  "หน้านี้สำหรับพนักงานหรือแอดมินของร้านเท่านั้น ถ้าคิดว่าควรเข้าได้ ให้แอดมินเปลี่ยนสิทธิ์บัญชีให้",
			})
		})
	}
}

func (p *pages) routes(mux *http.ServeMux) {
	static, _ := fs.Sub(web.Files, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })

	login := p.login
	staff, admin := p.role(auth.RoleStaff, auth.RoleAdmin), p.role(auth.RoleAdmin)

	mux.HandleFunc("GET /{$}", p.home)
	mux.HandleFunc("GET /book", p.bookPage)
	mux.Handle("POST /book", login(p.bookSubmit))
	mux.Handle("GET /bookings", login(p.myBookings))
	mux.Handle("GET /bookings/{id}", login(p.bookingPage))
	mux.Handle("POST /bookings/{id}/pay", login(p.pay))
	mux.Handle("POST /bookings/{id}/cancel", login(p.cancel))
	mux.Handle("POST /payments/{id}/simulate", login(p.simulate))

	mux.HandleFunc("GET /login", p.loginPage)
	mux.HandleFunc("POST /login", p.loginSubmit)
	mux.HandleFunc("GET /register", p.registerPage)
	mux.HandleFunc("POST /register", p.registerSubmit)
	mux.HandleFunc("POST /logout", p.logout)
	mux.Handle("GET /verify", login(p.verifyPage))
	mux.Handle("POST /verify", login(p.verifySubmit))
	mux.Handle("POST /verify/resend", login(p.verifyResend))
	mux.HandleFunc("GET /forgot", p.forgotPage)
	mux.HandleFunc("POST /forgot", p.forgotSubmit)
	mux.HandleFunc("POST /reset", p.resetSubmit)
	mux.Handle("GET /account", login(p.accountPage))
	mux.Handle("POST /account/student", login(p.studentStart))
	mux.Handle("POST /account/student/verify", login(p.studentVerify))

	mux.Handle("GET /admin", staff(p.adminBoard))
	mux.Handle("GET /admin/day", staff(p.adminDay))
	mux.Handle("POST /admin/bookings/{id}/status", staff(p.adminStatus))
	mux.Handle("POST /admin/bookings/{id}/cash", staff(p.adminCash))
	mux.Handle("POST /admin/bookings/{id}/settle", staff(p.adminSettle))
	mux.Handle("POST /admin/bookings/{id}/cancel", staff(p.adminCancel))
	mux.Handle("POST /admin/tables/{id}/walk-in", staff(p.adminWalkIn))
	mux.Handle("GET /admin/refunds", staff(p.adminRefunds))
	mux.Handle("POST /admin/refunds/{id}/finish", staff(p.adminFinishRefund))
	mux.Handle("GET /admin/audit", staff(p.adminAudit))

	mux.HandleFunc("GET /games", p.gamesPage)
	mux.HandleFunc("GET /games/{id}", p.gamePage)
	mux.Handle("GET /admin/games", staff(p.adminGames))
	mux.Handle("POST /admin/games", staff(p.adminSaveGame))
	mux.Handle("POST /admin/games/{id}", staff(p.adminSaveGame))
	mux.Handle("POST /admin/bookings/{id}/extend", staff(p.adminExtend))
	mux.Handle("GET /admin/customers", staff(p.adminCustomers))
	mux.Handle("POST /admin/customers/{id}/student", staff(p.adminStudent))
	mux.Handle("GET /admin/users", admin(p.adminUsers))
	mux.Handle("POST /admin/users/{id}/role", admin(p.adminSetRole))
	mux.Handle("GET /admin/shop", admin(p.adminShop))
	mux.Handle("POST /admin/tables", admin(p.adminSaveTable))
	mux.Handle("POST /admin/tables/{id}", admin(p.adminSaveTable))
	mux.Handle("POST /admin/hours", admin(p.adminHours))
	mux.Handle("POST /admin/closures", admin(p.adminAddClosure))
	mux.Handle("POST /admin/closures/{id}/delete", admin(p.adminRemoveClosure))
	mux.Handle("GET /admin/report", admin(p.adminReport))
}

// ---- Customer pages ----

func (p *pages) home(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tables, err := p.s.Bookings.Tables(ctx, false)
	if err != nil {
		p.formError(w, r, "home", err, nil)
		return
	}
	hours, err := p.s.Bookings.OpeningHours(ctx)
	if err != nil {
		p.formError(w, r, "home", err, nil)
		return
	}
	closures, _ := p.s.Bookings.Closures(ctx)
	games, _ := p.s.Bookings.Games(ctx, false)
	shelf := games
	if len(shelf) > 8 {
		shelf = shelf[:8]
	}
	p.render(w, r, http.StatusOK, "home", "", V{
		"Title": "จองโต๊ะร้านบอร์ดเกม", "Tables": tables, "Hours": hours, "Closures": closures,
		"Deposit": booking.DepositPercent, "MaxUpcoming": booking.MaxUpcoming, "Shelf": shelf, "GameCount": len(games),
		"Membership": membership, "Today": int(time.Now().In(bangkok).Weekday()),
	})
}

// search is what the customer chose on the booking page.
type search struct {
	Date     string // YYYY-MM-DD
	Start    string // HH:MM
	Hours    string // e.g. 2.5
	Party    int
	Students int
	Games    []int // games picked to play, at most booking.MaxGamesPerBooking
}

func readSearch(vals url.Values) search {
	get := vals.Get
	party, _ := strconv.Atoi(get("party"))
	students, _ := strconv.Atoi(get("students"))
	sr := search{Date: get("date"), Start: get("start"), Hours: get("hours"), Party: party, Students: students}
	for _, g := range vals["game"] {
		if id, err := strconv.Atoi(g); err == nil && id > 0 && !slices.Contains(sr.Games, id) {
			sr.Games = append(sr.Games, id)
		}
	}
	if sr.Party == 0 {
		sr.Party = 2
	}
	if sr.Date == "" && get("table") == "" {
		// Show tables at once: today, or tomorrow when today's start has passed.
		now := time.Now().In(bangkok)
		day := now
		if now.Hour() >= 17 {
			day = now.AddDate(0, 0, 1)
		}
		sr.Date = day.Format("2006-01-02")
	}
	if sr.Start == "" {
		sr.Start = "18:00"
	}
	if sr.Hours == "" {
		sr.Hours = "3"
	}
	return sr
}

func (sr search) times() (start, end time.Time, ok bool) {
	start, err := time.ParseInLocation("2006-01-02 15:04", sr.Date+" "+sr.Start, bangkok)
	if err != nil {
		return start, end, false
	}
	h, err := strconv.ParseFloat(sr.Hours, 64)
	if err != nil || h <= 0 || h > 24 {
		return start, end, false
	}
	return start, start.Add(time.Duration(h * float64(time.Hour))), true
}

// offer is one table on the booking page with its price worked out.
type offer struct {
	booking.TableSlot
	Total, Deposit int64
	Normal         int // people paying the normal price
	Hours          float64
}

func (p *pages) bookView(r *http.Request, sr search) V {
	today := time.Now().In(bangkok)
	var starts []string
	for m := 0; m < 24*60; m += 30 {
		starts = append(starts, fmt.Sprintf("%02d:%02d", m/60, m%60))
	}
	v := V{
		"Title": "หาโต๊ะว่างและจอง", "S": sr, "Starts": starts,
		"HourOptions": []string{"1", "1.5", "2", "2.5", "3", "3.5", "4", "4.5", "5", "5.5", "6"},
		"MinDate":     today.Format("2006-01-02"),
		"MaxDate":     today.Add(booking.BookAhead).Format("2006-01-02"),
		"Deposit":     booking.DepositPercent,
		"MaxUpcoming": booking.MaxUpcoming,
	}
	p.addGamePicker(r, sr, v)
	if sr.Date == "" {
		return v
	}
	start, end, ok := sr.times()
	if !ok {
		v["SearchError"] = "เลือกวัน เวลาเริ่ม และจำนวนชั่วโมงให้ครบ"
		return v
	}
	if sr.Students < 0 || sr.Students > sr.Party {
		v["SearchError"] = thaiMessage("the number of students must be between 0 and the party size")
		return v
	}
	slots, err := p.s.Bookings.Available(r.Context(), start, end, sr.Party)
	if err != nil {
		_, msg := Status(err)
		v["SearchError"] = thaiMessage(msg)
		return v
	}
	var offers []offer
	free := 0
	for _, ts := range slots {
		total, deposit := booking.Price(ts.Price, ts.StudentPrice, sr.Party, sr.Students, start, end)
		offers = append(offers, offer{TableSlot: ts, Total: total, Deposit: deposit, Normal: sr.Party - sr.Students, Hours: end.Sub(start).Hours()})
		if ts.Free && ts.Fits {
			free++
		}
	}
	v["Offers"], v["FreeCount"], v["Start"], v["End"] = offers, free, start, end
	return v
}

func (p *pages) bookPage(w http.ResponseWriter, r *http.Request) {
	sr := readSearch(r.URL.Query())
	block := ""
	if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Target") == "results" {
		block = "results"
	}
	p.render(w, r, http.StatusOK, "book", block, p.bookView(r, sr))
}

func (p *pages) bookSubmit(w http.ResponseWriter, r *http.Request, u auth.User) {
	r.ParseForm()
	sr := readSearch(r.PostForm)
	table, _ := strconv.Atoi(r.PostForm.Get("table"))
	start, end, ok := sr.times()
	if !ok || table == 0 {
		p.formError(w, r, "book", booking.ErrInvalidTime, p.bookView(r, sr))
		return
	}
	if u.Role.IsStaff() {
		p.formError(w, r, "book", &booking.RuleError{
			Msg: "staff accounts cannot book a table for themselves",
			Th:  "บัญชีพนักงานและแอดมินใช้ดูหน้าร้านเท่านั้น จองโต๊ะไม่ได้ ถ้าจะเล่นเองให้ใช้บัญชีลูกค้า",
		}, p.bookView(r, sr))
		return
	}
	if !u.EmailVerified {
		redirect(w, r, "/verify", "")
		return
	}
	b, err := p.s.book(r, u, table, bookingInput{PartySize: sr.Party, StudentCount: sr.Students, Start: start, End: end, GameIDs: sr.Games})
	if err != nil {
		p.formError(w, r, "book", err, p.bookView(r, sr))
		return
	}
	redirect(w, r, fmt.Sprintf("/bookings/%d", b.ID), "booked")
}

func (p *pages) myBookings(w http.ResponseWriter, r *http.Request, u auth.User) {
	if u.Role.IsStaff() {
		redirect(w, r, "/admin", "") // staff have no bookings of their own
		return
	}
	list, err := p.s.Bookings.ListByUser(r.Context(), u.ID)
	if err != nil {
		p.formError(w, r, "bookings", err, nil)
		return
	}
	p.render(w, r, http.StatusOK, "bookings", "", V{"Title": "การจองของฉัน", "Bookings": list, "Games": p.gamesOf(r, list)})
}

func (p *pages) loadBooking(w http.ResponseWriter, r *http.Request, u auth.User) (booking.Booking, bool) {
	id, ok := pathID(r)
	var b booking.Booking
	err := booking.ErrNotFound
	if ok {
		b, err = p.s.Bookings.Get(r.Context(), int64(id))
		if err == nil && !u.Role.IsStaff() && b.UserID != u.ID {
			err = booking.ErrNotFound
		}
	}
	if err != nil {
		code, msg := Status(err)
		p.render(w, r, code, "message", "", V{"Title": "ไม่พบการจอง", "Text": thaiMessage(msg)})
		return b, false
	}
	return b, true
}

func (p *pages) bookingView(r *http.Request, b booking.Booking) V {
	payments, _ := p.s.Payments.ForBooking(r.Context(), b.ID)
	var pending *payment.Payment
	for i := range payments {
		if payments[i].Kind == "deposit" && payments[i].Status == "pending" && payments[i].ProviderRef != "" {
			pending = &payments[i]
		}
	}
	_, demo := p.s.Payments.Provider().(payment.Demo)
	refundable := time.Until(b.Start) >= payment.RefundNoticeBefore
	games, _ := p.s.Bookings.GamesFor(r.Context(), []int64{b.ID})
	return V{
		"Games": games[b.ID],
		"Title": fmt.Sprintf("การจองเลขที่ %d", b.ID), "B": b, "Payments": payments, "Pending": pending,
		"Demo": demo, "Refundable": refundable, "Owed": b.TotalAmount - b.PaidAmount,
		"CanCancel":  b.Status == booking.StatusPendingPayment || b.Status == booking.StatusConfirmed,
		"CanPay":     b.Status == booking.StatusPendingPayment,
		"Deposit":    booking.DepositPercent,
		"RefundHour": int(payment.RefundNoticeBefore.Hours()),
	}
}

func (p *pages) bookingPage(w http.ResponseWriter, r *http.Request, u auth.User) {
	b, ok := p.loadBooking(w, r, u)
	if !ok {
		return
	}
	p.render(w, r, http.StatusOK, "booking", "", p.bookingView(r, b))
}

func (p *pages) pay(w http.ResponseWriter, r *http.Request, u auth.User) {
	b, ok := p.loadBooking(w, r, u)
	if !ok {
		return
	}
	key := r.PostFormValue("key")
	if len(key) != 36 {
		key = payment.NewKey()
	}
	if _, err := p.s.Payments.StartDeposit(r.Context(), actor(u), b.ID, key); err != nil {
		p.formError(w, r, "booking", err, p.bookingView(r, b))
		return
	}
	redirect(w, r, fmt.Sprintf("/bookings/%d", b.ID), "")
}

func (p *pages) simulate(w http.ResponseWriter, r *http.Request, u auth.User) {
	demo, ok := p.s.Payments.Provider().(payment.Demo)
	id, okID := pathID(r)
	if !ok || !okID {
		http.NotFound(w, r)
		return
	}
	pay, err := p.s.Payments.Get(r.Context(), int64(id))
	if err == nil {
		err = p.s.simulate(r, u, demo, int64(id))
	}
	if err != nil {
		code, msg := Status(err)
		p.render(w, r, code, "message", "", V{"Title": "จ่ายเงินไม่สำเร็จ", "Text": thaiMessage(msg)})
		return
	}
	redirect(w, r, fmt.Sprintf("/bookings/%d", pay.BookingID), "paid")
}

func (p *pages) cancel(w http.ResponseWriter, r *http.Request, u auth.User) {
	b, ok := p.loadBooking(w, r, u)
	if !ok {
		return
	}
	if _, err := p.s.Payments.Cancel(r.Context(), actor(u), b.ID, r.PostFormValue("reason"), false); err != nil {
		p.formError(w, r, "booking", err, p.bookingView(r, b))
		return
	}
	redirect(w, r, fmt.Sprintf("/bookings/%d", b.ID), "cancelled")
}

// ---- Accounts ----

func (p *pages) loginPage(w http.ResponseWriter, r *http.Request) {
	p.render(w, r, http.StatusOK, "login", "", V{"Title": "เข้าสู่ระบบ", "Next": r.URL.Query().Get("next")})
}

func (p *pages) loginSubmit(w http.ResponseWriter, r *http.Request) {
	email, next := r.PostFormValue("email"), r.PostFormValue("next")
	v := V{"Title": "เข้าสู่ระบบ", "Next": next, "Email": email}
	if isBot(r) {
		// Answer like a wrong password, and count it as one.
		p.s.guard.loginFailed(normEmail(email), p.s.clientIP(r))
		p.formError(w, r, "login", auth.ErrBadCredentials, v)
		return
	}
	u, wait, err := p.s.logIn(w, r, email, r.PostFormValue("password"))
	switch {
	case wait > 0:
		v["Error"] = fmt.Sprintf("ใส่รหัสผ่านผิดหลายครั้งเกินไป รออีกประมาณ %d นาทีแล้วลองใหม่ หรือกดลืมรหัสผ่าน", int(wait.Minutes())+1)
		p.render(w, r, http.StatusUnprocessableEntity, "login", "", v)
	case err != nil:
		p.formError(w, r, "login", err, v)
	case !u.EmailVerified:
		redirect(w, r, "/verify", "")
	default:
		redirect(w, r, staffHome(u, safeNext(next)), "")
	}
}

func (p *pages) registerPage(w http.ResponseWriter, r *http.Request) {
	p.render(w, r, http.StatusOK, "register", "", V{"Title": "สร้างบัญชี"})
}

func (p *pages) registerSubmit(w http.ResponseWriter, r *http.Request) {
	in := auth.Signup{
		Email: r.PostFormValue("email"), Password: r.PostFormValue("password"),
		DisplayName: r.PostFormValue("name"), Phone: r.PostFormValue("phone"),
	}
	var err error
	if isBot(r) {
		err = errBot
	} else {
		_, err = p.s.signUp(w, r, in)
	}
	if err != nil {
		p.formError(w, r, "register", err, V{"Title": "สร้างบัญชี", "Form": in})
		return
	}
	redirect(w, r, "/verify", "welcome")
}

func (p *pages) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil && c.Value != "" {
		p.s.Users.EndSession(r.Context(), c.Value)
	}
	p.s.clearCookie(w)
	redirect(w, r, "/", "loggedout")
}

func (p *pages) verifyPage(w http.ResponseWriter, r *http.Request, u auth.User) {
	if u.EmailVerified {
		redirect(w, r, "/book", "")
		return
	}
	p.render(w, r, http.StatusOK, "verify", "", p.verifyView(r, u))
}

// verifyView includes how many seconds are left before "send a new code"
// works again, so the button can count down instead of failing when pressed.
func (p *pages) verifyView(r *http.Request, u auth.User) V {
	wait, _ := p.s.Users.CodeWait(r.Context(), u.ID, auth.PurposeVerifyEmail)
	return V{"Title": "ยืนยันอีเมล", "Wait": int(wait.Seconds() + 0.999)}
}

func (p *pages) verifySubmit(w http.ResponseWriter, r *http.Request, u auth.User) {
	if _, err := p.s.Users.VerifyEmail(r.Context(), u.ID, strings.TrimSpace(r.PostFormValue("code"))); err != nil {
		p.formError(w, r, "verify", err, p.verifyView(r, u))
		return
	}
	redirect(w, r, "/book", "verified")
}

func (p *pages) verifyResend(w http.ResponseWriter, r *http.Request, u auth.User) {
	if err := p.s.sendVerifyCode(r.Context(), u); err != nil {
		p.formError(w, r, "verify", err, p.verifyView(r, u))
		return
	}
	redirect(w, r, "/verify", "sent")
}

func (p *pages) forgotPage(w http.ResponseWriter, r *http.Request) {
	p.render(w, r, http.StatusOK, "forgot", "", V{"Title": "ลืมรหัสผ่าน"})
}

func (p *pages) forgotSubmit(w http.ResponseWriter, r *http.Request) {
	email := strings.TrimSpace(r.PostFormValue("email"))
	err := errBot
	if !isBot(r) {
		err = take(p.s.guard.forgot, p.s.clientIP(r))
	}
	if err != nil {
		p.formError(w, r, "forgot", err, V{"Title": "ลืมรหัสผ่าน", "Email": email})
		return
	}
	p.s.requestReset(r.Context(), email)
	p.render(w, r, http.StatusOK, "forgot", "", V{
		"Title": "ลืมรหัสผ่าน", "Email": email, "Sent": true,
		"Notice": "ถ้าอีเมลนี้มีบัญชีอยู่ เราส่งรหัส 6 หลักไปให้แล้ว รหัสใช้ได้ 10 นาที",
	})
}

func (p *pages) resetSubmit(w http.ResponseWriter, r *http.Request) {
	email := r.PostFormValue("email")
	u, err := p.s.Users.ResetPassword(r.Context(), email, strings.TrimSpace(r.PostFormValue("code")), r.PostFormValue("password"))
	if err == nil {
		err = p.s.startSession(w, r, u)
	}
	if err != nil {
		p.formError(w, r, "forgot", err, V{"Title": "ลืมรหัสผ่าน", "Email": email, "Sent": true})
		return
	}
	redirect(w, r, "/account", "reset")
}

func (p *pages) accountPage(w http.ResponseWriter, r *http.Request, u auth.User) {
	p.render(w, r, http.StatusOK, "account", "", V{"Title": "บัญชีของฉัน", "StudentSent": r.URL.Query().Get("msg") == "sent"})
}

func (p *pages) studentStart(w http.ResponseWriter, r *http.Request, u auth.User) {
	if err := p.s.startStudentFor(r.Context(), u, r.PostFormValue("studentEmail")); err != nil {
		p.formError(w, r, "account", err, V{"Title": "บัญชีของฉัน", "StudentEmail": r.PostFormValue("studentEmail")})
		return
	}
	redirect(w, r, "/account", "sent")
}

func (p *pages) studentVerify(w http.ResponseWriter, r *http.Request, u auth.User) {
	if _, err := p.s.Users.VerifyStudent(r.Context(), u.ID, strings.TrimSpace(r.PostFormValue("code"))); err != nil {
		p.formError(w, r, "account", err, V{"Title": "บัญชีของฉัน", "StudentSent": true})
		return
	}
	redirect(w, r, "/account", "student")
}

// ---- Staff ----

func (p *pages) adminDayView(r *http.Request, dayStr string) V {
	day, err := parseDay(dayStr)
	if err != nil {
		day, _ = parseDay("")
	}
	list, err := p.s.Bookings.ListBetween(r.Context(), day, day.AddDate(0, 0, 1))
	if err != nil {
		log.Printf("admin day: %v", err)
	}
	tables, _ := p.s.Bookings.Tables(r.Context(), false)
	refunds, _ := p.s.Payments.Unfinished(r.Context())
	return V{
		"Title": "ตารางการจองรายวัน", "Day": day, "DayStr": day.Format("2006-01-02"),
		"Prev": day.AddDate(0, 0, -1).Format("2006-01-02"), "Next": day.AddDate(0, 0, 1).Format("2006-01-02"),
		"Bookings": list, "Tables": tables, "RefundCount": len(refunds),
		"Games": p.gamesOf(r, list), "Now": time.Now(), "Extend": extendSteps,
	}
}

func (p *pages) adminDay(w http.ResponseWriter, r *http.Request, _ auth.User) {
	p.render(w, r, http.StatusOK, "admin_day", "", p.adminDayView(r, r.URL.Query().Get("date")))
}

func (p *pages) backToDay(w http.ResponseWriter, r *http.Request, err error, msg string) {
	day := r.PostFormValue("date")
	if err != nil {
		p.formError(w, r, "admin_day", err, p.adminDayView(r, day))
		return
	}
	if r.PostFormValue("from") == "board" {
		redirect(w, r, "/admin", msg)
		return
	}
	redirect(w, r, "/admin/day?date="+url.QueryEscape(day), msg)
}

func (p *pages) adminStatus(w http.ResponseWriter, r *http.Request, u auth.User) {
	id, _ := pathID(r)
	p.backToDay(w, r, p.s.Payments.Move(r.Context(), u.ID, int64(id), r.PostFormValue("status")), "done")
}

func (p *pages) adminCash(w http.ResponseWriter, r *http.Request, u auth.User) {
	id, _ := pathID(r)
	amount, err := strconv.ParseFloat(strings.ReplaceAll(r.PostFormValue("amount"), ",", ""), 64)
	if err != nil {
		p.backToDay(w, r, &payment.StateError{Msg: "amount must be more than 0"}, "")
		return
	}
	_, err = p.s.Payments.RecordCash(r.Context(), u.ID, int64(id), r.PostFormValue("kind"), int64(amount*100+0.5), r.PostFormValue("key"))
	p.backToDay(w, r, err, "done")
}

// adminSettle is the "customer leaves" button: it takes what is still owed
// in cash at the counter, then marks the booking finished, in one press.
func (p *pages) adminSettle(w http.ResponseWriter, r *http.Request, u auth.User) {
	id, _ := pathID(r)
	b, err := p.s.Bookings.Get(r.Context(), int64(id))
	if err == nil && b.TotalAmount > b.PaidAmount {
		key := r.PostFormValue("key")
		if len(key) != 36 {
			key = payment.NewKey()
		}
		_, err = p.s.Payments.RecordCash(r.Context(), u.ID, b.ID, "balance", b.TotalAmount-b.PaidAmount, key)
	}
	if err == nil {
		err = p.s.Payments.Move(r.Context(), u.ID, int64(id), booking.StatusCompleted)
	}
	p.backToDay(w, r, err, "settled")
}

func (p *pages) adminCancel(w http.ResponseWriter, r *http.Request, u auth.User) {
	id, _ := pathID(r)
	_, err := p.s.Payments.Cancel(r.Context(), actor(u), int64(id), r.PostFormValue("reason"), r.PostFormValue("refund") == "yes")
	p.backToDay(w, r, err, "cancelled")
}

func (p *pages) adminRefunds(w http.ResponseWriter, r *http.Request, _ auth.User) {
	list, err := p.s.Payments.Unfinished(r.Context())
	if err != nil {
		p.formError(w, r, "admin_refunds", err, V{"Title": "เงินที่ต้องคืน"})
		return
	}
	p.render(w, r, http.StatusOK, "admin_refunds", "", V{"Title": "เงินที่ต้องคืน", "Refunds": list})
}

func (p *pages) adminFinishRefund(w http.ResponseWriter, r *http.Request, u auth.User) {
	id, _ := pathID(r)
	if _, err := p.s.Payments.FinishRefund(r.Context(), u.ID, int64(id)); err != nil {
		list, _ := p.s.Payments.Unfinished(r.Context())
		p.formError(w, r, "admin_refunds", err, V{"Title": "เงินที่ต้องคืน", "Refunds": list})
		return
	}
	redirect(w, r, "/admin/refunds", "refundgiven")
}

func (p *pages) adminAudit(w http.ResponseWriter, r *http.Request, _ auth.User) {
	entity := r.URL.Query().Get("entity")
	id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	list, err := audit.Recent(r.Context(), p.s.Bookings.Pool(), entity, id)
	if err != nil {
		p.formError(w, r, "admin_audit", err, V{"Title": "บันทึกการทำรายการ"})
		return
	}
	p.render(w, r, http.StatusOK, "admin_audit", "", V{"Title": "บันทึกการทำรายการ", "Entries": list, "Entity": entity, "ID": id})
}

// ---- Admin ----

func (p *pages) adminUsers(w http.ResponseWriter, r *http.Request, u auth.User) {
	q := r.URL.Query().Get("q")
	list, err := p.s.Users.ListUsers(r.Context(), q)
	v := V{"Title": "ผู้ใช้และสิทธิ์", "Users": list, "Q": q, "Roles": []auth.Role{auth.RoleCustomer, auth.RoleStaff, auth.RoleAdmin}}
	if err != nil {
		p.formError(w, r, "admin_users", err, v)
		return
	}
	p.render(w, r, http.StatusOK, "admin_users", "", v)
}

func (p *pages) adminSetRole(w http.ResponseWriter, r *http.Request, u auth.User) {
	id, _ := pathID(r)
	if _, err := p.s.Users.SetRole(r.Context(), u.ID, int64(id), auth.Role(r.PostFormValue("role"))); err != nil {
		list, _ := p.s.Users.ListUsers(r.Context(), "")
		p.formError(w, r, "admin_users", err, V{"Title": "ผู้ใช้และสิทธิ์", "Users": list, "Roles": []auth.Role{auth.RoleCustomer, auth.RoleStaff, auth.RoleAdmin}})
		return
	}
	redirect(w, r, "/admin/users?q="+url.QueryEscape(r.PostFormValue("q")), "saved")
}

func (p *pages) adminShopView(r *http.Request) V {
	tables, _ := p.s.Bookings.Tables(r.Context(), true)
	hours, _ := p.s.Bookings.OpeningHours(r.Context())
	closures, _ := p.s.Bookings.Closures(r.Context())
	week := make([]V, 7)
	for d := range 7 {
		week[d] = V{"Day": d, "Open": false, "Opens": "12:00", "Closes": "22:00"}
	}
	for _, h := range hours {
		week[h.Weekday] = V{"Day": h.Weekday, "Open": true, "Opens": fmt.Sprintf("%02d:%02d", h.Opens/60, h.Opens%60), "Closes": fmt.Sprintf("%02d:%02d", h.Closes/60, h.Closes%60)}
	}
	return V{"Title": "จัดการร้าน", "Tables": tables, "Week": week, "Closures": closures}
}

func (p *pages) adminShop(w http.ResponseWriter, r *http.Request, _ auth.User) {
	p.render(w, r, http.StatusOK, "admin_shop", "", p.adminShopView(r))
}

func toSatang(s string) int64 {
	f, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(s), ",", ""), 64)
	if err != nil {
		return -1
	}
	return int64(f*100 + 0.5)
}

func (p *pages) adminSaveTable(w http.ResponseWriter, r *http.Request, u auth.User) {
	id := 0
	if r.PathValue("id") != "" {
		id, _ = pathID(r)
	}
	minSeats, _ := strconv.Atoi(r.PostFormValue("minSeats"))
	maxSeats, _ := strconv.Atoi(r.PostFormValue("maxSeats"))
	in := booking.TableInput{
		Code: r.PostFormValue("code"), Zone: r.PostFormValue("zone"), MinSeats: minSeats, MaxSeats: maxSeats,
		Price: toSatang(r.PostFormValue("price")), StudentPrice: toSatang(r.PostFormValue("studentPrice")),
		Active: r.PostFormValue("active") == "on",
	}
	if _, err := p.s.Bookings.SaveTable(r.Context(), u.ID, id, in); err != nil {
		p.formError(w, r, "admin_shop", err, p.adminShopView(r))
		return
	}
	redirect(w, r, "/admin/shop", "saved")
}

func clockMinutes(s string) (int, bool) {
	if s == "24:00" {
		return 1440, true
	}
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, false
	}
	return t.Hour()*60 + t.Minute(), true
}

func (p *pages) adminHours(w http.ResponseWriter, r *http.Request, u auth.User) {
	r.ParseForm()
	var week []booking.Hours
	for d := range 7 {
		if r.PostForm.Get(fmt.Sprintf("open%d", d)) != "on" {
			continue
		}
		o, ok1 := clockMinutes(r.PostForm.Get(fmt.Sprintf("opens%d", d)))
		c, ok2 := clockMinutes(r.PostForm.Get(fmt.Sprintf("closes%d", d)))
		if !ok1 || !ok2 {
			p.formError(w, r, "admin_shop", &booking.RuleError{Msg: "times must be on the hour or half hour, between 00:00 and 24:00"}, p.adminShopView(r))
			return
		}
		week = append(week, booking.Hours{Weekday: d, Opens: o, Closes: c})
	}
	if err := p.s.Bookings.SetOpeningHours(r.Context(), u.ID, week); err != nil {
		p.formError(w, r, "admin_shop", err, p.adminShopView(r))
		return
	}
	redirect(w, r, "/admin/shop", "saved")
}

func (p *pages) adminAddClosure(w http.ResponseWriter, r *http.Request, u auth.User) {
	start, err1 := time.ParseInLocation("2006-01-02T15:04", r.PostFormValue("start"), bangkok)
	end, err2 := time.ParseInLocation("2006-01-02T15:04", r.PostFormValue("end"), bangkok)
	err := errors.Join(err1, err2)
	if err == nil {
		_, err = p.s.Bookings.AddClosure(r.Context(), u.ID, start, end, r.PostFormValue("reason"))
	} else {
		err = booking.ErrInvalidTime
	}
	if err != nil {
		p.formError(w, r, "admin_shop", err, p.adminShopView(r))
		return
	}
	redirect(w, r, "/admin/shop", "saved")
}

func (p *pages) adminRemoveClosure(w http.ResponseWriter, r *http.Request, u auth.User) {
	id, _ := pathID(r)
	if err := p.s.Bookings.RemoveClosure(r.Context(), u.ID, id); err != nil {
		p.formError(w, r, "admin_shop", err, p.adminShopView(r))
		return
	}
	redirect(w, r, "/admin/shop", "saved")
}

func (p *pages) adminReport(w http.ResponseWriter, r *http.Request, _ auth.User) {
	q := r.URL.Query()
	today, _ := parseDay("")
	from, err1 := parseDay(q.Get("from"))
	to, err2 := parseDay(q.Get("to"))
	if q.Get("from") == "" {
		from = today.AddDate(0, 0, -6)
	}
	v := V{"Title": "รายงานรายได้และการใช้โต๊ะ"}
	if err1 != nil || err2 != nil || to.Before(from) || to.Sub(from) > 92*24*time.Hour {
		v["Error"] = "เลือกช่วงวันที่ให้วันเริ่มอยู่ก่อนวันสุดท้าย และห่างกันไม่เกิน 92 วัน"
		from, to = today.AddDate(0, 0, -6), today
	}
	days, err := p.s.Bookings.Report(r.Context(), from, to.AddDate(0, 0, 1))
	if err != nil {
		p.formError(w, r, "admin_report", err, v)
		return
	}
	var sum booking.DayReport
	for _, d := range days {
		sum.Collected += d.Collected
		sum.Refunded += d.Refunded
		sum.Net += d.Net
		sum.Bookings += d.Bookings
		sum.BookedHours += d.BookedHours
		sum.OpenTableHours += d.OpenTableHours
	}
	if sum.OpenTableHours > 0 {
		sum.Utilization = 100 * sum.BookedHours / sum.OpenTableHours
	}
	v["Days"], v["Sum"], v["From"], v["To"] = days, sum, from.Format("2006-01-02"), to.Format("2006-01-02")
	p.render(w, r, http.StatusOK, "admin_report", "", v)
}

// ---- Customers and students at the counter (staff) ----

func (p *pages) adminCustomers(w http.ResponseWriter, r *http.Request, u auth.User) {
	q := r.URL.Query().Get("q")
	v := V{"Title": "ลูกค้าและนักศึกษา", "Q": q}
	list, err := p.s.Users.ListUsers(r.Context(), q)
	v["Customers"] = list
	if err != nil {
		p.formError(w, r, "admin_customers", err, v)
		return
	}
	p.render(w, r, http.StatusOK, "admin_customers", "", v)
}

// adminStudent confirms (do=confirm) or takes back (do=clear) a
// customer's student price.
func (p *pages) adminStudent(w http.ResponseWriter, r *http.Request, u auth.User) {
	id, _ := pathID(r)
	change, msg := p.s.Users.MarkStudentAtCounter, "studentok"
	if r.PostFormValue("do") == "clear" {
		change, msg = p.s.Users.ClearStudent, "studentcleared"
	}
	q := r.PostFormValue("q")
	if _, err := change(r.Context(), u.ID, int64(id)); err != nil {
		list, _ := p.s.Users.ListUsers(r.Context(), q)
		p.formError(w, r, "admin_customers", err, V{"Title": "ลูกค้าและนักศึกษา", "Q": q, "Customers": list})
		return
	}
	redirect(w, r, "/admin/customers?q="+url.QueryEscape(q), msg)
}
