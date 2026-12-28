package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/rub3n88/hermod-events/internal/alert"
)

// note writes down that some deliveries, which are about to get this state, need a person.
// It goes in the transaction that gives them the state, before it does.
func (s *Store) note(tx *sql.Tx, state string, now time.Time, where string, args ...any) error {
	if !s.Alerts {
		return nil
	}
	_, err := tx.Exec(`INSERT INTO alerts (event, source, target, state, time)
		SELECT d.event, e.source, d.target, ?, ? FROM deliveries d JOIN events e ON e.number = d.event
		WHERE `+where+" ORDER BY d.number", append([]any{state, now.UnixMilli()}, args...)...)
	return err
}

// Untold returns what the owner has not been told: all of it counted, and some listed.
func (s *Store) Untold(ctx context.Context, list int) (alert.Pending, error) {
	var p alert.Pending
	// What is noted from here on is for the next alert.
	err := s.db.QueryRowContext(ctx, "SELECT coalesce(max(number), 0) FROM alerts").Scan(&p.Last)
	if err != nil || p.Last == 0 {
		return p, err
	}
	// In alphabetical order backwards, the states go from more to less urgent: uncertain,
	// rejected, expired.
	rows, err := s.db.QueryContext(ctx, "SELECT state, count(*) FROM alerts WHERE number <= ? GROUP BY state ORDER BY state DESC", p.Last)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var c alert.Count
		if err := rows.Scan(&c.State, &c.Deliveries); err != nil {
			return p, err
		}
		p.Counts = append(p.Counts, c)
	}
	if err := rows.Err(); err != nil {
		return p, err
	}
	rows, err = s.db.QueryContext(ctx, `SELECT event, source, target, state, time FROM alerts
		WHERE number <= ? ORDER BY state DESC, number LIMIT ?`, p.Last, list)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		var i alert.Item
		var when int64
		if err := rows.Scan(&i.Event, &i.Source, &i.Target, &i.State, &when); err != nil {
			return p, err
		}
		i.When = time.UnixMilli(when)
		p.Items = append(p.Items, i)
	}
	return p, rows.Err()
}

// Told forgets what was noted up to a number, because the owner knows.
func (s *Store) Told(ctx context.Context, last int64) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM alerts WHERE number <= ?", last)
	return err
}

// DropOldAlerts gives up on what could not be told in 30 days.
func (s *Store) DropOldAlerts(ctx context.Context, now time.Time, say func(deliveries int)) error {
	return s.giveUp(ctx, say, "time <= ?", now.Add(-keepAlert).UnixMilli())
}

// CancelAlerts forgets everything, for an owner who no longer has an alert.
func (s *Store) CancelAlerts(ctx context.Context, say func(deliveries int)) error {
	return s.giveUp(ctx, say, "true")
}

// giveUp says how many there are, if any, and only then deletes them. A death in between
// makes it say so again, instead of losing them in silence.
func (s *Store) giveUp(ctx context.Context, say func(deliveries int), where string, args ...any) error {
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM alerts WHERE "+where, args...).Scan(&n); err != nil || n == 0 {
		return err
	}
	say(n)
	_, err := s.db.ExecContext(ctx, "DELETE FROM alerts WHERE "+where, args...)
	return err
}
