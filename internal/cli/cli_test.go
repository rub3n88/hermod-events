package cli

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rub3n88/hermod-events/internal/config"
	"github.com/rub3n88/hermod-events/internal/deliver"
	"github.com/rub3n88/hermod-events/internal/event"
	"github.com/rub3n88/hermod-events/internal/program"
	"github.com/rub3n88/hermod-events/internal/receive"
	"github.com/rub3n88/hermod-events/internal/rules"
	"github.com/rub3n88/hermod-events/internal/store"
)

func hermod(t *testing.T, dir, input string, args ...string) (code int, out, errOut string) {
	t.Helper()
	var o, e strings.Builder
	code = Run(append(args, "--dir", dir), strings.NewReader(input), &o, &e)
	return code, o.String(), e.String()
}

// newDir runs init and moves the example to a free port.
func newDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	if code, _, e := hermod(t, dir, "", "init"); code != 0 {
		t.Fatal(e)
	}
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer free.Close()
	edit(t, dir, `listen = "127.0.0.1:8787"`, `listen = "`+free.Addr().String()+`"`)
	return dir
}

func edit(t *testing.T, dir, old, new string) {
	t.Helper()
	text, err := os.ReadFile(config.File(dir))
	if err != nil || !strings.Contains(string(text), old) {
		t.Fatalf("%q is not in the configuration (%v)", old, err)
	}
	if err := os.WriteFile(config.File(dir), []byte(strings.Replace(string(text), old, new, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestInitKeepsWhatThereIs(t *testing.T) {
	dir := newDir(t)
	before, _ := os.ReadFile(config.File(dir))
	if code, _, _ := hermod(t, dir, "", "init"); code == 0 {
		t.Error("a second init succeeds")
	}
	if after, _ := os.ReadFile(config.File(dir)); string(after) != string(before) {
		t.Error("init changed the configuration")
	}
}

// Every commented example in the configuration must be valid once uncommented.
func TestExamplesInConfiguration(t *testing.T) {
	dir := newDir(t)
	text, _ := os.ReadFile(config.File(dir))
	var lines []string
	for line := range strings.Lines(string(text)) {
		bare := strings.TrimPrefix(line, "# ")
		if strings.HasPrefix(bare, "[") || strings.Contains(bare, " = ") {
			line = bare
		}
		lines = append(lines, line)
	}
	if err := os.WriteFile(config.File(dir), []byte(strings.Join(lines, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"github", "holded"} {
		if err := os.WriteFile(filepath.Join(dir, "secrets", name+".secret"), []byte("invented"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c, err := config.Load(dir, kinds)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Sources) != 3 || len(c.Rules) != 2 || len(c.Targets) != 3 || c.Targets[2].OnlyIf == nil || c.Alert == nil {
		t.Errorf("got %d sources, %d rules, %d targets", len(c.Sources), len(c.Rules), len(c.Targets))
	}
	issue := filepath.Join(dir, "issue.json")
	if err := os.WriteFile(issue, []byte(`{"action":"opened","issue":{"title":"It fails"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, e := hermod(t, dir, "", "test", "github", "--type", "issues", "--file", issue, "--dry-run")
	if code != 0 || !strings.Contains(out, `"issue.title": "It fails"`) {
		t.Errorf("code %d\n%s%s", code, out, e)
	}
	code, out, e = hermod(t, dir, "", "test", "github", "--type", "issues", "--dry-run")
	if code != 0 || !strings.Contains(out, "No rule") || !strings.Contains(out, "--file") {
		t.Errorf("missing advice for a rule with fields: %d %s%s", code, out, e)
	}
}

func TestFileMustMatchExplicitFlags(t *testing.T) {
	dir := newDir(t)
	edit(t, dir, "[source.hello]", "[source.hello]\nid_from = \"body:event.id\"")
	path := filepath.Join(dir, "event.json")
	if err := os.WriteFile(path, []byte(`{"type":"greeting","event":{"id":42}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	testFile := func(flags ...string) (int, string, string) {
		return hermod(t, dir, "", append([]string{"test", "hello", "--file", path}, flags...)...)
	}
	for _, flags := range [][]string{nil, {"--type", "greeting", "--id", "42"}} {
		code, _, e := testFile(append(flags, "--dry-run")...)
		if code != 0 {
			t.Errorf("%v: %s", flags, e)
		}
	}
	for _, flags := range [][]string{
		{"--type", "test", "--dry-run"}, {"--id", "43", "--dry-run"},
		{"--type", "other"}, {"--id", "43"}, {"--id", "", "--dry-run"},
	} {
		code, out, e := testFile(flags...)
		if code != 2 || out != "" || !strings.Contains(e, flags[0]) || strings.Contains(e, "greeting") || strings.Contains(e, "42") {
			t.Errorf("%v: expected a flag error without event data, got code %d", flags, code)
		}
	}
	if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--id", "--type"} {
		if code, _, e := testFile("--dry-run", flag, "missing"); code != 2 || !strings.Contains(e, flag) {
			t.Errorf("missing field for %s: got code %d", flag, code)
		}
	}
}

// HTTP removes spaces around a header, so the event would be stored with another value.
func TestSpacesThatAHeaderLoses(t *testing.T) {
	dir := newDir(t)
	const inHeaders = "[source.hello]\nid_from = \"header:X-Id\"\ntype_from = \"header:X-Type\""
	edit(t, dir, `kind = "standard-webhooks"`, `kind = "hmac-sha256", header = "X-Signature"`)
	edit(t, dir, "[source.hello]", inHeaders)
	for _, flag := range []string{"--id", "--type"} {
		for _, value := range []string{" x", "x ", "\tx", " "} {
			for _, more := range [][]string{nil, {"--dry-run"}} {
				code, out, e := hermod(t, dir, "", append([]string{"test", "hello", flag, value}, more...)...)
				if code != 2 || out != "" || !strings.Contains(e, flag+" starts or ends with a space") {
					t.Errorf("%s %q %v: code %d, %s%s", flag, value, more, code, out, e)
				}
			}
		}
		if code, _, e := hermod(t, dir, "", "test", "hello", flag, "x y", "--dry-run"); code != 0 {
			t.Errorf("%s with a space inside: %s", flag, e)
		}
	}
	// The body keeps them.
	edit(t, dir, inHeaders, "[source.hello]\nid_from = \"body:id\"\ntype_from = \"body:type\"")
	if code, _, e := hermod(t, dir, "", "test", "hello", "--id", " x", "--type", "x ", "--dry-run"); code != 0 {
		t.Errorf("in the body: %s", e)
	}
}

// Whoever sends a test that no rule matches gets the same advice as with --dry-run.
func TestAdviceWhenNoRuleMatches(t *testing.T) {
	for name, verify := range map[string]string{
		"with identifier":    `kind = "standard-webhooks"`,
		"without identifier": `kind = "hmac-sha256", header = "X-Signature"`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := newDir(t)
			edit(t, dir, `kind = "standard-webhooks"`, verify)
			edit(t, dir, "source = \"hello\"\n", "source = \"hello\"\nwhere = { action = \"opened\" }\n")
			serve(t, dir)
			path := filepath.Join(dir, "event.json")
			if err := os.WriteFile(path, []byte(`{"action":"closed"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, c := range []struct {
				args   []string
				advice bool
			}{{nil, true}, {[]string{"--file", path}, false}} {
				code, out, e := hermod(t, dir, "", append([]string{"test", "hello"}, c.args...)...)
				if code != 0 || !strings.Contains(out, "No rule") || strings.Contains(out, "try --file") != c.advice {
					t.Errorf("%v: code %d, %s%s", c.args, code, out, e)
				}
			}
		})
	}
}

// serve receives as "hermod up" does, but delivers nothing.
func serve(t *testing.T, dir string) {
	t.Helper()
	c, err := config.Load(dir, kinds)
	if err != nil {
		t.Fatal(err)
	}
	db, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	listener, err := net.Listen("tcp", c.Listen)
	if err != nil {
		t.Fatal(err)
	}
	handler := &receive.Handler{Sources: c.Sources, Rules: c.Rules, Inbox: db, Log: slog.New(slog.DiscardHandler)}
	server := &http.Server{Handler: handler.Routes()}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
}

func TestVersionWithoutConfiguration(t *testing.T) {
	code, out, e := hermod(t, t.TempDir(), "", "version")
	if code != 0 || !strings.HasPrefix(out, "hermod ") || !strings.Contains(out, runtime.Version()) {
		t.Errorf("version: code %d, output %q, error %q", code, out, e)
	}
}

// An owner who reports a problem has to be able to say which code it was, however they built it.
func TestVersionSaysTheCommit(t *testing.T) {
	const commit = "0123456789abcdef0123456789abcdef01234567"
	fromGit := func(modified string) []debug.BuildSetting {
		return []debug.BuildSetting{{Key: "vcs.revision", Value: commit}, {Key: "vcs.modified", Value: modified}}
	}
	for name, test := range map[string]struct {
		version  string
		settings []debug.BuildSetting
		want     string
	}{
		"tag":                      {"v0.1.0", fromGit("false"), "v0.1.0 " + commit},
		"no tag":                   {"v0.0.0-20260131093000-0123456789ab", fromGit("false"), "v0.0.0-20260131093000-0123456789ab " + commit},
		"changed files":            {"v0.1.0+dirty", fromGit("true"), "v0.1.0+dirty " + commit + " (modified)"},
		"go install, a tag":        {"v0.1.0", nil, "v0.1.0, the commit of that tag,"},
		"go install, before a tag": {"v0.0.0-20260131093000-0123456789ab", nil, "v0.0.0-20260131093000-0123456789ab 0123456789ab"},
		"go install, after a tag":  {"v0.1.1-0.20260131093000-0123456789ab", nil, "v0.1.1-0.20260131093000-0123456789ab 0123456789ab"},
		"without git":              {"(devel)", nil, "(devel), unknown commit,"},
	} {
		t.Run(name, func(t *testing.T) {
			info := &debug.BuildInfo{Main: debug.Module{Version: test.version}, Settings: test.settings}
			if got := describe(info); got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
	if got := describe(nil); got != "(devel), unknown commit," {
		t.Errorf("without build information: %q", got)
	}
}

func TestDoctorWarnsAboutShortHMACSecrets(t *testing.T) {
	dir := newDir(t)
	edit(t, dir, `kind = "standard-webhooks"`, `kind = "hmac-sha256", header = "X-Signature"`)
	for _, size := range []int{1, 23, 24} {
		key := strings.Repeat("x", size)
		if err := os.WriteFile(filepath.Join(dir, "secrets", "hello.secret"), []byte(key+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// No server is running. The short key alone should only get a warning.
		_, out, e := hermod(t, dir, "", "doctor")
		if strings.Contains(out, "look     source hello: short HMAC secret") != (size < 24) || !strings.Contains(out, "ok       configuration") {
			t.Errorf("wrong diagnosis for a key of %d bytes", size)
		}
		if size > 1 && strings.Contains(out+e, key) {
			t.Error("doctor printed the key")
		}
	}
}

func TestDryRunStoresNothing(t *testing.T) {
	dir := newDir(t)
	code, out, _ := hermod(t, dir, "", "test", "--dry-run", "hello")
	if code != 0 || !strings.HasPrefix(out, "This is an example.") || !strings.Contains(out, "Hello from Hermod") {
		t.Errorf("code %d:\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "hermod.db")); err == nil {
		t.Error("it created the database")
	}
}

func TestMisuse(t *testing.T) {
	dir := newDir(t)
	for _, args := range [][]string{{"fly"}, {"show"}, {"show", "x"}, {"events", "--state", "lost"}, {"events", "--nope"}, {"show", "1", "--body", "--prompt"}} {
		if code, _, e := hermod(t, dir, "", args...); code != 2 || e == "" {
			t.Errorf("%v: code %d, %q", args, code, e)
		}
	}
	for _, args := range [][]string{{"test", "hello"}, {"test", "nobody"}, {"show", "1"}, {"replay", "1"}, {"doctor"}} {
		if code, _, _ := hermod(t, dir, "", args...); code != 1 {
			t.Errorf("%v: code %d", args, code)
		}
	}
}

func TestReplay(t *testing.T) {
	dir := newDir(t)
	c, err := config.Load(dir, kinds)
	if err != nil {
		t.Fatal(err)
	}
	header, body := example(c.Sources["hello"], "1", "greeting", nil, time.Now())
	ev, err := c.Sources["hello"].Read("hello", header, body, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	db, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Accept(t.Context(), ev, nil); err != nil { // before there was a rule
		t.Fatal(err)
	}
	if code, out, e := hermod(t, dir, "", "replay", "1"); code != 0 || !strings.Contains(out, "Event 2 repeats event 1. To: printer.") {
		t.Fatal(code, out, e)
	}
	if code, _, e := hermod(t, dir, "", "replay", "1", "--yes"); code != 1 || !strings.Contains(e, "on its way") {
		t.Errorf("repeated what is still waiting: %d %s", code, e)
	}
	settle(t, db, time.Now(), deliver.Uncertain)
	if code, _, e := hermod(t, dir, "\n", "replay", "1"); code != 1 || !strings.Contains(e, "may have received it") {
		t.Errorf("did not ask: %d %s", code, e)
	}
	if code, _, e := hermod(t, dir, "y\n", "replay", "1", "--to", "printer"); code != 0 {
		t.Errorf("a clear yes is not enough: %s", e)
	}
	_, out, _ := hermod(t, dir, "", "show", "3", "--prompt")
	if !strings.Contains(out, "The owner asked to repeat event 1") {
		t.Errorf("the agent is not told:\n%s", out)
	}
	if _, out, _ := hermod(t, dir, "", "show", "1", "--body"); out != string(body) {
		t.Errorf("content %q", out)
	}
}

// answerAfter answers yes, but only after something else has happened.
type answerAfter struct {
	do   func()
	text io.Reader
}

func (a *answerAfter) Read(p []byte) (int, error) {
	if a.do != nil {
		a.do()
		a.do = nil
	}
	return a.text.Read(p)
}

// settled stores an event whose delivery to the printer has already ended.
func settled(t *testing.T, dir string, when time.Time, o deliver.Outcome) *store.Store {
	t.Helper()
	db, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ev := event.Event{Source: "hello", ID: "one", Time: when, Data: []byte(`{"message":"original"}`)}
	if _, err := db.Accept(t.Context(), ev, []rules.Route{{Target: "printer", Expires: config.DefaultExpires}}); err != nil {
		t.Fatal(err)
	}
	settle(t, db, when, o)
	return db
}

// settle ends the delivery that is waiting for the printer.
func settle(t *testing.T, db *store.Store, when time.Time, o deliver.Outcome) {
	t.Helper()
	item, err := db.Next(t.Context(), "printer", when)
	if err != nil || item == nil {
		t.Fatal(item, err)
	}
	if err := db.Begin(t.Context(), item.Delivery); err != nil {
		t.Fatal(err)
	}
	if err := db.Finish(t.Context(), item.Delivery, deliver.Result{Outcome: o}, when, when); err != nil {
		t.Fatal(err)
	}
}

// Two people, or two terminals, look at the same event and both say yes. The second yes
// was given without knowing about the first, so it does not count.
func TestTwoReplaysAtOnce(t *testing.T) {
	for _, first := range []string{"still waiting", "already delivered"} {
		t.Run(first, func(t *testing.T) {
			dir := newDir(t)
			db := settled(t, dir, time.Now(), deliver.Accepted)
			var out, errOut strings.Builder
			code := Run([]string{"replay", "1", "--dir", dir}, &answerAfter{text: strings.NewReader("y\n"), do: func() {
				if code, _, e := hermod(t, dir, "y\n", "replay", "1"); code != 0 {
					t.Error(e)
				}
				if first == "already delivered" {
					settle(t, db, time.Now(), deliver.Accepted)
				}
			}}, &out, &errOut)
			if code != 1 {
				t.Errorf("code %d: %s%s", code, out.String(), errOut.String())
			}
			if all, err := db.Events(t.Context(), "", 10); err != nil || len(all) != 2 {
				t.Errorf("%d events, want the original and one replay (%v)", len(all), err)
			}
		})
	}
}

// The content is cleaned while the question is open. A yes does not bring it back.
func TestReplayCleanedWhileAsking(t *testing.T) {
	dir := newDir(t)
	db := settled(t, dir, time.Now(), deliver.Accepted)
	var out, errOut strings.Builder
	code := Run([]string{"replay", "1", "--dir", dir}, &answerAfter{text: strings.NewReader("y\n"), do: func() {
		if _, err := db.Sweep(t.Context(), time.Now().Add(25*time.Hour)); err != nil {
			t.Error(err)
		}
	}}, &out, &errOut)
	if code != 1 || !strings.Contains(errOut.String(), "already been deleted") {
		t.Errorf("code %d: %s%s", code, out.String(), errOut.String())
	}
	if all, err := db.Events(t.Context(), "", 10); err != nil || len(all) != 1 {
		t.Errorf("%d events, want only the original (%v)", len(all), err)
	}
}

// The same without any question: the event matched no rule, so there was nothing to doubt.
func TestManyReplaysWithoutQuestion(t *testing.T) {
	dir := newDir(t)
	db, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Accept(t.Context(), event.Event{Source: "hello", ID: "one", Time: time.Now()}, nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var done atomic.Int32
	for range 6 {
		wg.Go(func() {
			if code, _, _ := hermod(t, dir, "", "replay", "1", "--yes"); code == 0 {
				done.Add(1)
			}
		})
	}
	wg.Wait()
	if all, err := db.Events(t.Context(), "", 10); done.Load() != 1 || err != nil || len(all) != 2 {
		t.Errorf("%d replays accepted, %d events (%v)", done.Load(), len(all), err)
	}
}

// The content of the original goes a day after its delivery. An uncertain copy keeps its
// own, and must still be repeatable by either number.
func TestReplayAfterTheOriginalWasCleaned(t *testing.T) {
	for _, number := range []string{"1", "2"} {
		t.Run(number, func(t *testing.T) {
			dir := newDir(t)
			db := settled(t, dir, time.Now().Add(-25*time.Hour), deliver.Accepted)
			if code, _, e := hermod(t, dir, "", "replay", "1", "--yes"); code != 0 {
				t.Fatal(e)
			}
			settle(t, db, time.Now(), deliver.Uncertain)
			if _, err := db.Sweep(t.Context(), time.Now()); err != nil {
				t.Fatal(err)
			}
			if r, err := db.Event(t.Context(), 1); err != nil || !r.Cleaned {
				t.Fatalf("the original should be clean: %+v, %v", r, err)
			}
			if _, out, _ := hermod(t, dir, "", "show", "2"); !strings.Contains(out, "hermod replay 2 --to printer") {
				t.Errorf("advice:\n%s", out)
			}
			if code, _, e := hermod(t, dir, "\n", "replay", number); code != 1 || !strings.Contains(e, "(event 1)") || !strings.Contains(e, "(event 2)") {
				t.Errorf("did not warn about the whole family: %d %s", code, e)
			}
			if code, _, e := hermod(t, dir, "", "replay", number, "--to", "printer", "--yes"); code != 0 {
				t.Fatal(e)
			}
			r, err := db.Event(t.Context(), 3)
			if err != nil || r.ReplayOf != 1 || string(r.Data) != `{"message":"original"}` || !strings.HasPrefix(r.ID, "one+replay-") || strings.Count(r.ID, "+replay-") != 1 {
				t.Errorf("got %+v, %v", r, err)
			}
			groups, err := db.Summary(t.Context())
			for _, g := range groups {
				if g.State == string(deliver.Uncertain) {
					t.Errorf("still asks for a decision that was taken: %v, %v", groups, err)
				}
			}
		})
	}
}

// Without content there is nothing to repeat, so show does not suggest it.
func TestShowWithoutContent(t *testing.T) {
	for _, o := range []deliver.Outcome{deliver.Skipped, deliver.Uncertain, deliver.Rejected} {
		dir := newDir(t)
		db := settled(t, dir, time.Now(), o)
		show := func() string { _, out, _ := hermod(t, dir, "", "show", "1"); return out }
		if out := show(); !strings.Contains(out, "hermod replay 1") {
			t.Errorf("%s:\n%s", o, out)
		}
		if _, err := db.Sweep(t.Context(), time.Now().Add(8*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if out := show(); strings.Contains(out, "hermod replay") || !strings.Contains(out, "content has been deleted") {
			t.Errorf("%s, cleaned:\n%s", o, out)
		}
	}
}

// A replay that still has the content is enough to repeat the original.
func TestShowWithContentInReplay(t *testing.T) {
	dir := newDir(t)
	db := settled(t, dir, time.Now().Add(-config.DefaultExpires+time.Hour), deliver.Rejected)
	if code, _, e := hermod(t, dir, "", "replay", "1"); code != 0 {
		t.Fatal(e)
	}
	if _, err := db.Sweep(t.Context(), time.Now().Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, out, _ := hermod(t, dir, "", "show", "1"); !strings.Contains(out, "already deleted") || !strings.Contains(out, "hermod replay 1 --to printer") {
		t.Errorf("show:\n%s", out)
	}
}

// The limit counts programs that ran, also when they ask to try later.
func TestLimitCountsEveryLaunch(t *testing.T) {
	dir := newDir(t)
	db, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	launches := filepath.Join(dir, "launches")
	agent := program.Program{Command: []string{"/bin/sh", "-c", `echo x >> "$0"; exit 75`, launches}}
	if _, err := db.Accept(t.Context(), event.Event{Source: "hello", ID: "one", Time: time.Now()},
		[]rules.Route{{Target: "printer", Expires: time.Hour}}); err != nil {
		t.Fatal(err)
	}
	engine := deliver.Engine{Mailbox: db, Journal: db, Log: slog.New(slog.DiscardHandler),
		Poll: 5 * time.Millisecond, Backoff: time.Millisecond,
		Targets: []deliver.Target{{Name: "printer", MaxPerHour: 2, Timeout: time.Minute, Destination: agent}}}
	stop, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	engine.Run(stop, t.Context())
	if got, _ := os.ReadFile(launches); string(got) != "x\nx\n" {
		t.Errorf("launched %d times with a limit of 2", strings.Count(string(got), "x"))
	}
}

// Without its folder, a program has not started: the event waits, and the attempts do not
// use up the limit. Once the folder is there, the event arrives.
func TestMissingFolder(t *testing.T) {
	dir := newDir(t)
	edit(t, dir, `command      = ["cat"]`, `command      = ["cat"]`+"\ndir = \"my work\"\nmax_per_hour = 1")
	_, out, _ := hermod(t, dir, "", "doctor")
	if !strings.Contains(out, "PROBLEM  target printer: dir: ") || !strings.Contains(out, filepath.Join(dir, "my work")) {
		t.Errorf("doctor does not warn:\n%s", out)
	}
	c, err := config.Load(dir, kinds)
	if err != nil {
		t.Fatal(err)
	}
	db, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Accept(t.Context(), event.Event{Source: "hello", ID: "one", Time: time.Now()},
		[]rules.Route{{Target: "printer", Expires: time.Hour}}); err != nil {
		t.Fatal(err)
	}
	engine := deliver.Engine{Mailbox: db, Journal: db, Log: slog.New(slog.DiscardHandler),
		Poll: 5 * time.Millisecond, Backoff: time.Millisecond, Targets: c.Targets}
	stop, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { engine.Run(stop, t.Context()); close(done) }()
	defer func() { cancel(); <-done }()
	delivery := func(ok func(store.Delivery) bool) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			r, err := db.Event(t.Context(), 1)
			if err != nil {
				t.Fatal(err)
			}
			if ok(r.Deliveries[0]) {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("still %+v", r.Deliveries[0])
			}
		}
	}
	delivery(func(d store.Delivery) bool { return d.State == store.Waiting && len(d.Attempts) > 2 })
	if err := os.Mkdir(filepath.Join(dir, "my work"), 0o700); err != nil {
		t.Fatal(err)
	}
	delivery(func(d store.Delivery) bool { return d.State == string(deliver.Accepted) })
}

// From the configuration to what the owner sees: a filter that fails makes the event wait,
// even with one launch per hour; once repaired it skips, and only for its own target. A
// replay asks it again.
func TestOnlyIf(t *testing.T) {
	dir := newDir(t)
	const secret = "content of the event"
	edit(t, dir, `command      = ["cat"]`, `command      = ["sh", "-c", "cat > /dev/null"]`+
		"\ndir = \".\"\nmax_per_hour = 1\nonly_if = [\"./filter\"]")
	edit(t, dir, `to     = ["printer"]`, `to     = ["printer", "other"]`)
	edit(t, dir, "[target.printer]", "[target.other]\nkind = \"program\"\ncommand = [\"true\"]\n\n[target.printer]")
	filter := func(script string) {
		t.Helper()
		path := filepath.Join(dir, "filter")
		if err := os.WriteFile(path+".new", []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
	}

	if _, out, _ := hermod(t, dir, "", "doctor"); !strings.Contains(out, "PROBLEM  target printer: only_if: ") || strings.Contains(out, "ok       target printer") {
		t.Errorf("doctor does not miss the filter:\n%s", out)
	}
	filter("touch ran; exit 1")
	if _, out, _ := hermod(t, dir, "", "doctor"); !strings.Contains(out, "ok       target printer") {
		t.Errorf("doctor does not find the filter:\n%s", out)
	}
	code, out, e := hermod(t, dir, "", "test", "hello", "--dry-run")
	if code != 0 || strings.Count(e, "only_if for it, which was not run") != 1 || strings.Contains(out, "only_if") {
		t.Errorf("--dry-run: %d %s%s", code, out, e)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Error("doctor or --dry-run ran the filter")
	}

	c, err := config.Load(dir, kinds)
	if err != nil {
		t.Fatal(err)
	}
	db, err := openStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Accept(t.Context(), event.Event{Source: "hello", ID: "one", Time: time.Now(), Data: []byte(secret)}, rules.Match(c.Rules, event.Event{Source: "hello"})); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	engine := deliver.Engine{Mailbox: db, Journal: db, Log: slog.New(slog.NewTextHandler(&log, nil)),
		Poll: 5 * time.Millisecond, Backoff: time.Millisecond, Targets: c.Targets}
	stop, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { engine.Run(stop, t.Context()); close(done) }()
	defer func() {
		cancel()
		<-done
		if strings.Contains(log.String(), secret) || !strings.Contains(log.String(), "only_if did not decide") || !strings.Contains(log.String(), "skipped by only_if") {
			t.Errorf("log:\n%s", log.String())
		}
	}()
	until := func(number int64, ok func(printer store.Delivery) bool) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			r, err := db.Event(t.Context(), number)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range r.Deliveries {
				if d.Target == "printer" && ok(d) {
					return
				}
			}
			if time.Now().After(end) {
				t.Fatalf("still %+v", r.Deliveries)
			}
		}
	}
	state := func(want deliver.Outcome) func(store.Delivery) bool {
		return func(d store.Delivery) bool { return d.State == string(want) }
	}

	until(1, func(d store.Delivery) bool { return d.State == store.Waiting && len(d.Attempts) > 2 })
	if _, out, _ := hermod(t, dir, "", "show", "1"); !strings.Contains(out, "waiting  only_if: exit code 1") || strings.Contains(out, secret) {
		t.Errorf("show does not say why it waits:\n%s", out)
	}
	filter("exit 10")
	until(1, state(deliver.Skipped))
	if code, out, _ := hermod(t, dir, "", "events", "--state", "skipped"); code != 0 || !strings.Contains(out, "printer: skipped") || !strings.Contains(out, "other: delivered") {
		t.Errorf("events: %d\n%s", code, out)
	}
	if _, out, _ := hermod(t, dir, "", "show", "1"); !strings.Contains(out, "To printer: SKIPPED") || !strings.Contains(out, "hermod replay 1 --to printer") {
		t.Errorf("show:\n%s", out)
	}
	if _, out, _ := hermod(t, dir, "", "doctor"); !strings.Contains(out, "ok       database") || strings.Contains(out, "event(s)") {
		t.Errorf("a skipped event is not something to look at:\n%s", out)
	}

	replay := func() {
		t.Helper()
		// Without --yes: what was skipped has not arrived, so there is nothing to ask.
		if code, out, e := hermod(t, dir, "", "replay", "1", "--to", "printer"); code != 0 || !strings.Contains(out, "may skip it, for: printer. If you changed the configuration") {
			t.Fatalf("replay: %d %s%s", code, out, e)
		}
	}
	replay()
	until(2, state(deliver.Skipped))
	filter("exit 0")
	replay()
	until(3, state(deliver.Accepted)) // the only launch of the hour: nothing before used it up
	if code, out, _ := hermod(t, dir, "", "replay", "1", "--to", "other", "--yes"); code != 0 || strings.Contains(out, "only_if") {
		t.Errorf("replay to a target without a filter: %d %s", code, out)
	}
}

// What the owner sees before and after is what the program reads.
func TestShowsTheJSON(t *testing.T) {
	dir := newDir(t)
	edit(t, dir, `fields       = ["message"]`, `input = "json"`)
	edit(t, dir, `instructions = "This`, `# "This`)
	code, out, e := hermod(t, dir, "", "test", "hello", "--id", "a", "--dry-run")
	if code != 0 || !strings.HasPrefix(out, `{"event":0,"delivery":0,"source":"hello","type":"test","id":"a",`) {
		t.Errorf("--dry-run: %d %s%s", code, out, e)
	}
	settled(t, dir, time.Now(), deliver.Accepted)
	code, out, e = hermod(t, dir, "", "show", "1", "--prompt")
	if code != 0 || !strings.HasPrefix(out, `{"event":1,"delivery":1,`) || !strings.HasSuffix(out, `"content":{"message":"original"}}`+"\n") {
		t.Errorf("--prompt: %d %s%s", code, out, e)
	}
}

// Only a program can read JSON: a chat must not seem to accept the setting.
func TestInputIsOnlyForPrograms(t *testing.T) {
	dir := newDir(t)
	edit(t, dir, `kind         = "program"`, `kind = "orca"`+"\nchat = \"orca_session_id:x\"\ninput = \"json\"")
	edit(t, dir, `command      = ["cat"]`, "")
	if code, _, e := hermod(t, dir, "", "test", "hello", "--dry-run"); code != 1 || !strings.Contains(e, "target.printer.input: unknown setting") {
		t.Errorf("code %d: %s", code, e)
	}
}

// A mistake in the alert is found before it is needed, without running it.
func TestAlertIsChecked(t *testing.T) {
	dir := newDir(t)
	doctor := func() string { _, out, _ := hermod(t, dir, "", "doctor"); return out }
	if out := doctor(); strings.Contains(out, "alert") {
		t.Errorf("nobody asked for an alert:\n%s", out)
	}
	edit(t, dir, "listen =", "alert = []\nlisten =")
	if out := doctor(); !strings.Contains(out, "alert: must be [") {
		t.Errorf("empty:\n%s", out)
	}
	edit(t, dir, "alert = []", `alert = ["./tell"]`)
	if out := doctor(); !strings.Contains(out, "PROBLEM  alert: ") || !strings.Contains(out, filepath.Join(dir, "tell")) {
		t.Errorf("missing:\n%s", out)
	}
	if err := os.WriteFile(filepath.Join(dir, "tell"), []byte("#!/bin/sh\ntouch ran\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if out := doctor(); !strings.Contains(out, "ok       alert") {
		t.Errorf("there:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, "ran")); err == nil {
		t.Error("doctor ran the alert")
	}
}

func TestRelativeFolder(t *testing.T) {
	t.Chdir(t.TempDir())
	if code, _, e := hermod(t, "data", "", "init"); code != 0 {
		t.Fatal(e)
	}
	if code, out, e := hermod(t, "data", "", "events"); code != 0 || out != "No events.\n" {
		t.Errorf("--dir: %d %s%s", code, out, e)
	}
	t.Setenv("HERMOD_DIR", "./data")
	var out, errOut strings.Builder
	if code := Run([]string{"events"}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Errorf("HERMOD_DIR: %d %s", code, errOut.String())
	}
}

func TestClean(t *testing.T) {
	if got := clean("a\x1b[2J\nñ\u009b"); got != "a·[2J·ñ·" {
		t.Errorf("got %q", got)
	}
}
