package httpapi

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Zen-107/The-Initiative-Portal/internal/auth"
	"github.com/Zen-107/The-Initiative-Portal/internal/booking"
)

func init() {
	funcs["level"] = func(d int) string { return lookup(levelThai, d) }
	funcs["hasPrefix"] = strings.HasPrefix
	funcs["dur"] = func(m int) string { return thaiMinutes(m) }
	funcs["playtime"] = func(g booking.Game) string {
		if g.MinMinutes == g.MaxMinutes {
			return thaiMinutes(g.MinMinutes)
		}
		return thaiMinutes(g.MinMinutes) + " ถึง " + thaiMinutes(g.MaxMinutes)
	}
	funcs["players"] = func(g booking.Game) string {
		if g.MinPlayers == g.MaxPlayers {
			return fmt.Sprintf("%d คน", g.MinPlayers)
		}
		return fmt.Sprintf("%d ถึง %d คน", g.MinPlayers, g.MaxPlayers)
	}
	funcs["seq"] = func(n int) []int {
		s := make([]int, n)
		for i := range s {
			s[i] = i + 1
		}
		return s
	}
}

var levelThai = map[int]string{1: "ง่าย", 2: "ปานกลาง", 3: "ยาก"}

// thaiMinutes writes 90 as "1 ชม. 30 นาที".
func thaiMinutes(m int) string {
	h, mm := m/60, m%60
	switch {
	case h == 0:
		return fmt.Sprintf("%d นาที", mm)
	case mm == 0:
		return fmt.Sprintf("%d ชม.", h)
	default:
		return fmt.Sprintf("%d ชม. %d นาที", h, mm)
	}
}

// membership is the shop's monthly pass, shown on the home page. Members
// sign up at the counter; the website does not sell it yet.
var membership = struct {
	Price int64 // satang
	Perks []string
}{
	Price: 45000,
	Perks: []string{
		"มาเล่นได้ทุกวันตลอด 30 วัน ไม่ต้องจ่ายค่าโต๊ะรายชั่วโมงอีก",
		"จองโต๊ะล่วงหน้าได้ก่อนคนอื่น",
		"ลดราคาเครื่องดื่มและขนม 10%",
		"เข้าร่วมกิจกรรมเฉพาะสมาชิก เช่น คืนเล่นเกมใหม่",
	},
}

// gamesOf loads the games each booking in list reserved.
func (p *pages) gamesOf(r *http.Request, list []booking.Booking) map[int64][]booking.Game {
	ids := make([]int64, len(list))
	for i, b := range list {
		ids[i] = b.ID
	}
	m, _ := p.s.Bookings.GamesFor(r.Context(), ids)
	return m
}

// addGamePicker puts the game choices on the booking page, with how long
// the chosen games take next to the hours booked.
func (p *pages) addGamePicker(r *http.Request, sr search, v V) {
	all, _ := p.s.Bookings.Games(r.Context(), false)
	picked := map[int]bool{}
	for _, id := range sr.Games {
		picked[id] = true
	}
	var chosen []booking.Game
	for _, g := range all {
		if picked[g.ID] {
			chosen = append(chosen, g)
		}
	}
	need, most := booking.GameTime(chosen)
	booked := 0
	if h, err := strconv.ParseFloat(sr.Hours, 64); err == nil {
		booked = int(h * 60)
	}
	v["AllGames"], v["Picked"], v["Chosen"] = all, picked, chosen
	v["NeedMin"], v["NeedMax"], v["Booked"] = need, most, booked
	v["MaxGames"] = booking.MaxGamesPerBooking
	v["TooMany"] = len(chosen) > booking.MaxGamesPerBooking
	v["TimeShort"] = need > booked
	v["TimeTight"] = need <= booked && most > booked
	v["TimeLeft"] = booked - most
}

func (p *pages) gamesPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	all, err := p.s.Bookings.Games(r.Context(), false)
	v := V{"Title": "บอร์ดเกมในร้าน"}
	if err != nil {
		p.formError(w, r, "games", err, v)
		return
	}
	players, _ := strconv.Atoi(q.Get("players"))
	level, _ := strconv.Atoi(q.Get("level"))
	kind := strings.TrimSpace(q.Get("type"))
	var list []booking.Game
	seen, kinds := map[string]bool{}, []string{}
	for _, g := range all {
		for _, k := range strings.Fields(g.Category) {
			if !seen[k] {
				seen[k] = true
				kinds = append(kinds, k)
			}
		}
		if players > 0 && !g.Fits(players) || level > 0 && g.Difficulty != level ||
			kind != "" && !strings.Contains(g.Category, kind) {
			continue
		}
		list = append(list, g)
	}
	v["Games"], v["Total"], v["Kinds"] = list, len(all), kinds
	v["Players"], v["Level"], v["Kind"] = players, level, kind
	block := ""
	if r.Header.Get("HX-Request") == "true" && r.Header.Get("HX-Target") == "game-list" {
		block = "gamelist"
	}
	p.render(w, r, http.StatusOK, "games", block, v)
}

