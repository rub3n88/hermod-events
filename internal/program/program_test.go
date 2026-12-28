package program

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rub3n88/hermod-events/internal/deliver"
)

func run(t *testing.T, ctx context.Context, script, text string) deliver.Result {
	t.Helper()
	return Program{Command: []string{"/bin/sh", "-c", script}}.Deliver(ctx, deliver.Message{Text: text, Event: 7, Delivery: 9})
}

func TestExitCodes(t *testing.T) {
	for script, want := range map[string]deliver.Outcome{
		"cat >/dev/null":        deliver.Accepted,
		"exit 0":                deliver.Accepted, // without reading its input
		"exit 75":               deliver.NotNow,
		"exit 1":                deliver.Rejected,
		"exit 127":              deliver.Rejected,
		"kill -9 $$":            deliver.Uncertain,
		"cat >/dev/null; false": deliver.Rejected,
	} {
		if got := run(t, t.Context(), script, strings.Repeat("x", 1<<20)); got.Outcome != want || got.NotLaunched {
			t.Errorf("%q: %v, want %v", script, got, want)
		}
	}
}

func TestTextAndEnvironment(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	t.Setenv("OUT", out)
	marker := filepath.Join(dir, "marker")
	t.Setenv("MARKER", marker)
	text := "-n $(touch \"$MARKER\") `x`\n\"quotes\" ñ\n"
	if r := run(t, t.Context(), `{ cat; echo "$HERMOD_EVENT/$HERMOD_DELIVERY"; } > "$OUT"`, text); r.Outcome != deliver.Accepted {
		t.Fatal(r)
	}
	got, err := os.ReadFile(out)
	if err != nil || string(got) != text+"7/9\n" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("expected no marker file, got %v", err)
	}
}

func TestCannotStart(t *testing.T) {
	p := Program{Command: []string{filepath.Join(t.TempDir(), "missing")}}
	if r := p.Deliver(t.Context(), deliver.Message{}); r.Outcome != deliver.NotNow || !r.NotLaunched {
		t.Errorf("a program that never ran cannot have received anything: %v", r)
	}
	if p.Check() == nil {
		t.Error("Check accepts a missing program")
	}
}

// Stopping a program stops what it started, and nobody knows how far it got.
func TestInterrupted(t *testing.T) {
	alive := filepath.Join(t.TempDir(), "alive")
	t.Setenv("ALIVE", alive)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	r := run(t, ctx, `(sleep 2; touch "$ALIVE") & wait`, "")
	if r.Outcome != deliver.Uncertain {
		t.Errorf("got %v", r)
	}
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Errorf("took %v", d)
	}
	time.Sleep(2200*time.Millisecond - time.Since(start))
	if _, err := os.Stat(alive); err == nil {
		t.Error("a child outlived the interruption")
	}
}

