package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rub3n88/hermod-events/internal/alert"
	"github.com/rub3n88/hermod-events/internal/deliver"
	"github.com/rub3n88/hermod-events/internal/event"
	"github.com/rub3n88/hermod-events/internal/rules"
)

var start = time.UnixMilli(1_800_000_000_000)

func open(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "with space ?&#%.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	s.now = func() time.Time { return start }
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("database file: %v, %v", info, err)
	}
	return s
}

func accept(t *testing.T, s *Store, id, data string, targets ...string) int64 {
	t.Helper()
	var routes []rules.Route
	for _, name := range targets {
		routes = append(routes, rules.Route{Target: name, Expires: time.Hour})
	}
	r, err := s.Accept(t.Context(), event.Event{Source: "shop", ID: id, Time: start, Data: []byte(data)}, routes)
	if err != nil {
		t.Fatal(err)
	}
	return r.Number
}

func try(t *testing.T, s *Store, target string, o deliver.Outcome) {
	t.Helper()
	item, err := s.Next(t.Context(), target, start)
	if err != nil || item == nil {
		t.Fatal(item, err)
	}
	if err := s.Begin(t.Context(), item.Delivery); err != nil {
		t.Fatal(err)
	}
	if o != "" {
		if err := s.Finish(t.Context(), item.Delivery, deliver.Result{Outcome: o}, start, start); err != nil {
			t.Fatal(err)
		}
	}
}

func state(t *testing.T, s *Store, number int64) string {
	t.Helper()
	r, err := s.Event(t.Context(), number)
	if err != nil {
		t.Fatal(err)
	}
	return r.Deliveries[0].State
}

func TestPragmas(t *testing.T) {
	s := open(t)
	for name, want := range map[string]string{"journal_mode": "wal", "synchronous": "2", "foreign_keys": "1", "fullfsync": "1"} {
		var got string
		if err := s.db.QueryRow("PRAGMA " + name).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %q, %v", name, got, err)
		}
	}
}

func TestDuplicates(t *testing.T) {
	s := open(t)
	n := accept(t, s, "1", "a", "x")
	if again := accept(t, s, "1", "a", "x"); again != n {
		t.Errorf("number %d, want %d", again, n)
	}
	accept(t, s, "1", "b", "x")
	r, err := s.Event(t.Context(), n)
	if err != nil || r.Duplicates != 2 || r.Conflicts != 1 || len(r.Deliveries) != 1 || string(r.Data) != "a" {
		t.Errorf("got %+v, %v", r, err)
	}
}

func TestQueue(t *testing.T) {
	s := open(t)
	first, second := accept(t, s, "1", "", "x", "y"), accept(t, s, "2", "", "x")
	try(t, s, "x", deliver.NotNow)
	try(t, s, "x", deliver.Rejected) // the first one again: it keeps its place
	try(t, s, "x", deliver.Accepted)
	if a, b := state(t, s, first), state(t, s, second); a != "rejected" || b != "delivered" {
		t.Errorf("states %s and %s", a, b)
	}
	if item, _ := s.Next(t.Context(), "x", start); item != nil {
		t.Errorf("x still has %+v", item)
	}
	if item, _ := s.Next(t.Context(), "y", start); item == nil {
		t.Error("the copy for y is gone")
	}
	if times, err := s.Launches(t.Context(), "x", start.Add(-time.Hour)); len(times) != 3 {
		t.Errorf("launches %v, %v: every attempt counts, whatever came of it", times, err)
	}
}

func TestNotLaunchedDoesNotCount(t *testing.T) {
	s := open(t)
	accept(t, s, "1", "", "x")
	for _, o := range []deliver.Outcome{deliver.NotNow, deliver.Rejected} {
		item, err := s.Next(t.Context(), "x", start)
		if err != nil || item == nil {
			t.Fatal(item, err)
		}
		if err := s.Begin(t.Context(), item.Delivery); err != nil {
			t.Fatal(err)
		}
		if err := s.Finish(t.Context(), item.Delivery, deliver.Result{Outcome: o, NotLaunched: true}, start, start); err != nil {
			t.Fatal(err)
		}
	}
	if times, err := s.Launches(t.Context(), "x", start.Add(-time.Hour)); len(times) != 0 {
		t.Errorf("launches %v, %v", times, err)
	}
}

