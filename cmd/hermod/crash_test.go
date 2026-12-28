package main

import (
	"bytes"
	crand "crypto/rand"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/rub3n88/hermod-events/internal/signature"
	"github.com/rub3n88/hermod-events/internal/store"
)

// These tests kill the real program with SIGKILL and look at what is left. The binary is
// built with the tag "crashtest", which makes it kill itself at the point named in
// HERMOD_CRASH_AT. A normal build has no such code.

var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "hermod-crash")
	if err != nil {
		panic(err)
	}
	binary = filepath.Join(dir, "hermod")
	if out, err := exec.Command("go", "build", "-tags", "crashtest", "-o", binary, ".").CombinedOutput(); err != nil {
		panic(fmt.Sprintf("%v\n%s", err, out))
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

type world struct {
	t       *testing.T
	dir     string
	key     []byte       // its own, so that a process of another test refuses its events
	address atomic.Value // where the latest process receives
}

// newWorld prepares a source, a rule and a target. The target notes "start N", waits
// while the file "hold" exists, and notes "end N".
func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, dir: t.TempDir(), key: []byte(crand.Text())}
	w.address.Store("")
	w.write("secret", string(w.key))
	w.write("target.sh", `cd "$(dirname "$0")"
echo "start $HERMOD_EVENT" >> receipts
while [ -e hold ]; do sleep 0.05; done
echo "end $HERMOD_EVENT" >> receipts
`)
	w.write("config.toml", fmt.Sprintf(`listen = "127.0.0.1:0" # any free port; the log says which
[source.shop]
verify = { kind = "hmac-sha256", header = "X-Signature" }
secret = "file:secret"
id_from = "header:X-Id"
[[rule]]
source = "shop"
to = ["agent"]
[target.agent]
kind = "program"
command = ["/bin/sh", %q]
max_per_hour = 1000000
`, filepath.Join(w.dir, "target.sh")))
	return w
}

// filter adds an only_if to the target. It notes "look N", waits while the file
// "hold-filter" exists, and ends with a code.
func (w *world) filter(code int) {
	w.t.Helper()
	w.write("filter.sh", fmt.Sprintf(`cd "$(dirname "$0")"
echo "look $HERMOD_EVENT" >> looks
while [ -e hold-filter ]; do sleep 0.05; done
exit %d
`, code))
	config, err := os.ReadFile(filepath.Join(w.dir, "config.toml"))
	if err != nil {
		w.t.Fatal(err)
	}
	w.write("config.toml", string(config)+fmt.Sprintf("only_if = [\"/bin/sh\", %q]\n", filepath.Join(w.dir, "filter.sh")))
}

// reject makes the target refuse everything.
func (w *world) reject() {
	w.t.Helper()
	w.write("target.sh", `cd "$(dirname "$0")"
cat
echo "start $HERMOD_EVENT" >> receipts
exit 1
`)
}

// alert adds an alert. It adds its text to the file "alerts", waits while the file
// "hold-alert" exists, and ends with a code.
func (w *world) alert(code int) {
	w.t.Helper()
	w.write("alert.sh", fmt.Sprintf(`cat >> alerts
while [ -e hold-alert ]; do sleep 0.05; done
exit %d
`, code))
	config, err := os.ReadFile(filepath.Join(w.dir, "config.toml"))
	if err != nil {
		w.t.Fatal(err)
	}
	if !strings.HasPrefix(string(config), "alert = ") {
		w.write("config.toml", "alert = [\"/bin/sh\", \"alert.sh\"]\n"+string(config))
	}
}

func (w *world) alerts() string {
	data, _ := os.ReadFile(filepath.Join(w.dir, "alerts"))
	return string(data)
}

func (w *world) looks() int {
	data, _ := os.ReadFile(filepath.Join(w.dir, "looks"))
	return strings.Count(string(data), "look 1\n")
}

func (w *world) write(name, text string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.dir, name), []byte(text), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

