// Package event defines what travels through Hermod: one event, as the service sent it.
//
// The attributes follow CloudEvents 1.0 (id, source, type, time, data). The content is
// never translated: Data holds the exact bytes that were received.
package event

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"
)

// Event is one event from one source. Source and ID together identify it: two events
// that share both are the same event.
type Event struct {
	// Number is the short local name of a stored event, the one people type.
	Number int64

	Source      string // name of the source in the owner's configuration
	ID          string // identifier given by the service
	Type        string // may be empty: not every service has types
	Time        time.Time
	ContentType string
	Data        []byte

	// IDGenerated is set when the service gave no identifier and Hermod made one up.
	// Such an event can never be recognised as a duplicate.
	IDGenerated bool
	// Verified is set when a signature over the exact body was checked.
	Verified bool
	// ReplayOf is the number of the event this one repeats, or zero.
	ReplayOf int64
}

// Content is the parsed form of Data: the JSON value or, if it is not JSON, a string.
// Numbers stay as json.Number so that long identifiers keep every digit.
func (e Event) Content() any {
	if v, err := parseJSON(e.Data); err == nil {
		return v
	}
	return string(e.Data)
}

func parseJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("more than one JSON value")
	}
	return v, nil
}

// Lookup finds a value by its dotted path, such as "customer.name" or "lines.0.price".
// A key that itself contains dots is found by its full name.
func Lookup(content any, path string) (any, bool) {
	switch v := content.(type) {
	case map[string]any:
		if found, ok := v[path]; ok {
			return found, true
		}
		key, rest, more := strings.Cut(path, ".")
		if next, ok := v[key]; ok && more {
			return Lookup(next, rest)
		}
	case []any:
		key, rest, more := strings.Cut(path, ".")
		i, err := strconv.Atoi(key)
		if err != nil || i < 0 || i >= len(v) {
			return nil, false
		}
		if !more {
			return v[i], true
		}
		return Lookup(v[i], rest)
	}
	return nil, false
}
