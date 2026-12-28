// Package deliver takes events that are waiting and hands them to their targets, one at
// a time for each target.
//
// It knows neither where the events are stored nor what a target is: it talks to a
// Mailbox and to Destinations. That is the line along which the receiving side and the
// delivering side can live on different machines.
package deliver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/rub3n88/hermod-events/internal/crash"
	"github.com/rub3n88/hermod-events/internal/event"
)

// Outcome is what is known after trying to deliver.
// The database stores these strings. Changing one requires a migration.
type Outcome string

const (
	// Accepted: the target took the event. It does not mean the work was done well.
	Accepted Outcome = "delivered"
	// NotNow: the event certainly did not arrive, and may be tried again.
	NotNow Outcome = "waiting"
	// Rejected: the target refused the event. It is set aside.
	Rejected Outcome = "rejected"
	// Uncertain: it may or may not have arrived. Only a person can decide to repeat it.
	Uncertain Outcome = "uncertain"
	// Skipped: the owner's filter decided not to deliver it. Only a Filter says it.
	Skipped Outcome = "skipped"
)

// Result is an outcome with a short explanation for the owner. The explanation must
// never include content of the event.
type Result struct {
	Outcome Outcome
	Detail  string
	// NotLaunched is set only when it is certain that nothing was started for the agent.
	// Such an attempt does not use up the hourly limit.
	NotLaunched bool
}

// Message is what a destination receives.
type Message struct {
	Text     string // the whole input: the text for an agent, or the event as JSON
	Event    int64  // number of the event, for "hermod show"
	Delivery int64  // the same on every attempt: a key against repetitions
}

// Destination is a kind of target: a program, a chat, whatever comes next.
type Destination interface {
	// Deliver hands over one message. It must return Uncertain unless it is sure.
	Deliver(ctx context.Context, m Message) Result
	// Check reports whether the target looks usable, without sending anything.
	Check() error
}

// JSONReader is a Destination that can ask for the event as JSON, for a program that
// reads data, instead of the text for an agent.
type JSONReader interface {
	ReadsJSON() bool
}

// Filter is a program of the owner that decides if an event is worth delivering. It runs
// before the attempt is recorded, and again if anything goes wrong, so it must only look.
type Filter interface {
	// Decide returns Accepted to go on, or Skipped. Anything else is not an answer, and
	// the event waits. It always gets the event as JSON.
	Decide(ctx context.Context, m Message) Result
	// Check reports whether the filter looks usable, without running it.
	Check() error
}

// Item is one event waiting for one target. It carries everything needed to deliver.
type Item struct {
	Delivery  int64
	Event     event.Event
	Mark      string // random text that fences the content of the event
	Attempts  int    // attempts so far
	NotBefore time.Time
}

// Mailbox holds what is waiting. Each call can be repeated without harm, so that it can
// also travel over a network that loses answers.
type Mailbox interface {
	// Next looks at the oldest item for a target, and changes nothing. Nil means empty.
	Next(ctx context.Context, target string, now time.Time) (*Item, error)
	// Begin records that an attempt is about to start. An item that has begun and not
	// finished is uncertain if the process dies. It returns ErrNotWaiting if the item is
	// no longer waiting or has just expired: then it must not be delivered. With any
	// error, also when ctx ends first, nothing may have been recorded.
	Begin(ctx context.Context, delivery int64) error
	// Finish records the result. After NotNow, the item waits until retryAt.
	Finish(ctx context.Context, delivery int64, r Result, now, retryAt time.Time) error
	// Filtered records, in one step, that the filter did not let an item begin: Skipped,
	// or NotNow if it gave no answer. It returns ErrNotWaiting as Begin does.
	Filtered(ctx context.Context, delivery int64, r Result, retryAt time.Time) error
}

// Journal remembers past attempts, for the hourly limit. It is apart from Mailbox
// because the limit belongs to the machine where the agent runs.
type Journal interface {
	// Launches returns when each attempt since a moment started, oldest first, whatever
	// came of it. Only those marked as NotLaunched are left out.
	Launches(ctx context.Context, target string, since time.Time) ([]time.Time, error)
}