type process struct {
	cmd  *exec.Cmd
	log  output
	done chan struct{}
}

// output is a buffer that can be read while the process writes.
type output struct {
	mu   sync.Mutex
	text strings.Builder
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.String()
}

func (w *world) up(crashAt string) *process {
	w.t.Helper()
	p := &process{cmd: exec.Command(binary, "up", "--dir", w.dir), done: make(chan struct{})}
	p.cmd.Env = append(os.Environ(), "HERMOD_CRASH_AT="+crashAt)
	p.cmd.Stderr = &p.log
	p.cmd.WaitDelay = time.Second
	if err := p.cmd.Start(); err != nil {
		w.t.Fatal(err)
	}
	go func() { _ = p.cmd.Wait(); close(p.done) }()
	w.t.Cleanup(p.kill)
	return p
}

func (p *process) kill() {
	_ = p.cmd.Process.Kill()
	<-p.done
}

func (w *world) waitDead(p *process) {
	w.t.Helper()
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		w.t.Fatal("the process did not die where it should")
	}
	if s := p.cmd.ProcessState.Sys().(syscall.WaitStatus); !s.Signaled() || s.Signal() != syscall.SIGKILL {
		w.t.Fatalf("ended as %v:\n%s", p.cmd.ProcessState, p.log.String())
	}
}

// send makes one try, as a service would. It reports whether Hermod confirmed.
func (w *world) send(id string) bool {
	body := []byte(`{"id":"` + id + `"}`)
	r, _ := http.NewRequest(http.MethodPost, w.address.Load().(string)+"/in/shop", bytes.NewReader(body))
	r.Header.Set("X-Id", id)
	signature.HMAC{Header: "X-Signature", Key: w.key}.Sign(r.Header, "", body, time.Now())
	client := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	response, err := client.Do(r)
	if err != nil {
		return false
	}
	_ = response.Body.Close()
	return response.StatusCode == http.StatusOK
}

var listening = regexp.MustCompile(`address=(http://\S+)/in/shop`)

// waitUp waits until this very process receives.
func (w *world) waitUp(p *process) {
	w.t.Helper()
	w.until("receiving", func() bool { return w.find(p) })
}

func (w *world) find(p *process) bool {
	m := listening.FindStringSubmatch(p.log.String())
	if m != nil {
		w.address.Store(m[1])
	}
	return m != nil
}

func (w *world) until(what string, ok func() bool) {
	w.t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			w.t.Fatalf("waited too long: %s", what)
		}
	}
}

func (w *world) receipts() string {
	data, _ := os.ReadFile(filepath.Join(w.dir, "receipts"))
	return string(data)
}

func (w *world) records() []store.Record {
	w.t.Helper()
	db, err := store.Open(filepath.Join(w.dir, "hermod.db"))
	if err != nil {
		w.t.Fatal(err)
	}
	defer db.Close()
	records, err := db.Events(w.t.Context(), "", 100000)
	if err != nil {
		w.t.Fatal(err)
	}
	return records
}

// settled waits until nothing is on its way.
func (w *world) settled() []store.Record {
	w.t.Helper()
	var records []store.Record
	w.until("everything settled", func() bool {
		records = w.records()
		for _, r := range records {
			for _, d := range r.Deliveries {
				if d.State == store.Waiting || d.State == store.Sending {
					return false
				}
			}
		}
		return true
	})
	return records
}

