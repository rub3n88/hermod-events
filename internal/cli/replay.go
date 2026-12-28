package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/rub3n88/hermod-events/internal/config"
	"github.com/rub3n88/hermod-events/internal/deliver"
	"github.com/rub3n88/hermod-events/internal/rules"
	"github.com/rub3n88/hermod-events/internal/store"
)

// replay stores a new event with the content of an old one. The old one stays as it
// was: what happened to it is not rewritten.
func (a app) replay(args []string) error {
	f := a.flags("replay", "<event>")
	to := f.String("to", "", "only to this `target`; an only_if may still skip it (default: those of the current rules)")
	yes := f.Bool("yes", false, "do not ask, even if the event may have arrived already")
	positional, err := f.parse(args, 1)
	if err != nil {
		return err
	}
	number, err := eventNumber(positional[0])
	if err != nil {
		return err
	}
	c, err := config.Load(*f.dir, kinds)
	if err != nil {
		return err
	}
	db, err := openStore(c.Dir)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx := context.Background()
	original, err := db.Original(ctx, number)
	if err != nil {
		return err
	}
	routes := rules.Match(c.Rules, original)
	if *to != "" {
		if !hasTarget(c, *to) {
			return fmt.Errorf("there is no target %q", *to)
		}
		only := rules.Route{Target: *to, Expires: config.DefaultExpires}
		if i := slices.IndexFunc(routes, func(r rules.Route) bool { return r.Target == *to }); i >= 0 {
			only = routes[i]
		}
		routes = []rules.Route{only}
	}
	if len(routes) == 0 {
		return errors.New("no rule matches this event; choose a target with --to")
	}

	again, err := db.Replay(ctx, original, routes, nil, *yes)
	var doubts *store.DoubtsError
	if errors.As(err, &doubts) {
		if !a.confirm(doubts.Doubts) {
			fmt.Fprintln(a.err, "Nothing was done.")
			return errReported
		}
		// The yes covers what was shown. If something else has happened while the
		// question was open, this fails instead of repeating it once more.
		again, err = db.Replay(ctx, original, routes, doubts.Doubts, false)
		if errors.As(err, &doubts) {
			return errors.New("this event was repeated meanwhile: nothing was done; look at it again")
		}
	}
	if err != nil {
		return err
	}
	var names, filtered []string
	for _, r := range routes {
		names = append(names, r.Target)
		if slices.ContainsFunc(c.Targets, func(t deliver.Target) bool { return t.Name == r.Target && t.OnlyIf != nil }) {
			filtered = append(filtered, r.Target)
		}
	}
	fmt.Fprintf(a.out, "Event %d repeats event %d. To: %s.\n", again, original.Number, strings.Join(names, ", "))
	if len(filtered) > 0 {
		fmt.Fprintf(a.out, "The configuration has an only_if, which may skip it, for: %s. If you changed the configuration, \"hermod up\" uses it after a restart. Follow the event with \"hermod show %d\".\n", strings.Join(filtered, ", "), again)
	}
	return nil
}

// confirm explains why a target could act twice, and asks.
func (a app) confirm(doubts []store.Doubt) bool {
	for _, d := range doubts {
		what := "already received it"
		if d.State == string(deliver.Uncertain) {
			what = "may have received it already"
		}
		fmt.Fprintf(a.err, "Careful: %s %s (event %d).\n", d.Target, what, d.Event)
	}
	fmt.Fprint(a.err, "Deliver it again? [y/N] ")
	answer, _ := bufio.NewReader(a.in).ReadString('\n')
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes"
}