// Target is a destination with the owner's instructions and limits.
type Target struct {
	Name         string
	Instructions string
	Fields       []string // paths the agent may see; "*" is the whole content
	JSON         bool     // give the event as JSON, whole, instead of the text
	MaxPerHour   int
	Timeout      time.Duration
	OnlyIf       Filter // nil if everything is delivered
	Destination  Destination
}

// Engine delivers. Run it once for each mailbox.
type Engine struct {
	Mailbox Mailbox
	Journal Journal
	Targets []Target
	Log     *slog.Logger

	Poll    time.Duration // how often to look when nobody calls Wake; default 2 s
	Backoff time.Duration // wait after the first failed attempt; default 5 s, doubles
	Decide  time.Duration // how long a filter may take; default FilterTimeout

	wake []chan struct{}
	once sync.Once
}

// MaxBackoff is the longest wait between two attempts.
const MaxBackoff = 5 * time.Minute

// FilterTimeout is how long a filter may take to decide.
const FilterTimeout = 30 * time.Second

func (e *Engine) init() {
	e.once.Do(func() {
		if e.Poll == 0 {
			e.Poll = 2 * time.Second
		}
		if e.Backoff == 0 {
			e.Backoff = 5 * time.Second
		}
		if e.Decide == 0 {
			e.Decide = FilterTimeout
		}
		for range e.Targets {
			e.wake = append(e.wake, make(chan struct{}, 1))
		}
	})
}

