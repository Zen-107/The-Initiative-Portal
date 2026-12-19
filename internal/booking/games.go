package booking

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Zen-107/The-Initiative-Portal/internal/audit"
)

// MaxGamesPerBooking is how many games one booking may reserve.
const MaxGamesPerBooking = 3

// Game is one title in the shop's library.
type Game struct {
	ID          int    `json:"id"`
	Title       string `json:"title"`
	Category    string `json:"category"`
	Difficulty  int    `json:"difficulty"` // 1 easy, 2 medium, 3 hard
	MinPlayers  int    `json:"minPlayers"`
	MaxPlayers  int    `json:"maxPlayers"`
	MinMinutes  int    `json:"minMinutes"`
	MaxMinutes  int    `json:"maxMinutes"`
	Copies      int    `json:"copies"`
	Active      bool   `json:"active"`
	Description string `json:"description"`
	Image       string `json:"image,omitempty"`
	ImageCredit string `json:"imageCredit,omitempty"`
}

// Fits reports whether a party of n is within the game's player count.
func (g Game) Fits(n int) bool { return n >= g.MinPlayers && n <= g.MaxPlayers }

const selectGames = `
	SELECT g.id, g.title, g.category, g.difficulty, g.min_players, g.max_players,
	       g.min_minutes, g.max_minutes, g.copies, g.is_active, g.description, g.image, g.image_credit
	FROM games g`

func scanGame(row pgx.CollectableRow) (Game, error) {
	var g Game
	err := row.Scan(&g.ID, &g.Title, &g.Category, &g.Difficulty, &g.MinPlayers, &g.MaxPlayers,
		&g.MinMinutes, &g.MaxMinutes, &g.Copies, &g.Active, &g.Description, &g.Image, &g.ImageCredit)
	return g, err
}

// Games lists the library by title. all includes games taken off the shelf.
func (s *PostgresStore) Games(ctx context.Context, all bool) ([]Game, error) {
	rows, err := s.pool.Query(ctx, selectGames+` WHERE $1 OR g.is_active ORDER BY lower(g.title)`, all)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, scanGame)
	if list == nil {
		list = []Game{}
	}
	return list, err
}

// ErrGameNotFound means there is no game with that id.
var ErrGameNotFound = errors.New("game not found")

func (s *PostgresStore) Game(ctx context.Context, id int) (Game, error) {
	rows, err := s.pool.Query(ctx, selectGames+` WHERE g.id = $1`, id)
	if err != nil {
		return Game{}, err
	}
	g, err := pgx.CollectExactlyOneRow(rows, scanGame)
	if errors.Is(err, pgx.ErrNoRows) {
		return Game{}, ErrGameNotFound
	}
	return g, err
}

// GameTime adds up how long the chosen games take: the shortest and the
// longest total play time, in minutes.
func GameTime(games []Game) (min, max int) {
	for _, g := range games {
		min += g.MinMinutes
		max += g.MaxMinutes
	}
	return min, max
}

// GamesFor returns the games each booking reserved, keyed by booking id.
func (s *PostgresStore) GamesFor(ctx context.Context, bookingIDs []int64) (map[int64][]Game, error) {
	out := map[int64][]Game{}
	if len(bookingIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, `
		SELECT bg.booking_id, g.id, g.title, g.category, g.difficulty, g.min_players, g.max_players,
		       g.min_minutes, g.max_minutes, g.copies, g.is_active, g.description, g.image, g.image_credit
		FROM booking_games bg JOIN games g ON g.id = bg.game_id
		WHERE bg.booking_id = ANY($1)
		ORDER BY lower(g.title)`, bookingIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var g Game
		if err := rows.Scan(&id, &g.ID, &g.Title, &g.Category, &g.Difficulty, &g.MinPlayers, &g.MaxPlayers,
			&g.MinMinutes, &g.MaxMinutes, &g.Copies, &g.Active, &g.Description, &g.Image, &g.ImageCredit); err != nil {
			return nil, err
		}
		out[id] = append(out[id], g)
	}
	return out, rows.Err()
}

// activeBooking is the SQL condition for a booking that still holds its
// table and games: the statuses of the overlap constraint, minus payment
// holds that have run out but are not marked expired yet.
const activeBooking = `b.status IN ('pending_payment', 'confirmed', 'checked_in')
	AND (b.status <> 'pending_payment' OR b.hold_expires_at > now())`