// What the filter stops is recorded in one step, uses up no launches, and never looks
// like a delivery cut off halfway.
func TestFiltered(t *testing.T) {
	s := open(t)
	n := accept(t, s, "1", "", "x")
	filtered := func(o deliver.Outcome, retryAt time.Time) error {
		return s.Filtered(t.Context(), 1, deliver.Result{Outcome: o, Detail: "why"}, retryAt)
	}
	if err := filtered(deliver.NotNow, start.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	item, err := s.Next(t.Context(), "x", start)
	if err != nil || item == nil || item.Attempts != 1 || !item.NotBefore.Equal(start.Add(time.Minute)) {
		t.Fatalf("it must wait: %+v, %v", item, err)
	}
	if err := filtered(deliver.Skipped, start); err != nil {
		t.Fatal(err)
	}
	if err := filtered(deliver.NotNow, start); !errors.Is(err, deliver.ErrNotWaiting) {
		t.Errorf("a skipped event came back: %v", err)
	}
	if lost, err := s.Recover(t.Context(), start); err != nil || len(lost) != 0 {
		t.Errorf("uncertain: %v, %v", lost, err)
	}
	r, err := s.Event(t.Context(), n)
	if err != nil {
		t.Fatal(err)
	}
	if d := r.Deliveries[0]; d.State != "skipped" || len(d.Attempts) != 2 || d.Attempts[0].Outcome != Waiting ||
		d.Attempts[1].Outcome != "skipped" || d.Attempts[1].Detail != "why" || d.Attempts[1].Finished.IsZero() {
		t.Errorf("got %+v", d)
	}
	if times, err := s.Launches(t.Context(), "x", start.Add(-time.Hour)); len(times) != 0 {
		t.Errorf("launches %v, %v", times, err)
	}
}

// hold keeps the database busy, as another process could, until release is called.
func hold(t *testing.T, s *Store) (release func()) {
	t.Helper()
	var path string
	if err := s.db.QueryRow("SELECT file FROM pragma_database_list").Scan(&path); err != nil {
		t.Fatal(err)
	}
	other, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	tx, err := other.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	return func() { _ = tx.Rollback() }
}

// An event that expires while the filter decides, or while its answer waits for the
// database, has expired: the owner is told, and the content is kept for a week.
func TestFilteredTooLate(t *testing.T) {
	for _, o := range []deliver.Outcome{deliver.Skipped, deliver.NotNow} {
		for _, busy := range []bool{false, true} {
			s := open(t)
			n := accept(t, s, "1", "secret", "x")
			var late atomic.Bool
			s.now = func() time.Time {
				if late.Load() {
					return start.Add(time.Hour)
				}
				return start
			}
			done := make(chan error, 1)
			filtered := func() {
				done <- s.Filtered(t.Context(), 1, deliver.Result{Outcome: o}, start)
			}
			if busy {
				release := hold(t, s)
				go filtered()
				time.Sleep(100 * time.Millisecond) // it is waiting for the database
				late.Store(true)
				release()
			} else {
				late.Store(true)
				filtered()
			}
			if err := <-done; !errors.Is(err, deliver.ErrNotWaiting) {
				t.Errorf("%s, busy %v: %v", o, busy, err)
			}
			if expired, err := s.Sweep(t.Context(), start.Add(time.Hour)); err != nil || len(expired) != 1 {
				t.Errorf("%s, busy %v: nobody is told: %v, %v", o, busy, expired, err)
			}
			if _, err := s.Sweep(t.Context(), start.Add(26*time.Hour)); err != nil {
				t.Fatal(err)
			}
			if r, err := s.Event(t.Context(), n); err != nil || r.Cleaned || r.Deliveries[0].State != Expired || len(r.Deliveries[0].Attempts) != 0 {
				t.Errorf("%s, busy %v: %+v, %v", o, busy, r, err)
			}
		}
	}
}

// beginning tells when Begin is called.
type beginning struct {
	*Store
	called chan struct{}
}

func (b beginning) Begin(ctx context.Context, delivery int64) error {
	close(b.called)
	return b.Store.Begin(ctx, delivery)
}

type target struct{ started *atomic.Bool }

func (d target) Deliver(context.Context, deliver.Message) deliver.Result {
	d.started.Store(true)
	return deliver.Result{Outcome: deliver.Accepted}
}
func (target) Check() error { return nil }

type yes struct{}

func (yes) Decide(context.Context, deliver.Message) deliver.Result {
	return deliver.Result{Outcome: deliver.Accepted}
}
func (yes) Check() error { return nil }

// Asked to stop while the start of a delivery waits for the database, Hermod starts
// nothing, and leaves the event as if it had not tried.
func TestStopWhileBeginWaits(t *testing.T) {
	for name, filter := range map[string]deliver.Filter{"with filter": yes{}, "without filter": nil} {
		t.Run(name, func(t *testing.T) {
			s := open(t)
			s.now = time.Now
			if _, err := s.Accept(t.Context(), event.Event{Source: "shop", ID: "1", Time: time.Now()},
				[]rules.Route{{Target: "x", Expires: time.Hour}}); err != nil {
				t.Fatal(err)
			}
			var started atomic.Bool
			var log strings.Builder
			box := beginning{s, make(chan struct{})}
			engine := deliver.Engine{Mailbox: box, Journal: s, Log: slog.New(slog.NewTextHandler(&log, nil)),
				Targets: []deliver.Target{{Name: "x", MaxPerHour: 1, Timeout: time.Minute, OnlyIf: filter, Destination: target{&started}}}}
			release := hold(t, s)
			stop, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { engine.Run(stop, t.Context()); close(done) }()
			<-box.called
			time.Sleep(100 * time.Millisecond) // it is waiting for the database
			cancel()
			release()
			<-done
			if started.Load() {
				t.Error("it started a delivery after being asked to stop")
			}
			if log.Len() != 0 {
				t.Errorf("a normal stop looks like a problem:\n%s", log.String())
			}
			r, err := s.Event(t.Context(), 1)
			if err != nil || r.Deliveries[0].State != Waiting || len(r.Deliveries[0].Attempts) != 0 {
				t.Errorf("got %+v, %v", r, err)
			}
		})
	}
}

// Skipped is an end as good as delivered: the content goes a day later.
func TestCleaningSkipped(t *testing.T) {
	s := open(t)
	n := accept(t, s, "1", "secret", "x", "y")
	try(t, s, "y", deliver.Accepted)
	if err := s.Filtered(t.Context(), 1, deliver.Result{Outcome: deliver.Skipped}, start); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		after   time.Duration
		cleaned bool
	}{{23 * time.Hour, false}, {25 * time.Hour, true}} {
		if _, err := s.Sweep(t.Context(), start.Add(c.after)); err != nil {
			t.Fatal(err)
		}
		if r, err := s.Event(t.Context(), n); err != nil || r.Cleaned != c.cleaned {
			t.Errorf("after %v: cleaned %v, %v", c.after, r.Cleaned, err)
		}
	}
}