func TestKilledAtEachStep(t *testing.T) {
	const none = -1
	for _, c := range []struct {
		point     string
		filter    int    // exit code of only_if
		confirmed bool   // the service was told that the event was received
		stored    int    // events in the database after the crash
		state     string // of the event in the end
		receipts  string // what the target noted, in total
		alerts    int    // how many times the owner was told
	}{
		{"received", none, false, 0, "delivered", "start 1\nend 1\n", 0},
		{"storing", none, false, 0, "delivered", "start 1\nend 1\n", 0},
		{"stored", none, false, 1, "delivered", "start 1\nend 1\n", 0},
		{"after-filter", 0, true, 1, "delivered", "start 1\nend 1\n", 0},
		{"after-filter", 10, true, 1, "skipped", "", 0},
		{"after-filtered", 10, true, 1, "skipped", "", 0},
		{"before-begin", none, true, 1, "delivered", "start 1\nend 1\n", 0},
		{"before-delivery", none, true, 1, "uncertain", "", 1},
		{"after-delivery", none, true, 1, "uncertain", "start 1\nend 1\n", 1},
		{"after-finish", none, true, 1, "delivered", "start 1\nend 1\n", 0},
		{"before-alert", none, true, 1, "rejected", "start 1\n", 1},
		{"after-alert", none, true, 1, "rejected", "start 1\n", 2}, // better twice than never
		{"after-told", none, true, 1, "rejected", "start 1\n", 1},
	} {
		name := c.point
		if c.filter != none {
			name = fmt.Sprintf("%s-%d", c.point, c.filter)
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			if c.filter != none {
				w.filter(c.filter)
			}
			if c.state == "rejected" {
				w.reject()
			}
			w.alert(0)
			first := w.up(c.point)
			w.waitUp(first)
			confirmed := w.send("a")
			w.waitDead(first)
			// Delivery starts as soon as the event is stored, so a death there may come
			// before the answer. What is never allowed is an answer with nothing stored.
			if confirmed && !c.confirmed {
				t.Error("confirmed an event that was not finished")
			}
			records := w.records()
			if len(records) != c.stored {
				t.Fatalf("%d events stored, want %d", len(records), c.stored)
			}

			second := w.up("")
			w.waitUp(second)
			if !confirmed && !w.send("a") { // the service tries again
				t.Fatal("refused the second time")
			}
			records = w.settled()
			if len(records) != 1 || len(records[0].Deliveries) != 1 || records[0].Deliveries[0].State != c.state {
				t.Errorf("got %+v, want one event, %s", records, c.state)
			}
			if c.alerts > 0 && c.point != "after-told" {
				w.until("the owner was told", func() bool { return strings.Contains(second.log.String(), "alert given") })
			}
			// Another restart changes nothing: what is uncertain is not repeated.
			second.kill()
			third := w.up("")
			w.waitUp(third)
			time.Sleep(2500 * time.Millisecond) // longer than the engine sleeps
			if got := w.receipts(); got != c.receipts {
				t.Errorf("the target noted %q, want %q", got, c.receipts)
			}
			third.kill()
			if got := strings.Count(w.alerts(), "event 1 from shop to agent: "+c.state+", "); got != c.alerts || got != strings.Count(w.alerts(), "\nevent ") {
				t.Errorf("%d alerts, want %d:\n%s", got, c.alerts, w.alerts())
			}
			// Asked again only if its answer had not been written down.
			looks := map[string]int{"after-filter": 2, "after-filtered": 1}[c.point]
			if got := w.looks(); got != looks {
				t.Errorf("the filter ran %d times, want %d", got, looks)
			}
			if said := strings.Contains(second.log.String(), "UNCERTAIN"); said != (c.state == "uncertain") {
				t.Errorf("warned about it: %v\n%s", said, second.log.String())
			}
		})
	}
}

