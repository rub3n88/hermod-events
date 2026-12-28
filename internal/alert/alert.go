// Package alert tells the owner, through a program of theirs, that some deliveries need a
// person.
//
// It never touches a delivery. What has to be told is stored apart, in the same transaction
// as the result of the delivery, and stays there until the program says that it told it, or until
// Hermod gives up and says so in the log. So an alert may come twice, but a crash does not
// lose it.
package alert

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/rub3n88/hermod-events/internal/crash"
)

// Item is a delivery that needs a person. It has nothing that comes from outside: the
// sender chooses the type and the identifier of the service, so they are not here.
type Item struct {
	Event  int64
	Source string
	Target string
	State  string
	When   time.Time // when Hermod found out
}

// Count is how many deliveries ended in one state.
type Count struct {
	State      string
	Deliveries int
}

// Pending is what has not been told: all of it counted, and only some listed.
type Pending struct {
	Counts []Count // what matters most, first
	Items  []Item  // the same
	Last   int64   // marks how far it goes, for Told
}

func (p Pending) total() int {
	n := 0
	for _, c := range p.Counts {
		n += c.Deliveries
	}
	return n
}

// Box remembers what has not been told yet.
type Box interface {
	// Untold returns it, with this many items at most.
	Untold(ctx context.Context, list int) (Pending, error)
	// Told records that the owner knows, up to the Last of a Pending. What was noted later
	// is still pending.
	Told(ctx context.Context, last int64) error
	// DropOldAlerts deletes what was noted too long ago. If there is any, it first calls
	// say with how many deliveries that is.
	DropOldAlerts(ctx context.Context, now time.Time, say func(deliveries int)) error
}

const (
	// poll is how often to look for something to tell.
	poll = 2 * time.Second
	// gap is the shortest time between two alerts. What happens meanwhile goes together
	// in the next one, so many failures at once do not start many programs.
	gap = 5 * time.Minute
	// maxGap is the longest wait after an alert that failed. The wait starts at gap and
	// doubles, so a program that always fails ends up running once an hour.
	maxGap = time.Hour
	// timeout is how long the program may take.
	timeout = 30 * time.Second
	// maxLines is how many deliveries one alert lists. The rest are counted.
	maxLines = 20
)

// Alerter runs the program of the owner, one at a time.
type Alerter struct {
	Box Box
	Run func(ctx context.Context, text string) error // the program
	Log *slog.Logger

	retry time.Duration // wait after the last alert, if it failed; 0 if it did not
}

// Serve alerts until stop is cancelled and the program under way has ended. Cancelling
// kill interrupts it, and its deliveries are told the next time Hermod starts.
func (a *Alerter) Serve(stop, kill context.Context) {
	for stop.Err() == nil {
		select {
		case <-stop.Done():
		case <-time.After(a.step(stop, kill)):
		}
	}
}

// step runs the program if there is something to tell, and says how long to wait before the
// next one. What happens during that wait does not shorten it, also after a failure.
func (a *Alerter) step(stop, kill context.Context) time.Duration {
	// Here, and not with the rest of the cleaning, so that nothing is given up while the
	// program is telling it.
	err := a.Box.DropOldAlerts(stop, time.Now(), func(deliveries int) {
		a.Log.Error("the alert could not tell this in 30 days; Hermod gives up on it", "deliveries", deliveries)
		crash.At("before-drop")
	})
	if stop.Err() != nil {
		return poll
	}
	if err != nil {
		a.Log.Error("cannot delete old alerts; will try again", "error", err)
		return poll
	}
	pending, err := a.Box.Untold(stop, maxLines)
	if stop.Err() != nil {
		return poll
	}
	if err != nil {
		a.Log.Error("cannot look for what needs an alert; will try again", "error", err)
		return poll
	}
	total := pending.total()
	if total == 0 {
		return poll
	}
	crash.At("before-alert")
	ctx, cancel := context.WithTimeout(kill, timeout)
	defer cancel()
	if err := a.Run(ctx, Text(pending)); err != nil {
		a.retry = min(max(2*a.retry, gap), maxGap)
		a.Log.Error("the alert failed; it will be tried again, also if Hermod starts again before",
			"in", a.retry, "deliveries", total, "detail", err)
		return a.retry
	}
	a.retry = 0
	crash.At("after-alert")
	a.told(stop, pending.Last, total)
	crash.At("after-told")
	return gap
}

// told insists until it is written: without that, the same alert would run again and again.
func (a *Alerter) told(stop context.Context, last int64, total int) {
	for {
		err := a.Box.Told(context.WithoutCancel(stop), last)
		if err == nil {
			a.Log.Info("alert given", "deliveries", total)
			return
		}
		a.Log.Error("cannot record that the alert was given; will try again", "error", err)
		select {
		case <-stop.Done():
			return
		case <-time.After(poll):
		}
	}
}

// Text is what the program reads: how many there are, one line for each, and where to look.
func Text(p Pending) string {
	total := p.total()
	var states []string
	for _, c := range p.Counts {
		states = append(states, fmt.Sprintf("%d %s", c.Deliveries, c.State))
	}
	var b strings.Builder
	what := "deliveries need"
	if total == 1 {
		what = "delivery needs"
	}
	fmt.Fprintf(&b, "%d %s a person: %s\n", total, what, strings.Join(states, ", "))
	for _, i := range p.Items {
		fmt.Fprintf(&b, "event %d from %s to %s: %s, %s\n", i.Event, i.Source, i.Target, i.State, i.When.Format("2006-01-02 15:04:05"))
	}
	if more := total - len(p.Items); more > 0 {
		fmt.Fprintf(&b, "and %d more: use hermod events with --state and --limit\n", more)
	}
	if len(p.Items) > 0 {
		fmt.Fprintf(&b, "To know more: hermod show %d\n", p.Items[0].Event)
	}
	return b.String()
}