// An event can expire between being seen and being taken.
func TestBeginTooLate(t *testing.T) {
	s := open(t)
	n := accept(t, s, "1", "", "x")
	item, err := s.Next(t.Context(), "x", start)
	if err != nil || item == nil {
		t.Fatal(item, err)
	}
	s.now = func() time.Time { return start.Add(time.Hour) }
	if err := s.Begin(t.Context(), item.Delivery); !errors.Is(err, deliver.ErrNotWaiting) || state(t, s, n) != Waiting {
		t.Errorf("got %v, and the event is %s", err, state(t, s, n))
	}
}

// A database of an earlier version keeps its data and works. What had already failed in it
// is not told: only what fails from now on.
func TestUpgrade(t *testing.T) {
	const undo2 = "DROP TABLE alerts; PRAGMA user_version = 2;"
	for version, undo := range map[int]string{
		2: undo2,
		1: undo2 + "ALTER TABLE attempts DROP COLUMN launched; PRAGMA user_version = 1;",
	} {
		path := filepath.Join(t.TempDir(), "old.db")
		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		s.now = func() time.Time { return start }
		old := []string{"uncertain", "rejected", "expired", "sending", "waiting"}
		for _, id := range old {
			accept(t, s, id, "content of "+id, "x")
			if id == "waiting" {
				break
			}
			if id == "sending" {
				try(t, s, "x", "")
				continue
			}
			try(t, s, "x", deliver.Uncertain)
			if _, err := s.db.Exec("UPDATE deliveries SET state = ? WHERE state = 'uncertain' AND number > 1", id); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.db.Exec(undo); err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}

		if s, err = Open(path); err != nil {
			t.Fatal(version, err)
		}
		defer s.Close()
		s.now, s.Alerts = func() time.Time { return start }, true
		for i, want := range old {
			if r, err := s.Event(t.Context(), int64(i+1)); err != nil || r.Deliveries[0].State != want || string(r.Data) != "content of "+want {
				t.Errorf("version %d, event %d: %+v, %v", version, i+1, r, err)
			}
		}
		untold(t, s)
		if _, err := s.Recover(t.Context(), start); err != nil {
			t.Fatal(err)
		}
		untold(t, s, "4 uncertain")
		try(t, s, "x", deliver.Rejected)
		// Opening it again finds it up to date, with what was pending.
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if s, err = Open(path); err != nil {
			t.Fatalf("version %d, opened again: %v", version, err)
		}
		defer s.Close()
		var now int
		if err := s.db.QueryRow("PRAGMA user_version").Scan(&now); err != nil || now != 3 {
			t.Errorf("version %d is now %d, want 3 (%v)", version, now, err)
		}
		untold(t, s, "4 uncertain", "5 rejected")
		if times, err := s.Launches(t.Context(), "x", start.Add(-time.Hour)); len(times) != 5 {
			t.Errorf("version %d: launches %v, %v", version, times, err)
		}
	}
}

