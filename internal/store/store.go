// Package store keeps events and deliveries in one SQLite file. Everything it says it
// has written survives a crash and a power cut.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // the driver, in pure Go

	"github.com/rub3n88/hermod-events/internal/alert"
	"github.com/rub3n88/hermod-events/internal/crash"
	"github.com/rub3n88/hermod-events/internal/deliver"
	"github.com/rub3n88/hermod-events/internal/event"
	"github.com/rub3n88/hermod-events/internal/receive"
	"github.com/rub3n88/hermod-events/internal/rules"
)

const (
	keepDelivered = 24 * time.Hour      // content of an event that every target got or skipped
	keepOther     = 7 * 24 * time.Hour  // content of an event that needs a look
	keepRecord    = 30 * 24 * time.Hour // the event without content, to spot duplicates
	keepAlert     = 30 * 24 * time.Hour // what the owner could not be told, since it was noted
)

// States of a delivery that are not an outcome of an attempt.
const (
	Waiting = string(deliver.NotNow)
	Sending = "sending"
	Expired = "expired"
	// Unrouted is not stored: it is an event with no deliveries.
	Unrouted = "unrouted"
)

// alertsTable holds what the owner has not been told yet. It repeats what an alert says,
// instead of pointing to the event, so that an alert that waits keeps no event alive: the
// record of an event also decides which later ones are duplicates.
const alertsTable = `
CREATE TABLE alerts (
	number INTEGER PRIMARY KEY AUTOINCREMENT,  -- in the order they were noted
	event  INTEGER NOT NULL,                   -- it may have been deleted already
	source TEXT NOT NULL,
	target TEXT NOT NULL,
	state  TEXT NOT NULL,
	time   INTEGER NOT NULL                    -- when it was noted
);
`

const schema = alertsTable + `
CREATE TABLE events (
	number       INTEGER PRIMARY KEY AUTOINCREMENT,
	source       TEXT NOT NULL,
	id           TEXT NOT NULL,
	id_generated INTEGER NOT NULL,
	type         TEXT NOT NULL,
	time         INTEGER NOT NULL,             -- all times are Unix milliseconds
	content_type TEXT NOT NULL,
	verified     INTEGER NOT NULL,
	data         BLOB,                         -- NULL once it has been cleaned up
	size         INTEGER NOT NULL,
	sha256       BLOB NOT NULL,
	replay_of    INTEGER NOT NULL DEFAULT 0,
	duplicates   INTEGER NOT NULL DEFAULT 0,
	conflicts    INTEGER NOT NULL DEFAULT 0,   -- duplicates whose content was different
	UNIQUE (source, id)
);
CREATE TABLE deliveries (
	number     INTEGER PRIMARY KEY AUTOINCREMENT,
	event      INTEGER NOT NULL REFERENCES events (number) ON DELETE CASCADE,
	target     TEXT NOT NULL,
	state      TEXT NOT NULL,                  -- waiting, sending, delivered, skipped, rejected, uncertain, expired
	mark       TEXT NOT NULL,
	attempts   INTEGER NOT NULL DEFAULT 0,
	not_before INTEGER NOT NULL DEFAULT 0,
	expires    INTEGER NOT NULL,
	detail     TEXT NOT NULL DEFAULT '',
	updated    INTEGER NOT NULL,
	UNIQUE (event, target)
);
CREATE INDEX deliveries_queue ON deliveries (target, state, number);
CREATE TABLE attempts (
	number   INTEGER PRIMARY KEY AUTOINCREMENT,
	delivery INTEGER NOT NULL REFERENCES deliveries (number) ON DELETE CASCADE,
	target   TEXT NOT NULL,
	started  INTEGER NOT NULL,
	finished INTEGER,
	outcome  TEXT NOT NULL,
	detail   TEXT NOT NULL DEFAULT '',
	launched INTEGER NOT NULL DEFAULT 1        -- 0 if it certainly started nothing
);
CREATE INDEX attempts_recent ON attempts (target, started);
CREATE INDEX attempts_delivery ON attempts (delivery);
PRAGMA user_version = 3;
`

