package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/rub3n88/hermod-events/internal/deliver"
	"github.com/rub3n88/hermod-events/internal/event"
	"github.com/rub3n88/hermod-events/internal/rules"
)

// An event and all its replays are a family: they carry the same content, and any of
// them may have made the target act.
const familyOf = "(number = ?1 OR replay_of = ?1)"

const replayMark = "+replay-"

// ErrCleaned means that no copy of the content is left.
var ErrCleaned = errors.New("the content of this event has already been deleted")

// Original returns the event that would be repeated for a number, which may be that of a
// replay. The content comes from any member of the family that still has it.
func (s *Store) Original(ctx context.Context, number int64) (event.Event, error) {
	r, err := s.Event(ctx, number)
	if err != nil {
		return event.Event{}, err
	}
	ev := r.Event
	if ev.ReplayOf != 0 {
		ev.Number, ev.ReplayOf = ev.ReplayOf, 0
		ev.ID = ev.ID[:strings.LastIndex(ev.ID, replayMark)]
	}
	err = s.db.QueryRowContext(ctx, "SELECT data FROM events WHERE "+familyOf+" AND data IS NOT NULL LIMIT 1", ev.Number).Scan(&ev.Data)
	if errors.Is(err, sql.ErrNoRows) {
		return ev, ErrCleaned
	}
	return ev, err
}

// HasContent reports whether an event can still be repeated: it has its content, or
// another member of its family does.
func (s *Store) HasContent(ctx context.Context, r Record) (bool, error) {
	if !r.Cleaned {
		return true, nil
	}
	original := r.Number
	if r.ReplayOf != 0 {
		original = r.ReplayOf
	}
	var kept bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM events WHERE "+familyOf+" AND data IS NOT NULL)", original).Scan(&kept)
	return kept, err
}

// Doubt is a delivery that has or may have reached a target already.
type Doubt struct {
	Event  int64
	Target string
	State  string
}

// DoubtsError means that a replay needs the consent of a person, who has to know these
// deliveries.
type DoubtsError struct{ Doubts []Doubt }

func (e *DoubtsError) Error() string { return "the event may have arrived already" }

// Replay stores a new event that repeats an original, and returns its number. It looks
// at the whole family and writes in one transaction, so two replays at once cannot
// ignore each other. It refuses if no content is left, or while any copy is on its way to one of the targets, and
// returns a DoubtsError if there is a doubt that is not among the accepted ones. With
// acceptAll, every doubt is.
func (s *Store) Replay(ctx context.Context, original event.Event, routes []rules.Route, accepted []Doubt, acceptAll bool) (int64, error) {
	var number int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		doubts, err := doubts(tx, original.Number, routes)
		if err != nil {
			return err
		}
		// A person may have taken a day to answer. What was cleaned meanwhile stays so.
		var kept bool
		if err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM events WHERE "+familyOf+" AND data IS NOT NULL)", original.Number).Scan(&kept); err != nil {
			return err
		}
		if !kept {
			return ErrCleaned
		}
		isNew := func(d Doubt) bool { return !slices.Contains(accepted, d) }
		if !acceptAll && slices.ContainsFunc(doubts, isNew) {
			return &DoubtsError{doubts}
		}
		again := original
		again.ID += replayMark + rand.Text()
		again.ReplayOf, again.Time = original.Number, s.now()
		number, err = insert(tx, again, routes)
		return err
	})
	return number, err
}

func doubts(tx *sql.Tx, original int64, routes []rules.Route) ([]Doubt, error) {
	rows, err := tx.Query(`SELECT event, target, state FROM deliveries
		WHERE event IN (SELECT number FROM events WHERE `+familyOf+`) ORDER BY number`, original)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Doubt
	for rows.Next() {
		var d Doubt
		if err := rows.Scan(&d.Event, &d.Target, &d.State); err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(routes, func(r rules.Route) bool { return r.Target == d.Target }) {
			continue
		}
		switch d.State {
		case Waiting, Sending:
			return nil, fmt.Errorf("event %d is still on its way to %s: there is nothing to repeat yet", d.Event, d.Target)
		case string(deliver.Accepted), string(deliver.Uncertain):
			out = append(out, d)
		}
	}
	return out, rows.Err()
}