func TestKilledDuringDelivery(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.write("hold", "")
	first := w.up("")
	w.waitUp(first)
	if !w.send("a") || !w.send("b") {
		t.Fatal("refused")
	}
	w.until("the target started", func() bool { return w.receipts() != "" })
	first.kill()
	if err := os.Remove(filepath.Join(w.dir, "hold")); err != nil {
		t.Fatal(err)
	}

	second := w.up("")
	records := w.settled() // newest first
	second.kill()
	if b, a := records[0].Deliveries[0].State, records[1].Deliveries[0].State; a != "uncertain" || b != "delivered" {
		t.Errorf("a is %s and b is %s", a, b)
	}
	for _, line := range []string{"start 1\n", "start 2\n"} {
		if n := strings.Count(w.receipts(), line); n != 1 {
			t.Errorf("%q happened %d times", line, n)
		}
	}
	if !strings.Contains(second.log.String(), "hermod replay 1") {
		t.Errorf("does not say what to do:\n%s", second.log.String())
	}

	// A person decides to repeat it: only with a clear yes.
	replay := func(args ...string) error {
		return exec.Command(binary, append([]string{"replay", "1", "--dir", w.dir}, args...)...).Run()
	}
	if replay() == nil {
		t.Error("repeated an uncertain event without asking")
	}
	if err := replay("--yes"); err != nil {
		t.Error(err)
	}
	third := w.up("")
	records = w.settled()
	third.kill()
	if records[0].ReplayOf != 1 || records[0].Deliveries[0].State != "delivered" {
		t.Errorf("the replay is %+v", records[0])
	}
}

// The filter only looks, so dying while it runs leaves nothing uncertain.
func TestKilledDuringFilter(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.filter(0)
	w.write("hold-filter", "")
	first := w.up("")
	w.waitUp(first)
	if !w.send("a") {
		t.Fatal("refused")
	}
	w.until("the filter started", func() bool { return w.looks() == 1 })
	first.kill()
	if d := w.records()[0].Deliveries[0]; d.State != store.Waiting || len(d.Attempts) != 0 {
		t.Errorf("after the death: %+v", d)
	}
	if err := os.Remove(filepath.Join(w.dir, "hold-filter")); err != nil {
		t.Fatal(err)
	}
	second := w.up("")
	records := w.settled()
	second.kill()
	if got := records[0].Deliveries[0].State; got != "delivered" || w.receipts() != "start 1\nend 1\n" || w.looks() != 2 {
		t.Errorf("%s, noted %q, %d looks", got, w.receipts(), w.looks())
	}
	if strings.Contains(second.log.String(), "UNCERTAIN") {
		t.Errorf("uncertain:\n%s", second.log.String())
	}
}

// The most important case: the delivery was cut off while nobody was looking. The owner is
// told in the end, however many times Hermod dies before it can, and nothing is delivered
// again.
func TestKilledDuringAlert(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.alert(0)
	w.write("hold", "")
	first := w.up("")
	w.waitUp(first)
	if !w.send("a") {
		t.Fatal("refused")
	}
	w.until("the target started", func() bool { return w.receipts() != "" })
	first.kill()

	w.waitDead(w.up("before-alert"))
	if w.alerts() != "" {
		t.Fatal("told too early")
	}
	w.write("hold-alert", "")
	third := w.up("")
	w.until("the alert started", func() bool { return w.alerts() != "" })
	third.kill()
	if err := os.Remove(filepath.Join(w.dir, "hold-alert")); err != nil {
		t.Fatal(err)
	}

	told := func(times int) func() bool {
		return func() bool { return strings.Count(w.alerts(), "event 1 from shop to agent: uncertain, ") == times }
	}
	fourth := w.up("")
	w.until("told again", told(2))
	w.until("written", func() bool { return strings.Contains(fourth.log.String(), "alert given") })
	fourth.kill()
	last := w.up("")
	w.waitUp(last)
	time.Sleep(2500 * time.Millisecond)
	last.kill()
	if !told(2)() || w.receipts() != "start 1\n" || w.records()[0].Deliveries[0].State != "uncertain" {
		t.Errorf("the target noted %q, and the owner was told:\n%s", w.receipts(), w.alerts())
	}
}

