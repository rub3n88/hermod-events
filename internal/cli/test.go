package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/rub3n88/hermod-events/internal/config"
	"github.com/rub3n88/hermod-events/internal/deliver"
	"github.com/rub3n88/hermod-events/internal/event"
	"github.com/rub3n88/hermod-events/internal/receive"
	"github.com/rub3n88/hermod-events/internal/rules"
)

func (a app) test(args []string) error {
	f := a.flags("test", "<source>")
	dryRun := f.Bool("dry-run", false, "only show the exact text or JSON each target would receive")
	kind := f.String("type", "test", "`type` of the event")
	id := f.String("id", "", "`identifier` of the event (default: a new one)")
	path := f.String("file", "", "`file` used as is; --type and --id must match any values read from it (default: a short example)")
	positional, err := f.parse(args, 1)
	if err != nil {
		return err
	}
	c, err := config.Load(*f.dir, kinds)
	if err != nil {
		return err
	}
	name := positional[0]
	source, ok := c.Sources[name]
	if !ok {
		return fmt.Errorf("there is no source %q; there is: %s", name, strings.Join(slices.Sorted(maps.Keys(c.Sources)), ", "))
	}
	idSet := f.wasSet("id")
	if !idSet {
		*id = "test-" + rand.Text()
	}
	var body []byte
	if *path != "" {
		if body, err = os.ReadFile(*path); err != nil {
			return err
		}
	}
	now := time.Now()
	header, body := example(source, *id, *kind, body, now)
	for _, flag := range []struct{ name, value string }{{"--id", *id}, {"--type", *kind}} {
		// HTTP drops them on the way, so another value would arrive, or a bad signature.
		if strings.Trim(flag.value, " \t\r\n") != flag.value && inHeader(header, flag.value) {
			return usageError(flag.name + " starts or ends with a space, and it goes in a header, which does not keep it; remove the space")
		}
	}
	// Check what the entrance will read before previewing or sending anything.
	ev, err := source.Read(name, header, body, now)
	if err != nil {
		return err
	}
	if f.wasSet("type") && ev.Type != *kind {
		return usageError("--type does not match the event type; check the content and type_from")
	}
	if idSet && ev.ID != *id {
		return usageError("--id does not match the event identifier; check the content and id_from")
	}
	ev.Verified = source.Scheme != nil
	if *dryRun {
		return a.preview(c, ev, *path == "")
	}

	address := "http://" + c.Listen + "/in/" + name
	if source.Token != "" {
		address += "/" + source.Token
	}
	request, err := http.NewRequest(http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return errors.New("cannot build the request")
	}
	request.Header = header
	old := outdated(c)
	client := http.Client{Timeout: 30 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		// The error itself would print the address, which may hold a secret.
		if old {
			return fmt.Errorf("no answer from %s: %s", c.Listen, restartIt)
		}
		return fmt.Errorf("no answer from %s: is \"hermod up\" running in another terminal?", c.Listen)
	}
	defer response.Body.Close()
	var said struct{ Status string }
	_ = json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&said)
	if response.StatusCode != http.StatusOK {
		advice := ""
		if old {
			advice = "; " + restartIt
		} else if response.StatusCode == http.StatusNotFound {
			advice = fmt.Sprintf("; what answers at %s does not have this source, or has another secret in its address: check that it is \"hermod up\" with this folder and this configuration", c.Listen)
		}
		return fmt.Errorf("refused with code %d: %s%s", response.StatusCode, clean(said.Status), advice)
	}
	if old {
		// Last, after saying who gets the event: that is what may surprise.
		defer fmt.Fprintln(a.out, "Careful: "+restartIt+".")
	}
	if said.Status == "duplicate" {
		fmt.Fprintln(a.out, "Duplicate: an event with that identifier was already there, so nothing is delivered.")
		return nil
	}
	if ev.IDGenerated {
		fmt.Fprintln(a.out, "Stored; see \"hermod events\".")
		// Its number is not known here, so ask the configuration, not the database.
		if len(rules.Match(c.Rules, ev)) == 0 {
			fmt.Fprintln(a.out, "No rule in the configuration matches it.")
			a.suggestFile(*path == "")
		}
		return nil
	}
	db, err := openStore(c.Dir)
	if err != nil {
		return err
	}
	defer db.Close()
	number, err := db.Find(context.Background(), name, ev.ID)
	if err != nil {
		return err
	}
	stored, err := db.Event(context.Background(), number)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.out, "Stored as event %d. ", number)
	if len(stored.Deliveries) == 0 {
		fmt.Fprintln(a.out, "No rule matches it, so nobody will receive it.")
		a.suggestFile(*path == "")
		return nil
	}
	var names []string
	for _, d := range stored.Deliveries {
		names = append(names, d.Target)
	}
	fmt.Fprintf(a.out, "To: %s. Follow it with \"%s show %d\".\n", strings.Join(names, ", "), invoked(), number)
	return nil
}

// example makes the headers and, if there is none, the body of a test event, signed as
// the service would.
func example(s receive.Source, id, kind string, body []byte, now time.Time) (http.Header, []byte) {
	h := http.Header{"Content-Type": {"application/json"}}
	if body == nil {
		content := map[string]any{"message": "Hello from Hermod"}
		if s.ID.Path != "" {
			put(content, s.ID.Path, id)
		}
		if s.Type.Path != "" {
			put(content, s.Type.Path, kind)
		}
		body, _ = json.Marshal(content) // maps and strings always work
	}
	if s.ID.Header != "" {
		h.Set(s.ID.Header, id)
	}
	if s.Type.Header != "" {
		h.Set(s.Type.Header, kind)
	}
	if s.Scheme != nil {
		s.Scheme.Sign(h, id, body, now)
	}
	return h, body
}

func put(content map[string]any, path, value string) {
	key, rest, more := strings.Cut(path, ".")
	if !more {
		content[key] = value
		return
	}
	next, ok := content[key].(map[string]any)
	if !ok {
		next = map[string]any{}
		content[key] = next
	}
	put(next, rest, value)
}

func inHeader(h http.Header, value string) bool {
	for _, values := range h {
		if slices.Contains(values, value) {
			return true
		}
	}
	return false
}

// suggestFile helps when no rule matches: the short example lacks the fields of a real event.
func (a app) suggestFile(generatedBody bool) {
	if generatedBody {
		fmt.Fprintln(a.out, "If your rule uses where, try --file with an example that includes the fields it checks.")
	}
}

func (a app) preview(c *config.Config, ev event.Event, generatedBody bool) error {
	routes := rules.Match(c.Rules, ev)
	if len(routes) == 0 {
		fmt.Fprintln(a.out, "No rule matches this event: it would be stored, and nobody would receive it.")
		a.suggestFile(generatedBody)
		return nil
	}
	for _, t := range c.Targets {
		if slices.ContainsFunc(routes, func(r rules.Route) bool { return r.Target == t.Name }) {
			fmt.Fprintf(a.err, "== Input for the target %q. Nothing was sent. A real one has its own numbers and mark. ==\n", t.Name)
			if t.OnlyIf != nil {
				fmt.Fprintln(a.err, "== The configuration has an only_if for it, which was not run and may skip a real event. ==")
			}
			fmt.Fprint(a.out, deliver.Input(t, deliver.Item{Event: ev, Mark: rand.Text()}))
		}
	}
	return nil
}
