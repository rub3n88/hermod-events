package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/rub3n88/hermod-events/internal/config"
	"github.com/rub3n88/hermod-events/internal/deliver"
	"github.com/rub3n88/hermod-events/internal/store"
)

const clock = "2006-01-02 15:04:05"

var states = []string{store.Waiting, store.Sending, string(deliver.Accepted), string(deliver.Skipped),
	string(deliver.Rejected), string(deliver.Uncertain), store.Expired, store.Unrouted}

func (a app) events(args []string) error {
	f := a.flags("events", "")
	limit := f.Int("limit", 20, "how `many` to show")
	state := f.String("state", "", "only those in this `state`: "+strings.Join(states, ", "))
	if _, err := f.parse(args, 0); err != nil {
		return err
	}
	if *state != "" && !slices.Contains(states, *state) {
		return usageError(fmt.Sprintf("unknown state %q; use one of: %s", *state, strings.Join(states, ", ")))
	}
	if *limit < 1 {
		return usageError("--limit must be at least 1")
	}
	db, err := openStore(*f.dir)
	if err != nil {
		return err
	}
	defer db.Close()
	records, err := db.Events(context.Background(), *state, *limit)
	if err != nil {
		return err
	}
	if len(records) == 0 {
		fmt.Fprintln(a.out, "No events.")
		return nil
	}
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "EVENT\tRECEIVED\tSOURCE\tTYPE\tDELIVERIES")
	for _, r := range records {
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\n", r.Number, r.Time.Format(clock), r.Source, orDash(clean(r.Type)), summary(r))
	}
	return w.Flush()
}

