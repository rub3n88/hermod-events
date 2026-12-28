// Package rules decides which targets receive an event. It looks at the source, the
// type and fields with an exact value, and at nothing else.
package rules

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rub3n88/hermod-events/internal/event"
)

// Rule sends the events that match to one or more targets.
type Rule struct {
	Source string
	Types  []string       // empty: any type
	Where  map[string]any // every field must have this value (string, bool or int64)
	To     []string
	// Expires is how long an event may wait for its target.
	Expires time.Duration
}

// Route is one target an event must reach.
type Route struct {
	Target  string
	Expires time.Duration
}

// Match returns the routes for an event. Every matching rule counts, but each target
// receives the event once: the first rule that names it wins.
func Match(all []Rule, ev event.Event) []Route {
	var routes []Route
	content := ev.Content()
	for _, r := range all {
		if !r.matches(ev, content) {
			continue
		}
		for _, target := range r.To {
			if !slices.ContainsFunc(routes, func(x Route) bool { return x.Target == target }) {
				routes = append(routes, Route{Target: target, Expires: r.Expires})
			}
		}
	}
	return routes
}

func (r Rule) matches(ev event.Event, content any) bool {
	if r.Source != ev.Source {
		return false
	}
	if len(r.Types) > 0 && !slices.Contains(r.Types, ev.Type) {
		return false
	}
	for path, want := range r.Where {
		got, ok := event.Lookup(content, path)
		if !ok || !equal(want, got) {
			return false
		}
	}
	return true
}

// equal compares a value from the configuration with one from the event. Types must
// agree: the text "1" is not the number 1.
func equal(want, got any) bool {
	n, isNumber := got.(json.Number)
	switch w := want.(type) {
	case int64:
		return isNumber && sameNumber(strconv.FormatInt(w, 10), n.String())
	case string:
		s, ok := got.(string)
		return ok && s == w
	case bool:
		b, ok := got.(bool)
		return ok && b == w
	}
	return false
}

// sameNumber compares two decimal numbers digit by digit, without rounding: 100, 100.0
// and 1e2 are the same, and two long identifiers that differ in the last digit are not.
func sameNumber(a, b string) bool {
	x, okX := parseDecimal(a)
	y, okY := parseDecimal(b)
	return okX && okY && x == y
}

// decimal is 0.digits × 10^exponent, with no zeros at either end of digits. Zero has no
// digits. Each number has only one such form.
type decimal struct {
	negative bool
	digits   string
	exponent int64
}

// parseDecimal reads a number written as in JSON.
func parseDecimal(s string) (decimal, bool) {
	s, negative := strings.CutPrefix(s, "-")
	mantissa, power := s, "0"
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		mantissa, power = s[:i], s[i+1:]
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return decimal{}, true
	}
	// 32 bits are far more than any real number needs, and leave room for the sums.
	exponent, err := strconv.ParseInt(power, 10, 32)
	if err != nil {
		return decimal{}, false
	}
	return decimal{
		negative: negative,
		digits:   strings.TrimRight(digits, "0"),
		exponent: exponent + int64(len(digits)) - int64(len(fraction)),
	}, true
}