// untold checks which events the owner still has to be told about.
func untold(t *testing.T, s *Store, want ...string) alert.Pending {
	t.Helper()
	p, err := s.Untold(t.Context(), 100)
	var got []string
	for _, i := range p.Items {
		got = append(got, fmt.Sprint(i.Event, " ", i.State))
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("untold %q, want %q (%v)", got, want, err)
	}
	return p
}

// Only what a person has to look at is told, and only once.
func TestUntold(t *testing.T) {
	s := open(t)
	accept(t, s, "0", "", "x")
	try(t, s, "x", deliver.Uncertain) // before there was an alert
	s.Alerts = true
	for _, o := range []deliver.Outcome{deliver.Rejected, deliver.Accepted, deliver.Uncertain} {
		accept(t, s, string(o), "", "x")
		try(t, s, "x", o)
	}
	accept(t, s, "skipped", "", "x")
	if err := s.Filtered(t.Context(), 5, deliver.Result{Outcome: deliver.Skipped}, start); err != nil {
		t.Fatal(err)
	}
	accept(t, s, "cut", "", "x")
	try(t, s, "x", "")
	if _, err := s.Recover(t.Context(), start); err != nil {
		t.Fatal(err)
	}
	accept(t, s, "expired", "", "x")
	try(t, s, "x", deliver.NotNow)
	before := untold(t, s, "4 uncertain", "6 uncertain", "2 rejected")
	if _, err := s.Sweep(t.Context(), start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	p := untold(t, s, "4 uncertain", "6 uncertain", "2 rejected", "7 expired")
	if want := (alert.Item{Event: 7, Source: "shop", Target: "x", State: "expired", When: start.Add(time.Hour)}); p.Items[3] != want {
		t.Errorf("got %+v, want %+v", p.Items[3], want)
	}
	// All are counted, however few are listed.
	p, err := s.Untold(t.Context(), 1)
	if err != nil || len(p.Items) != 1 || !slices.Equal(p.Counts, []alert.Count{{State: "uncertain", Deliveries: 2}, {State: "rejected", Deliveries: 1}, {State: "expired", Deliveries: 1}}) {
		t.Errorf("got %+v, %v", p, err)
	}
	// The last one was noted after the program got its text: it has not been told.
	if err := s.Told(t.Context(), before.Last); err != nil {
		t.Fatal(err)
	}
	untold(t, s, "7 expired")
	var n int
	if err := s.CancelAlerts(t.Context(), func(deliveries int) { n = deliveries }); err != nil || n != 1 {
		t.Errorf("cancelled %d, %v", n, err)
	}
	untold(t, s)
}

// Recording the same result twice does no harm: Mailbox promises it.
func TestFinishTwiceTellsOnce(t *testing.T) {
	s := open(t)
	s.Alerts = true
	accept(t, s, "1", "", "x")
	try(t, s, "x", deliver.Rejected)
	if err := s.Finish(t.Context(), 1, deliver.Result{Outcome: deliver.Rejected}, start, start); err != nil {
		t.Fatal(err)
	}
	untold(t, s, "1 rejected")
}

const day = 24 * time.Hour

// An alert, given or not, changes neither what is deleted nor what is a duplicate. The
// expected values are those of a Hermod without alerts.
func TestAlertsKeepNoEvent(t *testing.T) {
	for _, mode := range []string{"no alert", "told", "never told"} {
		t.Run(mode, func(t *testing.T) {
			s := open(t)
			s.Alerts = mode != "no alert"
			if n := accept(t, s, "repeat", "first", "x"); n != 1 {
				t.Fatal(n)
			}
			try(t, s, "x", deliver.Rejected)
			if mode == "told" {
				if err := s.Told(t.Context(), 1); err != nil {
					t.Fatal(err)
				}
			}
			for _, c := range []struct {
				after   time.Duration
				cleaned bool
				number  int64 // that the same identifier gets
			}{{6 * day, false, 1}, {8 * day, true, 1}, {29 * day, true, 1}, {31 * day, false, 2}} {
				if _, err := s.Sweep(t.Context(), start.Add(c.after)); err != nil {
					t.Fatal(err)
				}
				if n := accept(t, s, "repeat", "second", "x"); n != c.number {
					t.Errorf("after %v it is event %d, want %d", c.after, n, c.number)
				}
				if r, err := s.Event(t.Context(), c.number); err != nil || r.Cleaned != c.cleaned {
					t.Errorf("after %v: %+v, %v", c.after, r, err)
				}
			}
			// The first event is gone, and the owner can still be told about it.
			if _, err := s.Event(t.Context(), 1); !errors.Is(err, ErrNoEvent) {
				t.Errorf("event 1: %v", err)
			}
			if mode == "never told" {
				untold(t, s, "1 rejected")
			} else {
				untold(t, s)
			}
		})
	}
}

// What cannot be told is given up 30 days after it was noted, not after the event came:
// a computer that was off for longer still tells what it finds when it starts.
func TestOldAlerts(t *testing.T) {
	s := open(t)
	s.Alerts = true
	accept(t, s, "rejected", "", "x")
	try(t, s, "x", deliver.Rejected)
	accept(t, s, "cut", "", "x")
	try(t, s, "x", "")
	accept(t, s, "waiting", "", "x")

	at := start.Add(40 * day)
	drop := func(after time.Duration, want int) {
		t.Helper()
		n := 0
		if err := s.DropOldAlerts(t.Context(), start.Add(after), func(deliveries int) { n = deliveries }); err != nil || n != want {
			t.Errorf("after %v it dropped %d, want %d (%v)", after, n, want, err)
		}
	}
	drop(30*day-time.Minute, 0)
	if _, err := s.Recover(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Sweep(t.Context(), at); err != nil {
		t.Fatal(err)
	}
	drop(40*day, 1)
	untold(t, s, "2 uncertain", "3 expired")
	drop(70*day-time.Minute, 0)
	drop(70*day, 2)
	untold(t, s)
}

func TestBeginTwice(t *testing.T) {
	s := open(t)
	accept(t, s, "1", "", "x")
	item, _ := s.Next(t.Context(), "x", start)
	if err := s.Begin(t.Context(), item.Delivery); err != nil {
		t.Fatal(err)
	}
	if err := s.Begin(t.Context(), item.Delivery); !errors.Is(err, deliver.ErrNotWaiting) {
		t.Errorf("got %v", err)
	}
}

func TestRecover(t *testing.T) {
	s := open(t)
	n := accept(t, s, "1", "", "x")
	accept(t, s, "2", "", "x")
	try(t, s, "x", "")
	lost, err := s.Recover(t.Context(), start)
	if err != nil || len(lost) != 1 || lost[0] != (Lost{n, "x"}) {
		t.Fatal(lost, err)
	}
	r, _ := s.Event(t.Context(), n)
	if d := r.Deliveries[0]; d.State != "uncertain" || len(d.Attempts) != 1 || d.Attempts[0].Outcome != "uncertain" {
		t.Errorf("got %+v", d)
	}
	if lost, _ := s.Recover(t.Context(), start); len(lost) != 0 {
		t.Errorf("reported twice: %v", lost)
	}
}

func TestExpiry(t *testing.T) {
	s := open(t)
	n := accept(t, s, "1", "", "x")
	late := start.Add(time.Hour)
	if item, _ := s.Next(t.Context(), "x", late); item != nil {
		t.Error("offered after expiring")
	}
	expired, err := s.Sweep(t.Context(), late)
	if err != nil || len(expired) != 1 || state(t, s, n) != Expired {
		t.Errorf("got %v, %v", expired, err)
	}
}

func TestCleaning(t *testing.T) {
	s := open(t)
	delivered := accept(t, s, "delivered", "secret", "x")
	try(t, s, "x", deliver.Accepted)
	uncertain := accept(t, s, "uncertain", "secret", "x")
	try(t, s, "x", deliver.Uncertain)
	unrouted := accept(t, s, "unrouted", "secret")
	r, err := s.Accept(t.Context(), event.Event{Source: "shop", ID: "patient", Time: start},
		[]rules.Route{{Target: "x", Expires: 1000 * time.Hour}})
	if err != nil {
		t.Fatal(err)
	}
	all := []int64{delivered, uncertain, unrouted, r.Number}

	for _, c := range []struct {
		after time.Duration
		want  [4]string
	}{
		{23 * time.Hour, [4]string{"kept", "kept", "kept", "kept"}},
		{25 * time.Hour, [4]string{"cleaned", "kept", "kept", "kept"}},
		{8 * 24 * time.Hour, [4]string{"cleaned", "cleaned", "cleaned", "kept"}},
		{31 * 24 * time.Hour, [4]string{"gone", "gone", "gone", "kept"}},
	} {
		if _, err := s.Sweep(t.Context(), start.Add(c.after)); err != nil {
			t.Fatal(err)
		}
		for i, n := range all {
			got := "kept"
			if r, err := s.Event(t.Context(), n); errors.Is(err, ErrNoEvent) {
				got = "gone"
			} else if err != nil {
				t.Fatal(err)
			} else if r.Cleaned {
				got = "cleaned"
			}
			if got != c.want[i] {
				t.Errorf("after %v, event %d is %s, want %s", c.after, n, got, c.want[i])
			}
		}
	}
}

func TestEventsAndSummary(t *testing.T) {
	s := open(t)
	accept(t, s, "1", "", "x")
	try(t, s, "x", deliver.Uncertain)
	accept(t, s, "2", "")
	accept(t, s, "3", "", "x")
	for state, want := range map[string]int{"": 3, "uncertain": 1, Unrouted: 1, Waiting: 1, Expired: 0} {
		if got, err := s.Events(t.Context(), state, 10); err != nil || len(got) != want {
			t.Errorf("%q: %d events, %v", state, len(got), err)
		}
	}
	if got, _ := s.Events(t.Context(), "", 2); len(got) != 2 || got[0].ID != "3" {
		t.Errorf("newest first, two at most: %v", got)
	}
	groups, err := s.Summary(t.Context())
	want := []Group{{"", Unrouted, 1}, {"x", "uncertain", 1}, {"x", Waiting, 1}}
	if err != nil || len(groups) != 3 || groups[0] != want[0] || groups[1] != want[1] || groups[2] != want[2] {
		t.Errorf("got %v, %v", groups, err)
	}
}