// upgrade1 brings a database of version 1 to version 2.
const upgrade1 = `
ALTER TABLE attempts ADD COLUMN launched INTEGER NOT NULL DEFAULT 1;
PRAGMA user_version = 2;
`

// upgrade2 brings a database of version 2 to version 3. What had already failed is not
// told now: the owner would get all of it at once.
const upgrade2 = alertsTable + `
PRAGMA user_version = 3;
`

// Store is the database. Several processes may have it open at once.
type Store struct {
	// Alerts makes it note, in the same transaction as the result, what the owner has to be
	// told. Set it before delivering. Without it nothing is noted, so that an owner who adds
	// an alert later does not get all the past at once.
	Alerts bool

	db  *sql.DB
	now func() time.Time // for tests
}

var (
	_ receive.Inbox   = (*Store)(nil)
	_ deliver.Mailbox = (*Store)(nil)
	_ deliver.Journal = (*Store)(nil)
	_ alert.Box       = (*Store)(nil)
)

// Open opens the database, and creates it if needed.
func Open(path string) (*Store, error) {
	// In a file: address, a relative path would be taken for the name of a host.
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	// Created here so that only the owner can read it; SQLite gives its companion files
	// the same permissions.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	options := url.Values{
		"_txlock": {"immediate"},
		"_pragma": {
			"busy_timeout(5000)",
			"journal_mode(WAL)",
			// FULL writes to disk on every commit; without it, a power cut could undo an
			// event already acknowledged. On macOS that also needs fullfsync.
			"synchronous(FULL)", "fullfsync(1)", "checkpoint_fullfsync(1)",
			"foreign_keys(1)", "secure_delete(1)",
		},
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path, RawQuery: options.Encode()}).String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, now: time.Now}
	if err := s.migrate(); err != nil {
		return nil, errors.Join(fmt.Errorf("%s: %w", path, err), db.Close())
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	return s.tx(context.Background(), func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		switch version {
		case 0:
			_, err := tx.Exec(schema)
			return err
		case 1:
			_, err := tx.Exec(upgrade1 + upgrade2)
			return err
		case 2:
			_, err := tx.Exec(upgrade2)
			return err
		case 3:
			return nil
		}
		return fmt.Errorf("made by a newer Hermod (version %d)", version)
	})
}

