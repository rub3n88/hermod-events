package alert

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type box struct {
	mu     sync.Mutex
	items  []Item
	refuse int // how many times Told fails
}

func (b *box) add(from, to int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for n := from; n <= to; n++ {
		b.items = append(b.items, Item{Event: n, Source: "shop", Target: "agent", State: "rejected"})
	}
}

func (b *box) Untold(_ context.Context, list int) (Pending, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.items) == 0 {
		return Pending{}, nil
	}
	return Pending{Counts: []Count{{"rejected", len(b.items)}}, Items: slices.Clone(b.items[:min(list, len(b.items))]),
		Last: b.items[len(b.items)-1].Event}, nil
}

func (b *box) Told(_ context.Context, last int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.refuse > 0 {
		b.refuse--
		return errors.New("the disk is full")
	}
	b.items = slices.DeleteFunc(b.items, func(i Item) bool { return i.Event <= last })
	return nil
}

func (b *box) DropOldAlerts(context.Context, time.Time, func(int)) error { return nil }

// notes is what happened, for a test to read while the Alerter works.
type notes struct {
	mu   sync.Mutex
	said []string // the first line of what the program was told each time
	text string   // all of it, the last time
	log  strings.Builder
}

func (n *notes) Write(p []byte) (int, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.log.Write(p)
}

func (n *notes) logged() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.log.String()
}

func (n *notes) told() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.said)
}

func (n *notes) want(t *testing.T, lines ...string) {
	t.Helper()
	if said := n.told(); !slices.Equal(said, lines) {
		t.Errorf("the program was told %q, want %q", said, lines)
	}
}

// serve runs an Alerter in a bubble with its own clock. The program notes its first line
// and then does what the test says.
func serve(t *testing.T, b *box, program func(context.Context) error, test func(n *notes, stop, kill func())) {
	synctest.Test(t, func(t *testing.T) {
		n := &notes{}
		a := Alerter{Box: b, Log: slog.New(slog.NewTextHandler(n, nil)), Run: func(ctx context.Context, text string) error {
			first, _, _ := strings.Cut(text, "\n")
			n.mu.Lock()
			n.said, n.text = append(n.said, first), text
			n.mu.Unlock()
			return program(ctx)
		}}
		stop, cancelStop := context.WithCancel(t.Context())
		kill, cancelKill := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { a.Serve(stop, kill); close(done) }()
		test(n, cancelStop, cancelKill)
		cancelStop()
		cancelKill()
		<-done
	})
}

func wait(d time.Duration) { time.Sleep(d); synctest.Wait() }

func fine(context.Context) error { return nil }

// The first failure is told at once. Hundreds that follow start one more program, and
// every one of them is counted.
func TestManyAtOnce(t *testing.T) {
	b := &box{}
	b.add(1, 1)
	serve(t, b, fine, func(n *notes, _, _ func()) {
		wait(time.Second)
		n.want(t, "1 delivery needs a person: 1 rejected")
		b.add(2, 300)
		wait(5*time.Minute - 2*time.Second)
		n.want(t, "1 delivery needs a person: 1 rejected")
		wait(24 * time.Hour)
		n.want(t, "1 delivery needs a person: 1 rejected", "299 deliveries need a person: 299 rejected")
		if lines := strings.Count(n.text, "\nevent "); lines != 20 || !strings.Contains(n.text, "\nand 279 more: ") {
			t.Errorf("%d listed, want 20:\n%s", lines, n.text)
		}
	})
}

// No network when the computer wakes up: the alert fails, and nothing else happens. The
// owner is told all the same.
func TestFailsAndThenWorks(t *testing.T) {
	b := &box{}
	b.add(1, 1)
	var broken atomic.Bool
	broken.Store(true)
	serve(t, b, func(context.Context) error {
		if broken.Load() {
			return errors.New("exit code 1")
		}
		return nil
	}, func(n *notes, _, _ func()) {
		const one, two = "1 delivery needs a person: 1 rejected", "2 deliveries need a person: 2 rejected"
		wait(time.Second)
		broken.Store(false)
		wait(5*time.Minute - 2*time.Second)
		n.want(t, one)
		wait(2 * time.Second)
		n.want(t, one, one)
		wait(24 * time.Hour) // told: that was the last one
		n.want(t, one, one)

		// Something new waits with the rest, and a success forgets the long waits.
		broken.Store(true)
		b.add(2, 2)
		wait(3 * time.Second)
		b.add(3, 3)
		wait(5*time.Minute - 4*time.Second)
		n.want(t, one, one, one)
		broken.Store(false)
		wait(2 * time.Second)
		n.want(t, one, one, one, two)
	})
}

