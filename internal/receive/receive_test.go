package receive

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rub3n88/hermod-events/internal/event"
	"github.com/rub3n88/hermod-events/internal/rules"
	"github.com/rub3n88/hermod-events/internal/signature"
)

type inbox struct {
	events  []event.Event
	routes  [][]rules.Route
	receipt Receipt
	err     error
}

func (i *inbox) Accept(_ context.Context, ev event.Event, routes []rules.Route) (Receipt, error) {
	if i.err != nil {
		return Receipt{}, i.err
	}
	i.events, i.routes = append(i.events, ev), append(i.routes, routes)
	return i.receipt, nil
}

const token = "an-invented-token-for-tests"

var signed = signature.HMAC{Header: "X-Signature", Key: []byte("invented")}

func post(t *testing.T, box *inbox, log io.Writer, path, body string, change func(http.Header)) *httptest.ResponseRecorder {
	t.Helper()
	h := &Handler{
		Sources: map[string]Source{
			"shop": {Scheme: signed, ID: Ref{Header: "X-Id"}, Type: Ref{Path: "kind"}},
			"open": {Token: token},
		},
		Rules: []rules.Rule{{Source: "shop", Types: []string{"paid"}, To: []string{"till"}}},
		Inbox: box, Log: slog.New(slog.NewTextHandler(log, nil)),
	}
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("X-Id", "1")
	signed.Sign(r.Header, "", []byte(body), time.Now())
	if change != nil {
		change(r.Header)
	}
	w := httptest.NewRecorder()
	h.Routes().ServeHTTP(w, r)
	return w
}

func TestStores(t *testing.T) {
	box := &inbox{}
	const body = " {\"kind\": \"paid\",  \"n\": 1}\n"
	if w := post(t, box, io.Discard, "/in/shop", body, nil); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	ev := box.events[0]
	if string(ev.Data) != body || ev.ID != "1" || ev.Type != "paid" || !ev.Verified || ev.IDGenerated {
		t.Errorf("stored %+v", ev)
	}
	if r := box.routes[0]; len(r) != 1 || r[0].Target != "till" {
		t.Errorf("routes %v", r)
	}
}

func TestWithoutIdentifierOrSignature(t *testing.T) {
	box := &inbox{}
	for range 2 {
		if w := post(t, box, io.Discard, "/in/open/"+token, "same text", nil); w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	a, b := box.events[0], box.events[1]
	if !a.IDGenerated || a.ID == b.ID || a.Verified {
		t.Errorf("got %+v and %+v", a, b)
	}
}

func TestRefuses(t *testing.T) {
	big := strings.Repeat("x", MaxBody+1)
	for name, c := range map[string]struct {
		path, body string
		change     func(http.Header)
		code       int
	}{
		"unknown source":  {"/in/nobody", "{}", nil, 404},
		"no token":        {"/in/open", "{}", nil, 404},
		"wrong token":     {"/in/open/guess", "{}", nil, 404},
		"token not asked": {"/in/shop/x", "{}", nil, 404},
		"no signature":    {"/in/shop", "{}", func(h http.Header) { h.Del("X-Signature") }, 401},
		"bad signature":   {"/in/shop", "{}", func(h http.Header) { h.Set("X-Signature", "00") }, 401},
		"too large":       {"/in/shop", big, nil, 413},
		"long identifier": {"/in/shop", "{}", func(h http.Header) { h.Set("X-Id", big[:600]) }, 400},
	} {
		box := &inbox{}
		if w := post(t, box, io.Discard, c.path, c.body, c.change); w.Code != c.code {
			t.Errorf("%s: code %d, want %d", name, w.Code, c.code)
		}
		if len(box.events) != 0 {
			t.Errorf("%s: stored", name)
		}
	}
}

// If it cannot be stored, the service must know, so that it sends it again.
func TestCannotStore(t *testing.T) {
	w := post(t, &inbox{err: errors.New("disk full")}, io.Discard, "/in/shop", "{}", nil)
	if w.Code != 503 || w.Header().Get("Retry-After") == "" {
		t.Errorf("code %d, headers %v", w.Code, w.Header())
	}
}

func TestLogHasNoContent(t *testing.T) {
	var log strings.Builder
	post(t, &inbox{}, &log, "/in/shop", `{"kind":"paid","name":"private-name"}`, nil)
	post(t, &inbox{}, &log, "/in/shop", `{"name":"private-name"}`, func(h http.Header) { h.Del("X-Signature") })
	post(t, &inbox{}, &log, "/in/open/"+token, "private-name", nil)
	post(t, &inbox{}, &log, "/in/open/"+token+"x", "private-name", nil)
	if s := log.String(); strings.Contains(s, "private-name") || strings.Contains(s, token) {
		t.Errorf("the log says too much:\n%s", s)
	}
}