func (s *Store) tx(ctx context.Context, do func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := do(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Accept stores an event and one delivery for each route, all or nothing.
func (s *Store) Accept(ctx context.Context, ev event.Event, routes []rules.Route) (receive.Receipt, error) {
	var receipt receive.Receipt
	digest := sha256.Sum256(ev.Data)
	err := s.tx(ctx, func(tx *sql.Tx) error {
		receipt = receive.Receipt{}
		var known []byte
		err := tx.QueryRow("SELECT number, sha256 FROM events WHERE source = ? AND id = ?", ev.Source, ev.ID).
			Scan(&receipt.Number, &known)
		if err == nil {
			receipt.Duplicate = true
			receipt.Conflict = string(known) != string(digest[:])
			_, err := tx.Exec("UPDATE events SET duplicates = duplicates + 1, conflicts = conflicts + ? WHERE number = ?",
				receipt.Conflict, receipt.Number)
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		receipt.Number, err = insert(tx, ev, routes)
		return err
	})
	return receipt, err
}

// insert writes a new event and its deliveries.
func insert(tx *sql.Tx, ev event.Event, routes []rules.Route) (int64, error) {
	data := ev.Data
	if data == nil {
		data = []byte{} // an empty body is not a missing one
	}
	digest := sha256.Sum256(data)
	result, err := tx.Exec(`INSERT INTO events
			(source, id, id_generated, type, time, content_type, verified, data, size, sha256, replay_of)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.Source, ev.ID, ev.IDGenerated, ev.Type, ev.Time.UnixMilli(), ev.ContentType, ev.Verified,
		data, len(data), digest[:], ev.ReplayOf)
	if err != nil {
		return 0, err
	}
	number, err := result.LastInsertId()
	if err != nil {
		return 0, err
	}
	for _, r := range routes {
		if _, err := tx.Exec("INSERT INTO deliveries (event, target, state, mark, expires, updated) VALUES (?, ?, ?, ?, ?, ?)",
			number, r.Target, Waiting, rand.Text(), ev.Time.Add(r.Expires).UnixMilli(), ev.Time.UnixMilli()); err != nil {
			return 0, err
		}
	}
	crash.At("storing")
	return number, nil
}

const eventColumns = `e.number, e.source, e.id, e.id_generated, e.type, e.time, e.content_type, e.verified, e.data, e.replay_of`

func scanEvent(ev *event.Event, ms *int64) []any {
	return []any{&ev.Number, &ev.Source, &ev.ID, &ev.IDGenerated, &ev.Type, ms, &ev.ContentType, &ev.Verified, &ev.Data, &ev.ReplayOf}
}

// Next returns the oldest delivery waiting for a target that has not expired.
func (s *Store) Next(ctx context.Context, target string, now time.Time) (*deliver.Item, error) {
	var item deliver.Item
	var when, notBefore int64
	err := s.db.QueryRowContext(ctx, `SELECT d.number, d.mark, d.attempts, d.not_before, `+eventColumns+`
		FROM deliveries d JOIN events e ON e.number = d.event
		WHERE d.target = ? AND d.state = ? AND d.expires > ?
		ORDER BY d.number LIMIT 1`, target, Waiting, now.UnixMilli()).
		Scan(append([]any{&item.Delivery, &item.Mark, &item.Attempts, &notBefore}, scanEvent(&item.Event, &when)...)...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	item.Event.Time, item.NotBefore = time.UnixMilli(when), time.UnixMilli(notBefore)
	return &item, nil
}

// Begin records that an attempt starts, unless the delivery has expired. The time is
// read once the database is ours: getting there may have taken a while.
func (s *Store) Begin(ctx context.Context, delivery int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		now := s.now()
		result, err := tx.Exec("UPDATE deliveries SET state = ?, attempts = attempts + 1, detail = '', updated = ? WHERE number = ? AND state = ? AND expires > ?",
			Sending, now.UnixMilli(), delivery, Waiting, now.UnixMilli())
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return deliver.ErrNotWaiting
		}
		_, err = tx.Exec("INSERT INTO attempts (delivery, target, started, outcome) SELECT number, target, ?, ? FROM deliveries WHERE number = ?",
			now.UnixMilli(), Sending, delivery)
		return err
	})
}

// Finish records how an attempt ended.
func (s *Store) Finish(ctx context.Context, delivery int64, r deliver.Result, now, retryAt time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE attempts SET finished = ?, outcome = ?, detail = ?, launched = ? WHERE delivery = ? AND outcome = ?",
			now.UnixMilli(), string(r.Outcome), r.Detail, !r.NotLaunched, delivery, Sending); err != nil {
			return err
		}
		if r.Outcome == deliver.Uncertain || r.Outcome == deliver.Rejected {
			if err := s.note(tx, string(r.Outcome), now, "d.number = ? AND d.state = ?", delivery, Sending); err != nil {
				return err
			}
		}
		_, err := tx.Exec("UPDATE deliveries SET state = ?, detail = ?, not_before = ?, updated = ? WHERE number = ? AND state = ?",
			string(r.Outcome), r.Detail, retryAt.UnixMilli(), now.UnixMilli(), delivery, Sending)
		return err
	})
}

// Filtered records that the filter did not let a delivery begin, unless it has expired:
// then the owner has to be told. As in Begin, the time is read once the database is ours.
// It is written as one attempt, begun and finished at once, that launched nothing.
func (s *Store) Filtered(ctx context.Context, delivery int64, r deliver.Result, retryAt time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		now := s.now()
		result, err := tx.Exec("UPDATE deliveries SET state = ?, attempts = attempts + 1, detail = ?, not_before = ?, updated = ? WHERE number = ? AND state = ? AND expires > ?",
			string(r.Outcome), r.Detail, retryAt.UnixMilli(), now.UnixMilli(), delivery, Waiting, now.UnixMilli())
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return deliver.ErrNotWaiting
		}
		_, err = tx.Exec(`INSERT INTO attempts (delivery, target, started, finished, outcome, detail, launched)
			SELECT number, target, ?, ?, ?, ?, 0 FROM deliveries WHERE number = ?`,
			now.UnixMilli(), now.UnixMilli(), string(r.Outcome), r.Detail, delivery)
		return err
	})
}

// Launches returns when each attempt started, without those that launched nothing.
func (s *Store) Launches(ctx context.Context, target string, since time.Time) ([]time.Time, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT started FROM attempts WHERE target = ? AND started > ? AND launched ORDER BY started",
		target, since.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var times []time.Time
	for rows.Next() {
		var ms int64
		if err := rows.Scan(&ms); err != nil {
			return nil, err
		}
		times = append(times, time.UnixMilli(ms))
	}
	return times, rows.Err()
}

// Lost is a delivery that stopped without reaching its target for certain.
type Lost struct {
	Event  int64
	Target string
}

// Recover marks as uncertain every delivery that had begun and has no result. Call it
// only when no other process can be delivering.
func (s *Store) Recover(ctx context.Context, now time.Time) ([]Lost, error) {
	const detail = "Hermod stopped while delivering"
	var lost []Lost
	err := s.tx(ctx, func(tx *sql.Tx) (err error) {
		if lost, err = s.settle(tx, "state = ?", []any{Sending}, string(deliver.Uncertain), detail, now); err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE attempts SET finished = ?, outcome = ?, detail = ? WHERE outcome = ?",
			now.UnixMilli(), string(deliver.Uncertain), detail, Sending)
		return err
	})
	return lost, err
}

// Sweep sets aside what has waited too long and deletes old content. It returns what
// expired, so that somebody is told.
func (s *Store) Sweep(ctx context.Context, now time.Time) ([]Lost, error) {
	var expired []Lost
	err := s.tx(ctx, func(tx *sql.Tx) (err error) {
		if expired, err = s.settle(tx, "state = ? AND expires <= ?", []any{Waiting, now.UnixMilli()}, Expired,
			"it waited too long", now); err != nil {
			return err
		}
		// Content goes a day after every target got or skipped it, or a week after the last news
		// when there is something to look at. Nothing pending loses its content.
		if _, err = tx.Exec(`UPDATE events SET data = NULL WHERE data IS NOT NULL
			AND NOT EXISTS (SELECT 1 FROM deliveries WHERE event = events.number AND state IN (?, ?))
			AND max(time, coalesce((SELECT max(updated) FROM deliveries WHERE event = events.number), 0)) <=
				CASE WHEN EXISTS (SELECT 1 FROM deliveries WHERE event = events.number)
					AND NOT EXISTS (SELECT 1 FROM deliveries WHERE event = events.number AND state NOT IN (?, ?))
				THEN ? ELSE ? END`,
			Waiting, Sending, string(deliver.Accepted), string(deliver.Skipped),
			now.Add(-keepDelivered).UnixMilli(), now.Add(-keepOther).UnixMilli()); err != nil {
			return err
		}
		_, err = tx.Exec("DELETE FROM events WHERE data IS NULL AND time <= ?", now.Add(-keepRecord).UnixMilli())
		return err
	})
	return expired, err
}

// settle ends deliveries that nobody is going to try again: a person has to know.
func (s *Store) settle(tx *sql.Tx, where string, args []any, state, detail string, now time.Time) ([]Lost, error) {
	if err := s.note(tx, state, now, where, args...); err != nil {
		return nil, err
	}
	rows, err := tx.Query("UPDATE deliveries SET state = ?, detail = ?, updated = ? WHERE "+where+" RETURNING event, target",
		append([]any{state, detail, now.UnixMilli()}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Lost
	for rows.Next() {
		var l Lost
		if err := rows.Scan(&l.Event, &l.Target); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}
