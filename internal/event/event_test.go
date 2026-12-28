package event

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestContent(t *testing.T) {
	for data, want := range map[string]any{
		`{"id":12345678901234567890}`: map[string]any{"id": json.Number("12345678901234567890")},
		`hello=world`:                 "hello=world",
		`{} {}`:                       "{} {}", // two values are not one JSON document
		``:                            "",
	} {
		if got := (Event{Data: []byte(data)}).Content(); !reflect.DeepEqual(got, want) {
			t.Errorf("Content(%q) = %#v, want %#v", data, got, want)
		}
	}
}

func TestLookup(t *testing.T) {
	content := Event{Data: []byte(`{"a":{"b":[{"c":"deep"},7]},"x.y":"dotted","n":null}`)}.Content()
	for path, want := range map[string]any{
		"a.b.0.c": "deep", "a.b.1": json.Number("7"), "x.y": "dotted", "n": nil,
	} {
		if got, ok := Lookup(content, path); !ok || got != want {
			t.Errorf("Lookup(%q) = %v, %v", path, got, ok)
		}
	}
	for _, path := range []string{"", "a.z", "a.b.2", "a.b.-1", "a.b.c", "x.y.z", "n.z"} {
		if got, ok := Lookup(content, path); ok {
			t.Errorf("Lookup(%q) found %v", path, got)
		}
	}
}