// Wake makes the engine look at the mailbox now.
func (e *Engine) Wake() {
	e.init()
	for _, c := range e.wake {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

// Run delivers until stop is cancelled and the attempts under way have ended.
// Cancelling kill interrupts those attempts, which are then uncertain.
func (e *Engine) Run(stop, kill context.Context) {
	e.init()
	var wg sync.WaitGroup
	for i := range e.Targets {
		wg.Go(func() { e.serve(stop, kill, &e.Targets[i], e.wake[i]) })
	}
	wg.Wait()
}

func (e *Engine) serve(stop, kill context.Context, t *Target, wake <-chan struct{}) {
	log := e.Log.With("target", t.Name)
	limited := false
	for stop.Err() == nil {
		pause, err := e.step(stop, kill, t, log, &limited)
		if err != nil {
			log.Error("cannot use the mailbox; will try again", "error", err)
			pause = e.Poll
		}
		if pause <= 0 {
			continue
		}
		select {
		case <-stop.Done():
		case <-wake:
		case <-time.After(min(pause, e.Poll)):
		}
	}
}

// step delivers at most one item and says how long to wait before the next one.
func (e *Engine) step(stop, ctx context.Context, t *Target, log *slog.Logger, limited *bool) (time.Duration, error) {
	now := time.Now()
	item, err := e.Mailbox.Next(ctx, t.Name, now)
	if err != nil {
		return 0, err
	}
	if item == nil {
		return e.Poll, nil
	}
	// The oldest one goes first: while it has to wait, so do the ones behind it.
	if wait := item.NotBefore.Sub(now); wait > 0 {
		return wait, nil
	}
	launches, err := e.Journal.Launches(ctx, t.Name, now.Add(-time.Hour))
	if err != nil {
		return 0, err
	}
	if wait := LimitWait(launches, t.MaxPerHour, now); wait > 0 {
		if !*limited {
			log.Warn("hourly limit reached; events wait", "max_per_hour", t.MaxPerHour, "until", now.Add(wait).Format(time.TimeOnly))
		}
		*limited = true
		return wait, nil
	}
	*limited = false

	// After the limit, so that a filter does not run again and again for an event that
	// cannot go yet.
	if t.OnlyIf != nil {
		result := e.decide(stop, t, *item)
		crash.At("after-filter")
		if stop.Err() != nil {
			return 0, nil // nothing new starts; the filter decides again next time
		}
		if result.Outcome != Accepted {
			return e.filtered(ctx, item, result, log)
		}
	}

	message := Message{Text: Input(*t, *item), Event: item.Event.Number, Delivery: item.Delivery}
	crash.At("before-begin")
	// A delivery is under way from the moment Begin is recorded. Being asked to stop
	// before that, even while Begin waits for its turn, means that it does not start.
	// After that, only kill interrupts it.
	if err := e.Mailbox.Begin(stop, item.Delivery); errors.Is(err, ErrNotWaiting) {
		return e.Poll, nil // it expired meanwhile
	} else if err != nil && stop.Err() != nil {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	crash.At("before-delivery")
	result := e.deliver(ctx, t, message)
	crash.At("after-delivery")

	log = log.With("event", item.Event.Number, "attempt", item.Attempts+1)
	delay := backoff(e.Backoff, item.Attempts)
	e.finish(ctx, item.Delivery, result, delay, log)
	crash.At("after-finish")

	switch result.Outcome {
	case Accepted:
		log.Info("delivered", "detail", result.Detail)
	case NotNow:
		log.Warn("not delivered; will try again", "in", delay, "detail", result.Detail)
	case Rejected:
		log.Error("rejected by the target; set aside", "detail", result.Detail)
	default:
		log.Error("UNCERTAIN: it may have arrived; it will not be repeated by itself",
			"detail", result.Detail, "to_repeat", fmt.Sprintf("hermod replay %d", item.Event.Number))
	}
	return 0, nil
}

// decide asks the filter. Stopping interrupts it: it only looks, so nothing is lost.
func (e *Engine) decide(stop context.Context, t *Target, item Item) Result {
	ctx, cancel := context.WithTimeout(stop, e.Decide)
	defer cancel()
	result := t.OnlyIf.Decide(ctx, Message{Text: renderJSON(item), Event: item.Event.Number, Delivery: item.Delivery})
	if result.Outcome != Accepted && result.Outcome != Skipped {
		result.Outcome = NotNow // never dropped by mistake
	}
	return result
}

// filtered records that an item does not begin. If that fails, the filter simply decides
// again later.
func (e *Engine) filtered(ctx context.Context, item *Item, r Result, log *slog.Logger) (time.Duration, error) {
	r.NotLaunched = true
	delay := backoff(e.Backoff, item.Attempts)
	if err := e.Mailbox.Filtered(ctx, item.Delivery, r, time.Now().Add(delay)); errors.Is(err, ErrNotWaiting) {
		return e.Poll, nil // it expired meanwhile
	} else if err != nil {
		return 0, err
	}
	crash.At("after-filtered")
	log = log.With("event", item.Event.Number, "attempt", item.Attempts+1)
	if r.Outcome == Skipped {
		log.Info("skipped by only_if; not delivered", "detail", r.Detail)
	} else {
		log.Warn("only_if did not decide; not delivered; will try again", "in", delay, "detail", r.Detail)
	}
	return 0, nil
}

func (e *Engine) deliver(ctx context.Context, t *Target, m Message) Result {
	ctx, cancel := context.WithTimeout(ctx, t.Timeout)
	defer cancel()
	result := t.Destination.Deliver(ctx, m)
	switch result.Outcome {
	case Accepted, NotNow, Rejected, Uncertain:
		return result
	}
	return Result{Outcome: Uncertain, Detail: "the destination gave no clear answer"}
}

// finish insists until the result is written: going on without it would lose track of
// what has been delivered. If the process ends first, the item is found as uncertain.
func (e *Engine) finish(ctx context.Context, delivery int64, r Result, delay time.Duration, log *slog.Logger) {
	// Even an interrupted attempt has to be written down.
	write := context.WithoutCancel(ctx)
	for {
		now := time.Now()
		err := e.Mailbox.Finish(write, delivery, r, now, now.Add(delay))
		if err == nil {
			return
		}
		log.Error("cannot record the result; will try again", "result", r.Outcome, "error", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(e.Poll):
		}
	}
}

func backoff(first time.Duration, attempts int) time.Duration {
	return min(first<<min(attempts, 16), MaxBackoff)
}

// LimitWait says how long until another launch fits in the hourly limit.
func LimitWait(launches []time.Time, maxPerHour int, now time.Time) time.Duration {
	if len(launches) < maxPerHour {
		return 0
	}
	return launches[len(launches)-maxPerHour].Add(time.Hour).Sub(now)
}

// ErrNotWaiting is returned by Begin and Filtered when the item cannot be delivered any more.
var ErrNotWaiting = errors.New("the delivery is not waiting")