// configured makes a target with these settings, as the configuration does.
func configured(t *testing.T, config, dir string, command ...string) deliver.Destination {
	t.Helper()
	p, err := New(config, func(v any) error {
		v.(*Program).Command, v.(*Program).Dir = command, dir
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFolder(t *testing.T) {
	config, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(config, "a folder with spaces")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "save it"), []byte("#!/bin/sh\n"+`{ pwd -P; echo "$PWD"; echo "$HERMOD_DIR"; } > "$OUT"`+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if here, err = filepath.EvalSymlinks(here); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(config, "out")
	t.Setenv("OUT", out)
	t.Setenv("PWD", here)
	t.Setenv("HERMOD_DIR", "/another/folder") // the one in use counts, not this
	script := filepath.Join(work, "save it")
	for _, c := range []struct{ dir, command, want string }{
		{"", script, here},
		{work, script, work},
		{"a folder with spaces", script, work}, // from the folder of the configuration
		{work, "./save it", work},              // the command, from dir
	} {
		p := configured(t, config, c.dir, c.command)
		if err := p.Check(); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
		if r := p.Deliver(t.Context(), deliver.Message{}); r.Outcome != deliver.Accepted {
			t.Errorf("%+v: %v", c, r)
		}
		if got, err := os.ReadFile(out); err != nil || string(got) != c.want+"\n"+c.want+"\n"+config+"\n" {
			t.Errorf("%+v: got %q, %v", c, got, err)
		}
		_ = os.Remove(out)
	}
}

// PWD has to name the folder where the program starts, not the one of Hermod. A shell
// corrects a wrong PWD by itself and would hide the mistake, so awk reads the variable.
func TestPWDFollowsFolder(t *testing.T) {
	work, out := t.TempDir(), filepath.Join(t.TempDir(), "out")
	t.Setenv("OUT", out)
	t.Setenv("PWD", "/another/folder")
	p := configured(t, t.TempDir(), work, "awk", `BEGIN { print ENVIRON["PWD"] > ENVIRON["OUT"] }`)
	if r := p.Deliver(t.Context(), deliver.Message{}); r.Outcome != deliver.Accepted {
		t.Fatal(r)
	}
	if got, err := os.ReadFile(out); err != nil || string(got) != work+"\n" {
		t.Errorf("PWD is %q, want %q (%v)", got, work, err)
	}
}

func TestFolderThatCannotBeUsed(t *testing.T) {
	config := t.TempDir()
	if err := os.WriteFile(filepath.Join(config, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	closed := filepath.Join(config, "closed")
	if err := os.Mkdir(closed, 0o600); err != nil {
		t.Fatal(err)
	}
	dirs := []string{"missing", "file"}
	if os.Geteuid() != 0 { // root enters anywhere
		dirs = append(dirs, "closed")
	}
	for _, dir := range dirs {
		p := configured(t, config, dir, "/bin/sh", "-c", "exit 0")
		if err := p.Check(); err == nil || !strings.Contains(err.Error(), filepath.Join(config, dir)) || strings.Contains(err.Error(), "/bin/sh") {
			t.Errorf("%s: Check says %v", dir, err)
		}
		r := p.Deliver(t.Context(), deliver.Message{})
		if r.Outcome != deliver.NotNow || !r.NotLaunched || !strings.Contains(r.Detail, filepath.Join(config, dir)) {
			t.Errorf("%s: %+v", dir, r)
		}
	}
}

func TestNew(t *testing.T) {
	if _, err := New("", func(any) error { return nil }); err == nil {
		t.Error("accepted a target without a command")
	}
}

func TestFilterExitCodes(t *testing.T) {
	for script, want := range map[string]deliver.Outcome{
		"exit 0":          deliver.Accepted,
		"exit 10":         deliver.Skipped,
		"exit 1":          deliver.NotNow,
		"exit 2":          deliver.NotNow,
		"exit 75":         deliver.NotNow,
		"no-such-command": deliver.NotNow, // 127
		"kill -9 $$":      deliver.NotNow,
		"exit 138":        deliver.NotNow, // a shell says this of signal 10
	} {
		f, err := NewFilter("/config", []string{"/bin/sh", "-c", script}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := f.Decide(t.Context(), deliver.Message{Text: strings.Repeat("x", 1<<20)}); got.Outcome != want || !strings.HasPrefix(got.Detail, "only_if: ") {
			t.Errorf("%q: %v, want %v", script, got, want)
		}
	}
	missing, _ := NewFilter("", []string{filepath.Join(t.TempDir(), "missing")}, nil)
	if got := missing.Decide(t.Context(), deliver.Message{}); got.Outcome != deliver.NotNow || missing.Check() == nil {
		t.Errorf("missing: %v, Check %v", got, missing.Check())
	}
	// Out of time, not even the code for skipping counts.
	slow, _ := NewFilter("", []string{"/bin/sh", "-c", "sleep 5; exit 10"}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if got := slow.Decide(ctx, deliver.Message{}); got.Outcome != deliver.NotNow || !strings.Contains(got.Detail, "deadline") {
		t.Errorf("slow: %v", got)
	}
}

// The filter starts where its target does, with the same variables and its own input.
func TestFilterFolder(t *testing.T) {
	config, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(config, "work"), 0o700); err != nil {
		t.Fatal(err)
	}
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if here, err = filepath.EvalSymlinks(here); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(config, "out")
	t.Setenv("OUT", out)
	for _, c := range []struct {
		target deliver.Destination
		want   string
	}{
		{configured(t, config, "work", "cat"), filepath.Join(config, "work")},
		{configured(t, config, "", "cat"), here},
		{nil, here}, // any other kind
	} {
		f, err := NewFilter(config, []string{"/bin/sh", "-c", `{ cat; pwd -P; echo "$HERMOD_DIR/$HERMOD_EVENT/$HERMOD_DELIVERY"; } > "$OUT"`}, c.target)
		if err != nil {
			t.Fatal(err)
		}
		if r := f.Decide(t.Context(), deliver.Message{Text: "{}\n", Event: 7, Delivery: 9}); r.Outcome != deliver.Accepted {
			t.Error(r)
		}
		if got, err := os.ReadFile(out); err != nil || string(got) != "{}\n"+c.want+"\n"+config+"/7/9\n" {
			t.Errorf("got %q, %v", got, err)
		}
	}
}

// The alert starts in the folder of the configuration, with nothing about one event.
func TestAlert(t *testing.T) {
	config, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	script := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(config, "tell"), []byte("#!/bin/sh\n"+text+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	a, err := NewAlert(config, []string{"./tell"})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Run(t.Context(), "text"); err == nil || a.Check() == nil {
		t.Errorf("a missing program: %v, Check %v", err, a.Check())
	}
	script(`{ cat; pwd -P; echo "$HERMOD_DIR/$#/${HERMOD_EVENT-none}/${HERMOD_DELIVERY-none}"; } > out`)
	if err := a.Run(t.Context(), "text\n"); err != nil || a.Check() != nil {
		t.Errorf("%v, Check %v", err, a.Check())
	}
	if got, err := os.ReadFile(filepath.Join(config, "out")); err != nil || string(got) != "text\n"+config+"\n"+config+"/0/none/none\n" {
		t.Errorf("got %q, %v", got, err)
	}
	for text, want := range map[string]string{"exit 1": "exit code 1", "exit 75": "exit code 75", "kill -9 $$": "abnormally", "sleep 5": "deadline"} {
		script(text)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		if err := a.Run(ctx, ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", text, err)
		}
		cancel()
	}
}