// reserveGames checks the chosen games inside the booking's transaction
// and returns them. It locks the game rows (in id order, so two bookings
// never wait on each other) and counts the boxes in use, so two people
// cannot take the last box at the same time. except is a booking to leave
// out of the count: the one being extended.
func reserveGames(ctx context.Context, tx pgx.Tx, ids []int, start, end time.Time, booked time.Duration, except int64) ([]Game, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ids = slices.Clone(ids)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) > MaxGamesPerBooking {
		return nil, &RuleError{
			Msg: fmt.Sprintf("choose at most %d games per booking", MaxGamesPerBooking),
			Th:  fmt.Sprintf("เลือกเกมได้ไม่เกิน %d เกมต่อการจอง", MaxGamesPerBooking),
		}
	}
	rows, err := tx.Query(ctx, selectGames+` WHERE g.id = ANY($1) AND g.is_active ORDER BY g.id FOR NO KEY UPDATE`, ids)
	if err != nil {
		return nil, err
	}
	games, err := pgx.CollectRows(rows, scanGame)
	if err != nil {
		return nil, fmt.Errorf("lock games: %w", err)
	}
	if len(games) != len(ids) {
		return nil, ErrGameNotFound
	}

	// The games must fit in the time booked. Their shortest play times are
	// the least the party needs; if even that is longer than the booking,
	// they cannot all be played.
	if need, _ := GameTime(games); time.Duration(need)*time.Minute > booked {
		return nil, &RuleError{
			Msg: fmt.Sprintf("the chosen games need at least %d minutes but the booking is %d minutes", need, int(booked.Minutes())),
			Th: fmt.Sprintf("เกมที่เลือกใช้เวลาเล่นรวมอย่างน้อย %s แต่จองโต๊ะไว้ %s เพิ่มชั่วโมงหรือเลือกเกมน้อยลง",
				thaiDuration(need), thaiDuration(int(booked.Minutes()))),
		}
	}

	for _, g := range games {
		var inUse int
		err := tx.QueryRow(ctx, `
			SELECT count(*) FROM booking_games bg JOIN bookings b ON b.id = bg.booking_id
			WHERE bg.game_id = $1 AND b.id <> $4 AND b.period && tstzrange($2, $3, '[)') AND `+activeBooking,
			g.ID, start, end, except).Scan(&inUse)
		if err != nil {
			return nil, fmt.Errorf("count boxes of game %d: %w", g.ID, err)
		}
		if inUse >= g.Copies {
			return nil, &RuleError{
				Msg: fmt.Sprintf("every copy of %s is booked at that time", g.Title),
				Th:  fmt.Sprintf("เกม %s ถูกจองครบทุกกล่องในช่วงเวลานี้แล้ว ลองเกมอื่นหรือเปลี่ยนเวลา", g.Title),
			}
		}
	}
	return games, nil
}

// thaiDuration writes minutes the way people say it: 90 is "1 ชม. 30 นาที".
func thaiDuration(minutes int) string {
	h, m := minutes/60, minutes%60
	switch {
	case h == 0:
		return fmt.Sprintf("%d นาที", m)
	case m == 0:
		return fmt.Sprintf("%d ชม.", h)
	default:
		return fmt.Sprintf("%d ชม. %d นาที", h, m)
	}
}

// GameInput is what staff type when adding or changing a game.
type GameInput struct {
	Title       string `json:"title"`
	Category    string `json:"category"`
	Difficulty  int    `json:"difficulty"`
	MinPlayers  int    `json:"minPlayers"`
	MaxPlayers  int    `json:"maxPlayers"`
	MinMinutes  int    `json:"minMinutes"`
	MaxMinutes  int    `json:"maxMinutes"`
	Copies      int    `json:"copies"`
	Active      bool   `json:"active"`
	Description string `json:"description"`
	Image       string `json:"image"`
	ImageCredit string `json:"imageCredit"`
}

