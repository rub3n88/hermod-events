package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/rub3n88/hermod-events/internal/event"
)

// Record is an event with everything that happened to it.
type Record struct {
	event.Event
	Size       int
	Cleaned    bool // the content has been deleted
	Duplicates int
	Conflicts  int
	Replays    []int64 // events that repeat this one
	Deliveries []Delivery
}

// Delivery is the state of an event for one target.
type Delivery struct {
	Number    int64
	Target    string
	State     string
	Mark      string
	Detail    string
	NotBefore time.Time
	Expires   time.Time
	Attempts  []Attempt
}

// Attempt is one try. Finished is zero while it runs.
type Attempt struct {
	Started  time.Time
	Finished time.Time
	Outcome  string
	Detail   string
}

// ErrNoEvent means that there is no event with that number.
var ErrNoEvent = errors.New("there is no such event")

// Events returns the newest events, newest first, without their content. A state limits
// them to those with a delivery in that state; "unrouted", to those without deliveries.
func (s *Store) Events(ctx context.Context, state string, limit int) ([]Record, error) {
	numbers, err := s.numbers(ctx, `SELECT number FROM events e
		WHERE ?1 = '' OR EXISTS (SELECT 1 FROM deliveries WHERE event = e.number AND state = ?1)
			OR (?1 = 'unrouted' AND NOT EXISTS (SELECT 1 FROM deliveries WHERE event = e.number))
		ORDER BY number DESC LIMIT ?2`, state, limit)
	if err != nil {
		return nil, err
	}
	records := make([]Record, 0, len(numbers))
	for _, n := range numbers {
		r, err := s.Event(ctx, n)
		if errors.Is(err, ErrNoEvent) {
			continue // cleaned up meanwhile
		}
		if err != nil {
			return nil, err
		}
		r.Data = nil
		records = append(records, r)
	}
	return records, nil
}

func (s *Store) numbers(ctx context.Context, query string, args ...any) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var n int64
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Find returns the number of an event from its source and identifier.
func (s *Store) Find(ctx context.Context, source, id string) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx, "SELECT number FROM events WHERE source = ? AND id = ?", source, id).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNoEvent
	}
	return n, err
}

// Event returns one event with its deliveries and attempts.
func (s *Store) Event(ctx context.Context, number int64) (Record, error) {
	var r Record
	var when int64
	err := s.db.QueryRowContext(ctx, `SELECT e.size, e.data IS NULL, e.duplicates, e.conflicts, `+eventColumns+`
		FROM events e WHERE e.number = ?`, number).
		Scan(append([]any{&r.Size, &r.Cleaned, &r.Duplicates, &r.Conflicts}, scanEvent(&r.Event, &when)...)...)
	if errors.Is(err, sql.ErrNoRows) {
		return r, fmt.Errorf("%w: %d", ErrNoEvent, number)
	}
	if err != nil {
		return r, err
	}
	r.Time = time.UnixMilli(when)
	if r.Replays, err = s.numbers(ctx, "SELECT number FROM events WHERE replay_of = ? ORDER BY number", number); err != nil {
		return r, err
	}

	rows, err := s.db.QueryContext(ctx, `SELECT d.number, d.target, d.state, d.mark, d.detail, d.not_before, d.expires,
			a.started, a.finished, a.outcome, a.detail
		FROM deliveries d LEFT JOIN attempts a ON a.delivery = d.number
		WHERE d.event = ? ORDER BY d.number, a.number`, number)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		var d Delivery
		var notBefore, expires int64
		var started, finished sql.NullInt64
		var outcome, detail sql.NullString
		if err := rows.Scan(&d.Number, &d.Target, &d.State, &d.Mark, &d.Detail, &notBefore, &expires,
			&started, &finished, &outcome, &detail); err != nil {
			return r, err
		}
		if n := len(r.Deliveries); n == 0 || r.Deliveries[n-1].Number != d.Number {
			d.NotBefore, d.Expires = time.UnixMilli(notBefore), time.UnixMilli(expires)
			r.Deliveries = append(r.Deliveries, d)
		}
		if started.Valid {
			a := Attempt{Started: time.UnixMilli(started.Int64), Outcome: outcome.String, Detail: detail.String}
			if finished.Valid {
				a.Finished = time.UnixMilli(finished.Int64)
			}
			last := &r.Deliveries[len(r.Deliveries)-1]
			last.Attempts = append(last.Attempts, a)
		}
	}
	return r, rows.Err()
}

// Group counts deliveries of one target in one state. Events that match no rule are
// counted with an empty target and the state "unrouted".
type Group struct {
	Target, State string
	Count         int
}

// Summary counts deliveries by target and state. An uncertain or rejected one that has
// been replayed since is somebody's decision already, and is left out.
func (s *Store) Summary(ctx context.Context) ([]Group, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT target, state, count(*) FROM deliveries d
			JOIN events e ON e.number = d.event
			WHERE NOT (state IN ('uncertain', 'rejected', 'expired') AND EXISTS
				(SELECT 1 FROM events r JOIN deliveries rd ON rd.event = r.number
				 WHERE r.replay_of = coalesce(nullif(e.replay_of, 0), e.number)
					AND r.number > e.number AND rd.target = d.target))
			GROUP BY target, state
		UNION ALL
		SELECT '', 'unrouted', count(*) FROM events e
			WHERE NOT EXISTS (SELECT 1 FROM deliveries WHERE event = e.number)
				AND NOT EXISTS (SELECT 1 FROM events WHERE replay_of = e.number)
			HAVING count(*) > 0
		ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Group
	for rows.Next() {
		var g Group
		if err := rows.Scan(&g.Target, &g.State, &g.Count); err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// Check asks SQLite whether the file is sound.
func (s *Store) Check(ctx context.Context) error {
	var result string
	if err := s.db.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return errors.New(result)
	}
	return nil
}