func (p *pages) gamePage(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	g, err := p.s.Bookings.Game(r.Context(), id)
	if err == nil && !g.Active {
		err = booking.ErrGameNotFound
	}
	if err != nil {
		p.render(w, r, http.StatusNotFound, "message", "", V{
			"Title": "ไม่พบเกมนี้", "Text": "เกมนี้อาจถูกเก็บออกจากชั้นแล้ว ลองดูเกมอื่นในหน้าบอร์ดเกมในร้าน",
		})
		return
	}
	p.render(w, r, http.StatusOK, "game", "", V{"Title": g.Title, "G": g, "Max": booking.MaxGamesPerBooking})
}

// ---- Staff: the game shelf ----

func (p *pages) adminGamesView(r *http.Request) V {
	list, _ := p.s.Bookings.Games(r.Context(), true)
	return V{"Title": "จัดการบอร์ดเกม", "Games": list}
}

func (p *pages) adminGames(w http.ResponseWriter, r *http.Request, _ auth.User) {
	v := p.adminGamesView(r)
	v["Form"] = booking.GameInput{Difficulty: 1, Active: true}
	if id, err := strconv.Atoi(r.URL.Query().Get("edit")); err == nil {
		if g, err := p.s.Bookings.Game(r.Context(), id); err == nil {
			v["EditID"] = id
			v["Form"] = booking.GameInput{Title: g.Title, Category: g.Category, Difficulty: g.Difficulty,
				MinPlayers: g.MinPlayers, MaxPlayers: g.MaxPlayers, MinMinutes: g.MinMinutes, MaxMinutes: g.MaxMinutes,
				Copies: g.Copies, Active: g.Active, Description: g.Description, Image: g.Image, ImageCredit: g.ImageCredit}
		}
	}
	p.render(w, r, http.StatusOK, "admin_games", "", v)
}

func (p *pages) adminSaveGame(w http.ResponseWriter, r *http.Request, u auth.User) {
	id := 0
	if r.PathValue("id") != "" {
		id, _ = pathID(r)
	}
	f := r.PostFormValue
	num := func(k string) int { n, _ := strconv.Atoi(strings.TrimSpace(f(k))); return n }
	in := booking.GameInput{
		Title: f("title"), Category: f("category"), Difficulty: num("difficulty"),
		MinPlayers: num("minPlayers"), MaxPlayers: num("maxPlayers"),
		MinMinutes: num("minMinutes"), MaxMinutes: num("maxMinutes"), Copies: num("copies"),
		Active: f("active") == "on", Description: f("description"), Image: f("image"), ImageCredit: f("imageCredit"),
	}
	// The short form on each row only turns a game on or off; keep the rest.
	if f("only") == "active" && id != 0 {
		g, err := p.s.Bookings.Game(r.Context(), id)
		if err != nil {
			p.formError(w, r, "admin_games", err, p.adminGamesView(r))
			return
		}
		in = booking.GameInput{Title: g.Title, Category: g.Category, Difficulty: g.Difficulty,
			MinPlayers: g.MinPlayers, MaxPlayers: g.MaxPlayers, MinMinutes: g.MinMinutes, MaxMinutes: g.MaxMinutes,
			Copies: g.Copies, Active: f("active") == "on", Description: g.Description, Image: g.Image, ImageCredit: g.ImageCredit}
	}
	if _, err := p.s.Bookings.SaveGame(r.Context(), u.ID, id, in); err != nil {
		v := p.adminGamesView(r)
		v["Form"], v["EditID"] = in, id
		p.formError(w, r, "admin_games", err, v)
		return
	}
	redirect(w, r, "/admin/games", "saved")
}

// adminExtend adds time to a booking from the staff day view.
func (p *pages) adminExtend(w http.ResponseWriter, r *http.Request, u auth.User) {
	id, _ := pathID(r)
	minutes, _ := strconv.Atoi(r.PostFormValue("minutes"))
	_, err := p.s.Bookings.Extend(r.Context(), u.ID, int64(id), time.Duration(minutes)*time.Minute)
	p.backToDay(w, r, err, "extended")
}