func (in GameInput) check() (GameInput, error) {
	in.Title = strings.TrimSpace(in.Title)
	in.Category = strings.TrimSpace(in.Category)
	in.Description = strings.TrimSpace(in.Description)
	in.ImageCredit = strings.TrimSpace(in.ImageCredit)
	in.Image = strings.TrimSpace(in.Image)
	switch {
	case in.Title == "" || len([]rune(in.Title)) > 100:
		return in, &RuleError{Msg: "game title must be 1 to 100 characters", Th: "ชื่อเกมต้องมี 1 ถึง 100 ตัวอักษร"}
	case in.Difficulty < 1 || in.Difficulty > 3:
		return in, &RuleError{Msg: "difficulty must be 1, 2 or 3", Th: "เลือกระดับความยาก ง่าย กลาง หรือยาก"}
	case in.MinPlayers < 1 || in.MaxPlayers < in.MinPlayers || in.MaxPlayers > 30:
		return in, &RuleError{Msg: "players must be at least 1, and max must not be below min (30 at most)",
			Th: "จำนวนผู้เล่นต้องอย่างน้อย 1 คน และจำนวนมากสุดต้องไม่น้อยกว่าน้อยสุด (ไม่เกิน 30)"}
	case in.MinMinutes < 5 || in.MaxMinutes < in.MinMinutes || in.MaxMinutes > 600:
		return in, &RuleError{Msg: "play time must be 5 to 600 minutes, and max must not be below min",
			Th: "เวลาเล่นต้องอยู่ระหว่าง 5 ถึง 600 นาที และเวลามากสุดต้องไม่น้อยกว่าน้อยสุด"}
	case in.Copies < 0 || in.Copies > 50:
		return in, &RuleError{Msg: "copies must be 0 to 50", Th: "จำนวนกล่องต้องอยู่ระหว่าง 0 ถึง 50"}
	case len([]rune(in.Description)) > 1000 || len([]rune(in.Category)) > 50 || len([]rune(in.ImageCredit)) > 200:
		return in, &RuleError{Msg: "description, category or credit is too long", Th: "คำอธิบาย ประเภท หรือเครดิตรูปยาวเกินไป"}
	}
	// The image is a file name in web/static/games chosen by staff; keep it
	// to a plain name so it can never point outside that folder.
	if in.Image != "" && (strings.ContainsAny(in.Image, `/\`) || strings.Contains(in.Image, "..")) {
		return in, &RuleError{Msg: "image must be a plain file name", Th: "ชื่อไฟล์รูปต้องเป็นชื่อไฟล์อย่างเดียว"}
	}
	return in, nil
}

// SaveGame adds a game (id 0) or changes one, and records who did it.
func (s *PostgresStore) SaveGame(ctx context.Context, actorID int64, id int, in GameInput) (Game, error) {
	in, err := in.check()
	if err != nil {
		return Game{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Game{}, err
	}
	defer tx.Rollback(ctx)

	var before any
	if id != 0 {
		rows, err := tx.Query(ctx, selectGames+` WHERE g.id = $1 FOR UPDATE`, id)
		if err != nil {
			return Game{}, err
		}
		old, err := pgx.CollectExactlyOneRow(rows, scanGame)
		if errors.Is(err, pgx.ErrNoRows) {
			return Game{}, ErrGameNotFound
		}
		if err != nil {
			return Game{}, err
		}
		before = old
	}
	args := []any{in.Title, in.Category, in.Difficulty, in.MinPlayers, in.MaxPlayers, in.MinMinutes, in.MaxMinutes,
		in.Copies, in.Active, in.Description, in.Image, in.ImageCredit}
	if id == 0 {
		err = tx.QueryRow(ctx, `
			INSERT INTO games (title, category, difficulty, min_players, max_players, min_minutes, max_minutes,
			                   copies, is_active, description, image, image_credit)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING id`, args...).Scan(&id)
	} else {
		_, err = tx.Exec(ctx, `
			UPDATE games SET title = $1, category = $2, difficulty = $3, min_players = $4, max_players = $5,
			       min_minutes = $6, max_minutes = $7, copies = $8, is_active = $9, description = $10,
			       image = $11, image_credit = $12, updated_at = now()
			WHERE id = $13`, append(args, id)...)
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return Game{}, &RuleError{Msg: "another game already has this title", Th: "มีเกมชื่อนี้อยู่แล้ว"}
	}
	if err != nil {
		return Game{}, fmt.Errorf("save game: %w", err)
	}
	action := "game.update"
	if before == nil {
		action = "game.create"
	}
	if err := audit.Write(ctx, tx, actorID, action, "game", int64(id), before, in); err != nil {
		return Game{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Game{}, err
	}
	return s.Game(ctx, id)
}
