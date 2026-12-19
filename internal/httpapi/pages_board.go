package httpapi

import (
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"time"

	"github.com/Zen-107/The-Initiative-Portal/internal/auth"
	"github.com/Zen-107/The-Initiative-Portal/internal/booking"
)

// extendSteps are the choices staff get when a party wants to play longer.
var extendSteps = []int{30, 60, 90, 120}

// boardTable is one table on the staff's "today" board: who is there now
// or coming next, and who comes after that.
type boardTable struct {
	booking.Table
	State string           // seated, overdue, waiting, held or free
	Now   *booking.Booking // the booking the table is busy with now or next
	Queue []booking.Booking
	// FreeUntil is when the table stops being free for a walk-in: the next
	// booking or closing time. WalkIn lists the lengths that fit, in
	// minutes; it is empty when the table is taken now or the shop is shut.
	FreeUntil time.Time
	WalkIn    []int
}

// active reports whether a booking still needs the table today.
func active(b booking.Booking) bool {
	switch b.Status {
	case booking.StatusPendingPayment, booking.StatusConfirmed, booking.StatusCheckedIn:
		return true
	}
	return false
}

func (p *pages) boardView(r *http.Request) V {
	now := time.Now()
	day, _ := parseDay("")
	list, _ := p.s.Bookings.ListBetween(r.Context(), day, day.AddDate(0, 0, 1))
	tables, _ := p.s.Bookings.Tables(r.Context(), false)
	refunds, _ := p.s.Payments.Unfinished(r.Context())
	closes, open := p.s.Bookings.ClosesAt(r.Context(), now)
	shelf, _ := p.s.Bookings.Games(r.Context(), false)

	byTable := map[int][]booking.Booking{}
	var upcoming []booking.Booking // games to put out in the next 3 hours
	seated, soon, overdue := 0, 0, 0
	for _, b := range list {
		if !active(b) || (b.Status != booking.StatusCheckedIn && !b.End.After(now)) {
			continue // finished, cancelled, or a no-show staff have not marked yet
		}
		byTable[b.TableID] = append(byTable[b.TableID], b)
		switch {
		case b.Overdue(now):
			overdue++
			seated++
		case b.Status == booking.StatusCheckedIn:
			seated++
		case b.Start.After(now) && b.Start.Before(now.Add(2*time.Hour)):
			soon++
		}
		if b.Status != booking.StatusCheckedIn && b.Start.Before(now.Add(3*time.Hour)) {
			upcoming = append(upcoming, b)
		}
	}

	board := make([]boardTable, 0, len(tables))
	freeNow := 0
	for _, t := range tables {
		bt := boardTable{Table: t, State: "free"}
		queue := byTable[t.ID]
		sort.Slice(queue, func(i, j int) bool { return queue[i].Start.Before(queue[j].Start) })
		// A seated party comes first, whatever its start time.
		for i, b := range queue {
			if b.Status == booking.StatusCheckedIn {
				queue[0], queue[i] = queue[i], queue[0]
				break
			}
		}
		if len(queue) > 0 {
			first := queue[0]
			bt.Now, bt.Queue = &first, queue[1:]
			switch {
			case first.Overdue(now):
				bt.State = "overdue"
			case first.Status == booking.StatusCheckedIn:
				bt.State = "seated"
			case first.Status == booking.StatusPendingPayment:
				bt.State = "held"
			default:
				bt.State = "waiting"
			}
		}
		if open && (bt.State == "free" || bt.State == "waiting") {
			bt.FreeUntil = closes
			if bt.Now != nil && bt.Now.Start.Before(closes) {
				bt.FreeUntil = bt.Now.Start
			}
			bt.WalkIn = walkInSteps(now, bt.FreeUntil)
			if len(bt.WalkIn) > 0 {
				freeNow++
			}
		}
		board = append(board, bt)
	}
	return V{
		"Title": "ภาพรวมวันนี้", "Day": day, "Now": now, "Board": board,
		"Games": p.gamesOf(r, list), "Upcoming": upcoming, "Extend": extendSteps,
		"Seated": seated, "Soon": soon, "Overdue": overdue, "TableCount": len(tables),
		"RefundCount": len(refunds), "FreeNow": freeNow, "Open": open, "Closes": closes, "Shelf": shelf,
		"DayStr": day.Format("2006-01-02"),
	}
}

// walkInSteps lists the lengths, every half hour up to the longest booking,
// that a party starting now can play before until.
func walkInSteps(now, until time.Time) []int {
	var steps []int
	for m := 30; m <= int(booking.MaxLength/time.Minute); m += 30 {
		if now.Add(time.Duration(m) * time.Minute).After(until) {
			break
		}
		steps = append(steps, m)
	}
	return steps
}

func (p *pages) adminWalkIn(w http.ResponseWriter, r *http.Request, u auth.User) {
	id, _ := pathID(r)
	party, _ := strconv.Atoi(r.PostFormValue("party"))
	students, _ := strconv.Atoi(r.PostFormValue("students"))
	minutes, _ := strconv.Atoi(r.PostFormValue("minutes"))
	var games []int
	for _, v := range r.PostForm["game"] {
		if g, err := strconv.Atoi(v); err == nil && g > 0 {
			games = append(games, g)
		}
	}
	_, err := p.s.Bookings.SeatWalkIn(r.Context(), u.ID, booking.WalkIn{
		TableID: id, Name: r.PostFormValue("name"), PartySize: party, StudentCount: students,
		Length: time.Duration(minutes) * time.Minute, GameIDs: games,
	})
	if err != nil {
		p.formError(w, r, "admin_board", err, p.boardView(r))
		return
	}
	redirect(w, r, "/admin", "walkin")
}

func (p *pages) adminBoard(w http.ResponseWriter, r *http.Request, _ auth.User) {
	// Old links to /admin?date=... meant the day list, which moved.
	if d := r.URL.Query().Get("date"); d != "" {
		http.Redirect(w, r, "/admin/day?date="+url.QueryEscape(d), http.StatusSeeOther)
		return
	}
	block := ""
	if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Target") == "board" {
		block = "board" // the page refreshes itself every minute
	}
	p.render(w, r, http.StatusOK, "admin_board", block, p.boardView(r))
}
