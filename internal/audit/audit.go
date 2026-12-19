// Package audit records who changed what, in the audit_logs table.
package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Write adds one entry inside tx, so the record and the change it describes
// are saved together or not at all. actorID 0 means the system did it, for
// example a hold that ran out. before and after are stored as JSON; either
// may be nil.
func Write(ctx context.Context, tx pgx.Tx, actorID int64, action, entity string, entityID int64, before, after any) error {
	var actor any
	if actorID != 0 {
		actor = actorID
	}
	b, err := toJSON(before)
	if err != nil {
		return err
	}
	a, err := toJSON(after)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO audit_logs (actor_id, action, entity, entity_id, before, after)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		actor, action, entity, entityID, b, a)
	if err != nil {
		return fmt.Errorf("write audit log %s: %w", action, err)
	}
	return nil
}

func toJSON(v any) ([]byte, error) {
	if v == nil {
		return nil, nil
	}
	return json.Marshal(v)
}

// Entry is one audit_logs row, with the actor's name when there is one.
type Entry struct {
	ID        int64           `json:"id"`
	ActorID   int64           `json:"actorId,omitempty"`
	ActorName string          `json:"actorName"`
	Action    string          `json:"action"`
	Entity    string          `json:"entity"`
	EntityID  int64           `json:"entityId"`
	Before    json.RawMessage `json:"before,omitempty"`
	After     json.RawMessage `json:"after,omitempty"`
	CreatedAt time.Time       `json:"createdAt"`
}

// Querier is a pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// Recent returns up to 200 entries, newest first. With entity set, only
// that entity's entries; with entityID too, only that one row's.
func Recent(ctx context.Context, q Querier, entity string, entityID int64) ([]Entry, error) {
	rows, err := q.Query(ctx, `
		SELECT a.id, COALESCE(a.actor_id, 0), COALESCE(u.display_name, 'ระบบ'), a.action, a.entity, a.entity_id,
		       a.before, a.after, a.created_at
		FROM audit_logs a LEFT JOIN users u ON u.id = a.actor_id
		WHERE ($1 = '' OR a.entity = $1) AND ($2 = 0 OR a.entity_id = $2)
		ORDER BY a.id DESC
		LIMIT 200`, entity, entityID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Entry, error) {
		var e Entry
		err := row.Scan(&e.ID, &e.ActorID, &e.ActorName, &e.Action, &e.Entity, &e.EntityID, &e.Before, &e.After, &e.CreatedAt)
		return e, err
	})
}
