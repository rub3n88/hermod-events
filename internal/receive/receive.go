// Package receive is the entrance: it takes webhooks over HTTP, checks who sent them,
// stores them, and only then answers that they were received.
package receive

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/rub3n88/hermod-events/internal/crash"
	"github.com/rub3n88/hermod-events/internal/event"
	"github.com/rub3n88/hermod-events/internal/rules"
	"github.com/rub3n88/hermod-events/internal/signature"
)

const (
	// MaxBody is the largest event accepted.
	MaxBody = 1 << 20
	// maxAttribute is the longest identifier or type accepted.
	maxAttribute = 512
)

// Source is a service that sends events.
type Source struct {
	Scheme signature.Scheme // nil if the service does not sign
	Token  string           // secret end of the address, when there is no signature
	ID     Ref
	Type   Ref
}

// Ref says where an attribute of the event is: in a header or in a field of the body.
type Ref struct{ Header, Path string }

func (r Ref) read(h http.Header, content func() any) string {
	if r.Header != "" {
		return h.Get(r.Header)
	}
	if r.Path == "" {
		return ""
	}
	switch v, _ := event.Lookup(content(), r.Path); v := v.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	}
	return ""
}

// Read builds the event a request carries. It does not check the signature.
func (s Source) Read(name string, h http.Header, body []byte, now time.Time) (event.Event, error) {
	ev := event.Event{Source: name, Time: now, ContentType: h.Get("Content-Type"), Data: body}
	var parsed any
	content := func() any {
		if parsed == nil {
			parsed = ev.Content()
		}
		return parsed
	}
	ev.ID = s.ID.read(h, content)
	ev.Type = s.Type.read(h, content)
	if len(ev.ID) > maxAttribute || len(ev.Type) > maxAttribute {
		return ev, fmt.Errorf("the identifier or the type is longer than %d bytes", maxAttribute)
	}
	if ev.ID == "" {
		ev.ID, ev.IDGenerated = "hermod-"+rand.Text(), true
	}
	return ev, nil
}

// Receipt says what became of an event that was offered to the inbox.
type Receipt struct {
	Number    int64
	Duplicate bool // it was already there; nothing was added
	Conflict  bool // it was already there, with different content
}

// Inbox stores events. Accept must not return before the event, and what has to be
// delivered of it, would survive a power cut.
type Inbox interface {
	Accept(ctx context.Context, ev event.Event, routes []rules.Route) (Receipt, error)
}

// Handler receives at POST /in/{source} and, for sources without signature,
// POST /in/{source}/{token}.
type Handler struct {
	Sources map[string]Source
	Rules   []rules.Rule
	Inbox   Inbox
	Stored  func() // called after each new event, if set
	Log     *slog.Logger
	Now     func() time.Time // for tests
}

// Routes returns the HTTP handler. GET /healthz only says that Hermod is listening.
func (h *Handler) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { answer(w, http.StatusOK, "hermod") })
	mux.HandleFunc("POST /in/{source}", h.receive)
	mux.HandleFunc("POST /in/{source}/{token}", h.receive)
	return mux
}

func (h *Handler) receive(w http.ResponseWriter, r *http.Request) {
	now := time.Now()
	if h.Now != nil {
		now = h.Now()
	}
	name, token := r.PathValue("source"), r.PathValue("token")
	source, ok := h.Sources[name]
	if !ok || subtle.ConstantTimeCompare([]byte(token), []byte(source.Token)) != 1 {
		// The same answer for both, so that nobody can look for names. The address is
		// not logged: it may hold a secret.
		h.Log.Warn("refused: unknown address")
		answer(w, http.StatusNotFound, "not found")
		return
	}
	log := h.Log.With("source", name)

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxBody))
	if err != nil {
		if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
			log.Error("refused: larger than the limit, so this event is not stored", "limit_bytes", MaxBody)
			answer(w, http.StatusRequestEntityTooLarge, "too large")
			return
		}
		log.Warn("refused: the body did not arrive whole")
		answer(w, http.StatusBadRequest, "incomplete body")
		return
	}
	crash.At("received")

	if source.Scheme != nil {
		if err := source.Scheme.Verify(r.Header, body, now); err != nil {
			log.Warn("refused: bad signature", "reason", err)
			answer(w, http.StatusUnauthorized, "bad signature")
			return
		}
	}
	ev, err := source.Read(name, r.Header, body, now)
	if err != nil {
		log.Error("refused, so this event is not stored", "reason", err)
		answer(w, http.StatusBadRequest, "bad identifier or type")
		return
	}
	ev.Verified = source.Scheme != nil

	routes := rules.Match(h.Rules, ev)
	// If the sender hangs up now, the event is stored all the same: a repeated one will
	// be recognised, a lost one would not.
	receipt, err := h.Inbox.Accept(context.WithoutCancel(r.Context()), ev, routes)
	if err != nil {
		log.Error("cannot store the event; the service should send it again", "error", err)
		w.Header().Set("Retry-After", "30")
		answer(w, http.StatusServiceUnavailable, "cannot store")
		return
	}
	crash.At("stored")

	log = log.With("event", receipt.Number, "type", ev.Type, "bytes", len(body), "verified", ev.Verified)
	switch {
	case receipt.Conflict:
		log.Warn("the service reused an identifier with other content; the first one is kept and this one is NOT delivered")
		answer(w, http.StatusOK, "duplicate")
		return
	case receipt.Duplicate:
		log.Info("duplicate, ignored")
		answer(w, http.StatusOK, "duplicate")
		return
	case len(routes) == 0:
		log.Warn("stored, but no rule matches: nobody will receive it")
	default:
		log.Info("stored", "targets", len(routes))
	}
	if h.Stored != nil {
		h.Stored()
	}
	answer(w, http.StatusOK, "stored")
}

func answer(w http.ResponseWriter, code int, status string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"status": status})
}
