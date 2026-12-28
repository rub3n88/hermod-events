package rules

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/rub3n88/hermod-events/internal/event"
)

func TestMatch(t *testing.T) {
	ev := event.Event{Source: "shop", Type: "order.paid",
		Data: []byte(`{"total":100,"rate":1.5,"big":9007199254740993,"paid":true,"code":"1","customer":{"country":"ES"},"gone":null}`)}
	base := func(change func(*Rule)) []Rule {
		r := Rule{Source: "shop", To: []string{"a"}, Expires: time.Hour}
		change(&r)
		return []Rule{r}
	}
	where := func(path string, v any) []Rule {
		return base(func(r *Rule) { r.Where = map[string]any{path: v} })
	}
	for name, c := range map[string]struct {
		rules []Rule
		want  bool
	}{
		"any type":            {base(func(*Rule) {}), true},
		"type":                {base(func(r *Rule) { r.Types = []string{"x", "order.paid"} }), true},
		"other type":          {base(func(r *Rule) { r.Types = []string{"order"} }), false},
		"other source":        {base(func(r *Rule) { r.Source = "bank" }), false},
		"nested text":         {where("customer.country", "ES"), true},
		"other text":          {where("customer.country", "es"), false},
		"integer":             {where("total", int64(100)), true},
		"not a whole number":  {where("rate", int64(1)), false},
		"big integer":         {where("big", int64(9007199254740993)), true},
		"nearly the same big": {where("big", int64(9007199254740992)), false},
		"bool":                {where("paid", true), true},
		"text is not number":  {where("code", int64(1)), false},
		"number is not text":  {where("total", "100"), false},
		"null is nothing":     {where("gone", ""), false},
		"missing":             {where("nope", "x"), false},
	} {
		if got := len(Match(c.rules, ev)) == 1; got != c.want {
			t.Errorf("%s: match = %v", name, got)
		}
	}
}

func TestExactNumbers(t *testing.T) {
	const big = int64(9007199254740993) // the first integer a float64 cannot hold
	for _, c := range []struct {
		want int64
		got  string
		same bool
	}{
		{big, "9007199254740993", true},
		{big, "9007199254740993.0", true},
		{big, "9007199254740993e0", true},
		{big, "9.007199254740993E+15", true},
		{big, "9007199254740992", false},
		{big, "9007199254740992.0", false},
		{big, "9007199254740992e0", false},
		{big, "9007199254740993.1", false},
		{big, "-9007199254740993", false},
		{9223372036854775807, "9223372036854775807.0", true},
		{9223372036854775807, "9223372036854775808", false},
		{-9223372036854775808, "-9223372036854775808", true},
		{100, "1e2", true},
		{100, "1000e-1", true},
		{100, "10", false},
		{0, "-0.00e99999999999", true},
		{1, "0.1", false},
		{-25, "-2.50e1", true},
	} {
		if got := equal(c.want, json.Number(c.got)); got != c.same {
			t.Errorf("%v and %s: same = %v", c.want, c.got, got)
		}
	}
}

func TestMatchHugeExponent(t *testing.T) {
	ev := event.Event{Source: "s", Data: []byte(`{"n":1e999999999}`)}
	if r := Match([]Rule{{Source: "s", Where: map[string]any{"n": int64(1)}, To: []string{"a"}}}, ev); r != nil {
		t.Error(r)
	}
}

func TestMatchEachTargetOnce(t *testing.T) {
	got := Match([]Rule{
		{Source: "s", To: []string{"a", "b"}, Expires: 1},
		{Source: "s", To: []string{"b", "c"}, Expires: 2},
	}, event.Event{Source: "s"})
	want := []Route{{"a", 1}, {"b", 1}, {"c", 2}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