// A program that always fails runs less and less, down to once an hour, with one line in
// the log each time.
func TestAlwaysFails(t *testing.T) {
	b := &box{}
	b.add(1, 1)
	serve(t, b, func(context.Context) error { return errors.New("exit code 1") }, func(n *notes, _, _ func()) {
		runs := 1
		for _, minutes := range []time.Duration{5, 10, 20, 40, 60, 60, 60} {
			wait(time.Second)
			if got := strings.Count(n.logged(), "\n"); got != runs || len(n.told()) != runs {
				t.Fatalf("%d runs and %d lines, want %d", len(n.told()), got, runs)
			}
			b.add(int64(runs+1), int64(runs+1)) // what is new does not hurry it
			wait(minutes*time.Minute - 2*time.Second)
			if got := len(n.told()); got != runs {
				t.Fatalf("%d runs before %d minutes, want %d", got, minutes, runs)
			}
			wait(time.Second)
			runs++
		}
		if !strings.Contains(n.logged(), "exit code 1") {
			t.Errorf("log:\n%s", n.logged())
		}
	})
}

func untilStopped(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }

func TestTimeout(t *testing.T) {
	b := &box{}
	b.add(1, 1)
	serve(t, b, untilStopped, func(n *notes, _, _ func()) {
		wait(29 * time.Second)
		if n.logged() != "" {
			t.Errorf("too early:\n%s", n.logged())
		}
		wait(1500 * time.Millisecond)
		if !strings.Contains(n.logged(), "the alert failed") {
			t.Errorf("log:\n%s", n.logged())
		}
		n.want(t, "1 delivery needs a person: 1 rejected")
	})
}

// If it cannot be written that the owner knows, the program does not run again and again.
func TestToldCannotBeWritten(t *testing.T) {
	b := &box{refuse: 100}
	b.add(1, 1)
	serve(t, b, fine, func(n *notes, _, _ func()) {
		wait(24 * time.Hour)
		n.want(t, "1 delivery needs a person: 1 rejected")
	})
	if len(b.items) != 0 {
		t.Error("never written")
	}
}

// What fails while the program runs was not in its text, so it goes in the next one.
func TestFailureDuringAlert(t *testing.T) {
	b := &box{}
	b.add(1, 1)
	serve(t, b, func(context.Context) error { time.Sleep(10 * time.Second); return nil }, func(n *notes, _, _ func()) {
		wait(time.Second)
		b.add(2, 3)
		wait(24 * time.Hour)
		n.want(t, "1 delivery needs a person: 1 rejected", "2 deliveries need a person: 2 rejected")
	})
}

// Stopping starts nothing new and lets the program end. Only kill interrupts it, and then
// the alert is still pending.
func TestStop(t *testing.T) {
	for _, impatient := range []bool{false, true} {
		b := &box{}
		b.add(1, 1)
		serve(t, b, func(ctx context.Context) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(10 * time.Second):
				return nil
			}
		}, func(n *notes, stop, kill func()) {
			wait(time.Second)
			stop()
			b.add(2, 2)
			if impatient {
				kill()
			}
			wait(time.Hour)
			n.want(t, "1 delivery needs a person: 1 rejected")
		})
		if left := len(b.items); left != map[bool]int{false: 1, true: 2}[impatient] {
			t.Errorf("impatient %v: %d left", impatient, left)
		}
	}
}

func TestText(t *testing.T) {
	when := time.Date(2026, 1, 31, 9, 30, 0, 0, time.Local)
	p := Pending{Counts: []Count{{"uncertain", 1}},
		Items: []Item{{Event: 12, Source: "github", Target: "triage", State: "uncertain", When: when}}}
	const line = "event 12 from github to triage: uncertain, 2026-01-31 09:30:00\n"
	if got := Text(p); got != "1 delivery needs a person: 1 uncertain\n"+line+"To know more: hermod show 12\n" {
		t.Errorf("got:\n%s", got)
	}
	p.Counts = append(p.Counts, Count{"expired", 299})
	if got := Text(p); got != "300 deliveries need a person: 1 uncertain, 299 expired\n"+line+
		"and 299 more: use hermod events with --state and --limit\nTo know more: hermod show 12\n" {
		t.Errorf("got:\n%s", got)
	}
}