func summary(r store.Record) string {
	var parts []string
	for _, d := range r.Deliveries {
		parts = append(parts, d.Target+": "+d.State)
	}
	if len(parts) == 0 {
		parts = append(parts, "no rule matches")
	}
	if !r.Verified {
		parts = append(parts, "not verified")
	}
	if r.IDGenerated {
		parts = append(parts, "no identifier")
	}
	if r.Conflicts > 0 {
		parts = append(parts, "identifier reused with other content")
	}
	if r.ReplayOf != 0 {
		parts = append(parts, fmt.Sprintf("replay of %d", r.ReplayOf))
	}
	return strings.Join(parts, ", ")
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func (a app) show(args []string) error {
	f := a.flags("show", "<event>")
	prompt := f.Bool("prompt", false, "show the text or JSON its targets receive, with the current configuration")
	body := f.Bool("body", false, "show the original content, byte for byte")
	positional, err := f.parse(args, 1)
	if err != nil {
		return err
	}
	if *prompt && *body {
		return usageError("choose either --prompt or --body")
	}
	number, err := eventNumber(positional[0])
	if err != nil {
		return err
	}
	db, err := openStore(*f.dir)
	if err != nil {
		return err
	}
	defer db.Close()
	r, err := db.Event(context.Background(), number)
	if err != nil {
		return err
	}
	if (*prompt || *body) && r.Cleaned {
		return store.ErrCleaned
	}
	if *body {
		_, err := a.out.Write(r.Data)
		return err
	}
	// An event can be looked at even when the configuration is broken.
	c, configErr := config.Load(*f.dir, kinds)
	if *prompt {
		if configErr != nil {
			return configErr
		}
		return a.prompt(c, r)
	}
	if err := a.describe(r); err != nil {
		return err
	}
	kept, err := db.HasContent(context.Background(), r)
	repeatable := kept || err != nil // in doubt, "hermod replay" will say
	for _, d := range r.Deliveries {
		fmt.Fprintf(a.out, "\nTo %s: %s\n", d.Target, strings.ToUpper(d.State))
		for i, t := range d.Attempts {
			fmt.Fprintf(a.out, "  attempt %d  %s  %s  %s\n", i+1, t.Started.Format(clock), t.Outcome, clean(t.Detail))
		}
		if advice := advise(db, c, d, r.Number, repeatable); advice != "" {
			fmt.Fprintf(a.out, "  %s\n", advice)
		}
	}
	return nil
}

func (a app) describe(r store.Record) error {
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	line := func(name, format string, values ...any) {
		fmt.Fprintf(w, "%s\t%s\n", name, fmt.Sprintf(format, values...))
	}
	line("Event", "%d", r.Number)
	line("Received", "%s", r.Time.Format(clock))
	line("Source", "%s", r.Source)
	line("Type", "%s", orDash(clean(r.Type)))
	if r.IDGenerated {
		line("Identifier", "none given; duplicates cannot be recognised")
	} else {
		line("Identifier", "%s", clean(r.ID))
	}
	if r.Verified {
		line("Signature", "verified")
	} else {
		line("Signature", "NOT VERIFIED")
	}
	if r.Cleaned {
		line("Content", "%d bytes, already deleted", r.Size)
	} else {
		line("Content", "%d bytes (--body shows them)", r.Size)
	}
	if r.Duplicates > 0 {
		line("Repeated", "%d time(s) by the service, and ignored", r.Duplicates)
	}
	if r.Conflicts > 0 {
		line("Warning", "%d of them had other content, which was not stored", r.Conflicts)
	}
	if r.ReplayOf != 0 {
		line("Replay of", "%d", r.ReplayOf)
	}
	for _, n := range r.Replays {
		line("Replayed as", "%d", n)
	}
	if len(r.Deliveries) == 0 {
		line("Deliveries", "none: no rule matched")
	}
	return w.Flush()
}

// advise explains why a delivery is where it is, and what can be done. Without a
// configuration (nil) it says what it can.
func advise(db *store.Store, c *config.Config, d store.Delivery, number int64, repeatable bool) string {
	const gone = " Its content has been deleted, so Hermod cannot repeat it."
	switch d.State {
	case string(deliver.Uncertain):
		if !repeatable {
			return "It may have arrived. Check the target." + gone
		}
		return fmt.Sprintf("It may have arrived. Check the target; if it did not, run \"hermod replay %d --to %s\".", number, d.Target)
	case string(deliver.Rejected), store.Expired:
		if !repeatable {
			return "It will not be tried again." + gone
		}
		return fmt.Sprintf("It will not be tried again by itself. To repeat it, run \"hermod replay %d --to %s\".", number, d.Target)
	case string(deliver.Skipped):
		if !repeatable {
			return "Its only_if decided not to deliver it." + gone
		}
		return fmt.Sprintf("Its only_if decided not to deliver it. To ask again, run \"hermod replay %d --to %s\".", number, d.Target)
	case store.Waiting:
	default:
		return ""
	}
	now := time.Now()
	until := "It expires on " + d.Expires.Format(clock) + "."
	if c != nil {
		i := slices.IndexFunc(c.Targets, func(t deliver.Target) bool { return t.Name == d.Target })
		if i < 0 {
			return "This target is not in the configuration any more. " + until
		}
		limit := c.Targets[i].MaxPerHour
		launches, err := db.Launches(context.Background(), d.Target, now.Add(-time.Hour))
		if wait := deliver.LimitWait(launches, limit, now); err == nil && wait > 0 {
			return fmt.Sprintf("The target reached its limit of %d per hour; the next one goes at %s. %s",
				limit, now.Add(wait).Format(clock), until)
		}
	}
	if d.NotBefore.After(now) {
		return "Next attempt at " + d.NotBefore.Format(clock) + ". " + until
	}
	return "It goes when \"hermod up\" is running and the events before it have gone. " + until
}

func (a app) prompt(c *config.Config, r store.Record) error {
	shown := false
	for _, d := range r.Deliveries {
		for _, t := range c.Targets {
			if t.Name == d.Target {
				fmt.Fprintf(a.err, "== Input for the target %q ==\n", t.Name)
				fmt.Fprint(a.out, deliver.Input(t, deliver.Item{Delivery: d.Number, Event: r.Event, Mark: d.Mark}))
				shown = true
			}
		}
	}
	if !shown {
		return errors.New("this event has no target in the current configuration")
	}
	return nil
}
