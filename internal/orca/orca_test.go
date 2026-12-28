package orca

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rub3n88/hermod-events/internal/deliver"
)

// fake is a pretend Orca command. It notes each call and gives the next prepared answer.
func fake(t *testing.T, answers ...string) (Chat, func() []string) {
	t.Helper()
	dir := t.TempDir()
	for i, a := range answers {
		if err := os.WriteFile(filepath.Join(dir, "answer"+string(rune('1'+i))), []byte(a), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
cd "` + dir + `"
echo call >> count
n=$(($(wc -l < count)))
printf '%s\n' "$@" > "args$n"
env | grep '^ORCA_' > "env$n"
cat "answer$n"
grep -q '"ok":true' "answer$n"
`
	path := filepath.Join(dir, "orca")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	calls := func() (all []string) {
		for i := 1; ; i++ {
			args, err := os.ReadFile(filepath.Join(dir, "args"+string(rune('0'+i))))
			if err != nil {
				return all
			}
			if env, _ := os.ReadFile(filepath.Join(dir, "env"+string(rune('0'+i)))); len(env) > 0 {
				t.Errorf("Orca variables reached the command: %s", env)
			}
			all = append(all, string(args))
		}
	}
	return Chat{Session: "orca_session_id:0000", Command: path}, calls
}

const taken = `{"ok":true,"result":{"mutation":{"requestId":"req-1"}}}`

func receipt(id string) string { return strings.Replace(taken, "req-1", id, 1) }

func failure(code, data string) string {
	return `{"ok":false,"error":{"code":"` + code + `","data":{` + data + `}}}`
}

func TestDeliver(t *testing.T) {
	t.Setenv("ORCA_TERMINAL_HANDLE", "term_invented")
	chat, calls := fake(t, taken)
	r := chat.Deliver(t.Context(), deliver.Message{Text: "--now\nis only text"})
	if r.Outcome != deliver.Accepted || !strings.Contains(r.Detail, "req-1") {
		t.Errorf("got %v", r)
	}
	want := "agent\nsend\norca_session_id:0000\n--text=--now\nis only text\n--json\n"
	if got := calls(); len(got) != 1 || got[0] != want {
		t.Errorf("calls: %q", got)
	}
}

func TestOutcomes(t *testing.T) {
	const nothing = `"requestSent":false,"effectsApplied":false`
	for name, c := range map[string]struct {
		answer string
		want   deliver.Outcome
	}{
		"closed":                          {failure("runtime_unavailable", `"requestSent":false`), deliver.NotNow},
		"never opened":                    {`{"ok":false,"error":{"code":"runtime_unavailable","message":"no metadata"}}`, deliver.Uncertain},
		"unavailable, empty data":         {failure("runtime_unavailable", ``), deliver.Uncertain},
		"unavailable, null data":          {failure("runtime_unavailable", `"requestSent":null,"effectsApplied":null`), deliver.Uncertain},
		"unavailable, unknown identifier": {failure("runtime_unavailable", `"requestId":"req-1"`), deliver.Uncertain},
		"unavailable, was sent":           {failure("runtime_unavailable", `"requestSent":true`), deliver.Uncertain},
		"unavailable, had effects":        {failure("runtime_unavailable", `"effectsApplied":true`), deliver.Uncertain},
		"unavailable, only no effects":    {failure("runtime_unavailable", `"effectsApplied":false`), deliver.Uncertain},
		"timed out before sending":        {failure("runtime_timeout", `"requestSent":false`), deliver.NotNow},
		"no such chat, but no evidence":   {failure("agent_unknown", ``), deliver.Uncertain},
		"timed out, and does not say":     {failure("runtime_timeout", ``), deliver.Uncertain},
		"timed out after sending":         {failure("runtime_timeout", `"requestSent":true`), deliver.Uncertain},
		"no such chat":                    {failure("agent_unknown", nothing), deliver.NotNow},
		"no such chat, but effects":       {failure("agent_unknown", `"effectsApplied":true`), deliver.Uncertain},
		"bad message":                     {failure("invalid_argument", nothing), deliver.Rejected},
		"bad message, but no evidence":    {failure("invalid_argument", ``), deliver.Uncertain},
		"sent nothing, but had effects":   {failure("runtime_unavailable", `"requestSent":false,"effectsApplied":true`), deliver.Uncertain},
		"error with a success":            {`{"ok":true,"error":{"code":"runtime_unavailable","data":{` + nothing + `}}}`, deliver.Uncertain},
		"neither error nor success":       {`{"ok":false}`, deliver.Uncertain},
		"endless answer":                  {taken + strings.Repeat(" ", maxAnswer), deliver.Uncertain},
		"unknown error, claims no effect": {failure("something_new", nothing), deliver.Uncertain},
		"no receipt":                      {`{"ok":true,"result":{}}`, deliver.Uncertain},
		"no answer":                       {``, deliver.Uncertain},
		"not JSON":                        {`Segmentation fault`, deliver.Uncertain},
	} {
		chat, calls := fake(t, c.answer)
		r := chat.Deliver(t.Context(), deliver.Message{Text: "x"})
		if r.Outcome != c.want {
			t.Errorf("%s: got %v, want %v", name, r, c.want)
		}
		// Only what may have reached the chat counts for the hourly limit.
		if r.NotLaunched != (c.want != deliver.Uncertain) {
			t.Errorf("%s: not launched = %v", name, r.NotLaunched)
		}
		if n := len(calls()); n != 1 {
			t.Errorf("%s: %d calls; without a request identifier there is nothing to ask", name, n)
		}
	}
}

func TestUnclearSendIsAskedNotRepeated(t *testing.T) {
	unclear := failure("runtime_timeout", `"requestSent":true,"orchestrationRequestId":"req-9"`)
	// What Orca 1.4.323 says when the connection breaks: only the identifier.
	broken := failure("runtime_unavailable", `"orchestrationRequestId":"req-9"`)
	lost := failure("retry_not_replayable", `"effectsApplied":false`)

	chat, calls := fake(t, unclear, unclear, receipt("req-9"))
	if r := chat.Deliver(t.Context(), deliver.Message{Text: "x"}); r.Outcome != deliver.Accepted {
		t.Errorf("got %v", r)
	}
	got := calls()
	if len(got) != 3 {
		t.Fatalf("%d calls", len(got))
	}
	for _, args := range got[1:] {
		if !strings.Contains(args, "--retry-request\nreq-9\n") {
			t.Errorf("sent again instead of asking: %q", args)
		}
	}

	chat, calls = fake(t, broken, lost, lost, lost)
	if r := chat.Deliver(t.Context(), deliver.Message{Text: "x"}); r.Outcome != deliver.Uncertain || len(calls()) != 4 {
		t.Errorf("broken connection: got %v after %d calls", r, len(calls()))
	}

	// The receipt of some other request says nothing about this one.
	chat, _ = fake(t, unclear, taken, taken, taken)
	if r := chat.Deliver(t.Context(), deliver.Message{Text: "x"}); r.Outcome != deliver.Uncertain {
		t.Errorf("another receipt: got %v", r)
	}

	// A question that finds nothing does not make the first send any clearer.
	chat, _ = fake(t, unclear, lost, lost, lost)
	if r := chat.Deliver(t.Context(), deliver.Message{Text: "x"}); r.Outcome != deliver.Uncertain || !strings.Contains(r.Detail, "req-9") {
		t.Errorf("got %v", r)
	}
}

func TestNeverStarted(t *testing.T) {
	chat := Chat{Session: "orca_session_id:0000", Command: filepath.Join(t.TempDir(), "missing")}
	if r := chat.Deliver(t.Context(), deliver.Message{}); r.Outcome != deliver.NotNow || !r.NotLaunched {
		t.Errorf("got %v", r)
	}
	chat.Command = "/bin/sh"
	if r := chat.Deliver(t.Context(), deliver.Message{Text: strings.Repeat("x", 8<<20)}); r.Outcome != deliver.Rejected || !r.NotLaunched {
		t.Errorf("too long: got %v", r)
	}
}

// script is a chat whose Orca command does whatever is written.
func script(t *testing.T, text string) Chat {
	t.Helper()
	path := filepath.Join(t.TempDir(), "orca")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+text), 0o700); err != nil {
		t.Fatal(err)
	}
	return Chat{Session: "orca_session_id:0000", Command: path}
}

// The exit code and the answer must agree.
func TestExitCodeContradictsTheAnswer(t *testing.T) {
	for name, text := range map[string]string{
		"receipt, but failed": `case "$*" in *--retry-request*) exit 1;; esac; echo '` + taken + `'; exit 1`,
		"error, but exit 0":   `echo '` + failure("runtime_unavailable", `"requestSent":false`) + `'`,
	} {
		if r := script(t, text).Deliver(t.Context(), deliver.Message{Text: "x"}); r.Outcome != deliver.Uncertain {
			t.Errorf("%s: got %v", name, r)
		}
	}
}

func TestOutOfTimeStopsEverything(t *testing.T) {
	alive := filepath.Join(t.TempDir(), "alive")
	t.Setenv("ALIVE", alive)
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	// It says that nothing was sent, but goes on working.
	chat := script(t, `echo '`+failure("runtime_unavailable", `"requestSent":false`)+`'
(sleep 1.5; touch "$ALIVE") >/dev/null 2>&1 &
wait`)
	if r := chat.Deliver(ctx, deliver.Message{Text: "x"}); r.Outcome != deliver.Uncertain {
		t.Errorf("got %v", r)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(alive); err == nil {
		t.Error("something outlived the limit")
	}
}

func TestNew(t *testing.T) {
	if _, err := New("", func(any) error { return nil }); err == nil {
		t.Error("accepted a target without a chat")
	}
}