// Hermod dies while it waits to try a failed alert again. The next start does not wait.
func TestKilledBetweenAlerts(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.reject()
	w.alert(1)
	first := w.up("")
	w.waitUp(first)
	if !w.send("a") {
		t.Fatal("refused")
	}
	w.until("the alert failed", func() bool { return strings.Contains(first.log.String(), "the alert failed") })
	first.kill()
	w.alert(0)
	second := w.up("")
	w.until("told", func() bool { return strings.Contains(second.log.String(), "alert given") })
	second.kill()
	if n := strings.Count(w.alerts(), "event 1 from shop to agent: rejected, "); n != 2 || w.receipts() != "start 1\n" {
		t.Errorf("the target noted %q, and the owner was told:\n%s", w.receipts(), w.alerts())
	}
}

// Without an alert, nothing is noted, and what was pending is cancelled, not in silence.
// Putting it back starts from zero.
func TestAlertRemovedAndPutBack(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.reject()
	config := func() string {
		data, err := os.ReadFile(filepath.Join(w.dir, "config.toml"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	without := config()
	w.alert(1)
	with := config()
	run := func(id, logged string) string {
		t.Helper()
		p := w.up("")
		w.waitUp(p)
		if !w.send(id) {
			t.Fatal("refused")
		}
		w.until(logged, func() bool { return strings.Contains(p.log.String(), logged) })
		p.kill()
		return p.log.String()
	}
	run("a", "the alert failed")
	w.write("config.toml", without)
	if log := run("b", "rejected by the target"); !strings.Contains(log, "is cancelled") || !strings.Contains(log, "deliveries=1\n") {
		t.Errorf("it does not say that one alert was cancelled:\n%s", log)
	}
	if log := run("c", "rejected by the target"); strings.Contains(log, "is cancelled") {
		t.Errorf("without an alert there was nothing to cancel:\n%s", log)
	}
	w.write("config.toml", with)
	w.alert(0)
	w.write("alerts", "")
	run("d", "alert given")
	if got := w.alerts(); !strings.HasPrefix(got, "1 delivery needs") || !strings.Contains(got, "\nevent 4 ") || strings.Count(got, "\nevent ") != 1 {
		t.Errorf("the owner was told:\n%s", got)
	}
}

// age makes everything in a table 31 days older.
func (w *world) age(table, column string) {
	w.t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(w.dir, "hermod.db"))
	if err != nil {
		w.t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(fmt.Sprintf("UPDATE %s SET %[2]s = %[2]s - ?", table, column), 31*24*60*60*1000); err != nil {
		w.t.Fatal(err)
	}
}

// What Hermod gives up on is in the log before it is deleted. If it dies in between, the
// next start says it again.
func TestKilledWhileGivingUp(t *testing.T) {
	for point, says := range map[string]string{"before-cancel": "is cancelled", "before-drop": "gives up on it"} {
		t.Run(point, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.reject()
			without, err := os.ReadFile(filepath.Join(w.dir, "config.toml"))
			if err != nil {
				t.Fatal(err)
			}
			w.alert(1)
			first := w.up("")
			w.waitUp(first)
			if !w.send("a") || !w.send("b") {
				t.Fatal("refused")
			}
			w.settled()
			w.until("the alert failed", func() bool { return strings.Contains(first.log.String(), "the alert failed") })
			first.kill()
			w.write("alerts", "")
			if point == "before-cancel" {
				w.write("config.toml", string(without))
			} else {
				w.age("alerts", "time")
			}
			pending := func() int {
				db, err := store.Open(filepath.Join(w.dir, "hermod.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				p, err := db.Untold(t.Context(), 10)
				if err != nil {
					t.Fatal(err)
				}
				return len(p.Items)
			}

			second := w.up(point)
			w.waitDead(second)
			if n := pending(); n != 2 {
				t.Errorf("%d pending after the death, want 2", n)
			}
			third := w.up("")
			w.until("given up", func() bool { return pending() == 0 })
			third.kill()
			for _, p := range []*process{second, third} {
				if log := p.log.String(); strings.Count(log, says) != 1 || !strings.Contains(log, " deliveries=2\n") {
					t.Errorf("it does not say that it gives up on two:\n%s", log)
				}
			}
			if w.alerts() != "" {
				t.Errorf("told all the same:\n%s", w.alerts())
			}
		})
	}
}

// After a month, the same identifier is a new event and is delivered, though the old one
// could never be told. The alert outlives its event, and is given up 30 days after it was
// noted, with a line in the log.
func TestAlertAfterAMonth(t *testing.T) {
	for _, old := range []bool{false, true} {
		t.Run(fmt.Sprintf("old=%v", old), func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.reject()
			w.alert(1)
			first := w.up("")
			w.waitUp(first)
			if !w.send("a") {
				t.Fatal("refused")
			}
			w.until("the alert failed", func() bool { return strings.Contains(first.log.String(), "the alert failed") })
			first.kill()

			w.age("events", "time")
			w.age("deliveries", "updated")
			if old {
				w.age("alerts", "time")
			}

			w.alert(0)
			w.write("alerts", "")
			second := w.up("")
			w.waitUp(second)
			if !old {
				w.until("told", func() bool { return strings.Contains(second.log.String(), "alert given") })
			}
			if !w.send("a") {
				t.Fatal("refused")
			}
			w.until("delivered", func() bool { return w.receipts() == "start 1\nstart 2\n" })
			if old {
				w.until("told", func() bool { return strings.Contains(second.log.String(), "alert given") })
			}
			second.kill()
			if gone := strings.Contains(second.log.String(), "gives up on it\" deliveries=1\n"); gone != old {
				t.Errorf("gave up: %v\n%s", gone, second.log.String())
			}
			if told := strings.Contains(w.alerts(), "event 1 "); told == old {
				t.Errorf("the owner was told:\n%s", w.alerts())
			}
		})
	}
}

// An alert that fails, or never ends, holds back no delivery. Many failures start one
// program. And nothing that the sender chose reaches it, nor the log.
func TestAlertDoesNotDisturb(t *testing.T) {
	for _, endless := range []bool{false, true} {
		t.Run(fmt.Sprintf("endless=%v", endless), func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.reject()
			w.alert(1)
			if endless {
				w.write("hold-alert", "")
			}
			config, err := os.ReadFile(filepath.Join(w.dir, "config.toml"))
			if err != nil {
				t.Fatal(err)
			}
			w.write("config.toml", strings.Replace(string(config), "id_from = ", "type_from = \"body:id\"\nid_from = ", 1))
			p := w.up("")
			w.waitUp(p)
			const events = 30
			for i := range events {
				if !w.send(fmt.Sprintf("FROM-OUTSIDE-%d", i)) {
					t.Fatal("refused")
				}
				if i == 0 {
					w.until("the alert started", func() bool { return w.alerts() != "" })
				}
			}
			for _, r := range w.settled() {
				if d := r.Deliveries[0]; d.State != "rejected" || len(d.Attempts) != 1 {
					t.Errorf("event %d: %+v", r.Number, d)
				}
			}
			if n := strings.Count(w.alerts(), "To know more"); n != 1 || strings.Contains(w.alerts(), "OUTSIDE") {
				t.Errorf("%d alerts:\n%s", n, w.alerts())
			}
			if !endless {
				w.until("the failure is in the log", func() bool { return strings.Contains(p.log.String(), "the alert failed") })
			}
			// The type is allowed in the log, and only there.
			log := regexp.MustCompile(` type=FROM-OUTSIDE-\d+`).ReplaceAllString(p.log.String(), "")
			if strings.Contains(log, "OUTSIDE") {
				t.Errorf("content in the log:\n%s", log)
			}
			// It stops like the other programs: at once, if asked twice.
			_ = p.cmd.Process.Signal(os.Interrupt)
			time.Sleep(200 * time.Millisecond)
			_ = p.cmd.Process.Signal(os.Interrupt)
			select {
			case <-p.done:
			case <-time.After(10 * time.Second):
				t.Fatal("does not stop")
			}
			if err := os.Remove(filepath.Join(w.dir, "hold-alert")); endless && err != nil {
				t.Fatal(err)
			}
			// The rest was only waiting: the next start tells it all, together.
			w.write("alert.sh", "cat >> alerts")
			next := w.up("")
			w.until("told", func() bool { return strings.Contains(next.log.String(), "alert given") })
			if !strings.Contains(w.alerts(), fmt.Sprintf("%d deliveries need a person: %d rejected\n", events, events)) {
				t.Errorf("alerts:\n%s", w.alerts())
			}
		})
	}
}

// Kills at random moments, while a service sends and insists until it is confirmed.
func TestKilledAtRandom(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	const events, kills = 60, 25
	var wg sync.WaitGroup
	for s := range 3 {
		wg.Go(func() {
			for i := range events / 3 {
				id := fmt.Sprintf("%d-%d", s, i)
				for !w.send(id) {
					time.Sleep(5 * time.Millisecond)
				}
				time.Sleep(time.Duration(rand.IntN(100)) * time.Millisecond)
			}
		})
	}
	for range kills {
		p := w.up("")
		// Not waitUp: it must also be possible to die before receiving anything.
		for end := time.Now().Add(time.Duration(50+rand.IntN(250)) * time.Millisecond); time.Now().Before(end); {
			w.find(p)
			time.Sleep(5 * time.Millisecond)
		}
		p.kill()
	}
	last := w.up("")
	w.waitUp(last)
	wg.Wait()
	records := w.settled()
	last.kill()

	if len(records) != events {
		t.Errorf("%d events stored, want %d", len(records), events)
	}
	uncertain, receipts := 0, w.receipts()
	for _, r := range records {
		started := strings.Count(receipts, fmt.Sprintf("start %d\n", r.Number))
		switch state := r.Deliveries[0].State; {
		case state == "delivered" && started == 1:
		case state == "uncertain" && started <= 1:
			uncertain++
		default:
			t.Errorf("event %d is %s and the target started %d times", r.Number, state, started)
		}
	}
	if uncertain > kills {
		t.Errorf("%d uncertain with %d kills", uncertain, kills)
	}
	t.Logf("%d events, %d kills: %d delivered, %d uncertain", events, kills, len(records)-uncertain, uncertain)
}

// Two processes with the same folder would deliver twice.
func TestOnlyOneUp(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.waitUp(w.up(""))
	out, err := exec.Command(binary, "up", "--dir", w.dir).CombinedOutput()
	if err == nil || !strings.Contains(string(out), "already running") {
		t.Errorf("got %v: %s", err, out)
	}
}

// A normal stop lets the delivery under way finish; a second signal interrupts it.
func TestStop(t *testing.T) {
	for _, impatient := range []bool{false, true} {
		t.Run(fmt.Sprintf("impatient=%v", impatient), func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.write("hold", "")
			p := w.up("")
			w.waitUp(p)
			if !w.send("a") {
				t.Fatal("refused")
			}
			w.until("the target started", func() bool { return w.receipts() != "" })
			_ = p.cmd.Process.Signal(os.Interrupt)
			time.Sleep(200 * time.Millisecond)
			want := "delivered"
			if impatient {
				want = "uncertain"
				_ = p.cmd.Process.Signal(os.Interrupt)
			} else if err := os.Remove(filepath.Join(w.dir, "hold")); err != nil {
				t.Fatal(err)
			}
			select {
			case <-p.done:
			case <-time.After(10 * time.Second):
				t.Fatal("does not stop")
			}
			if code := p.cmd.ProcessState.ExitCode(); code != 0 {
				t.Errorf("exit code %d\n%s", code, p.log.String())
			}
			if got := w.records()[0].Deliveries[0].State; got != want {
				t.Errorf("the event is %s, want %s", got, want)
			}
		})
	}
}
