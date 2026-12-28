// Package orca delivers to a chat of Orca, with "orca agent send". It is the only part
// of Hermod that knows Orca exists.
package orca

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/rub3n88/hermod-events/internal/deliver"
)

const (
	sendLimit   = time.Minute // for one call to the command
	recoveries  = 3           // times to ask what became of an unclear send
	recoverWait = 2 * time.Second
	maxAnswer   = 1 << 20 // bytes; a real answer has a few hundred
)

// Chat is a destination: one existing chat.
type Chat struct {
	Session string `toml:"chat"`
	Command string `toml:"orca_command"` // where the CLI is, if not in PATH

	wait time.Duration // between recoveries
}

// New reads the settings of a target of kind "orca".
func New(_ string, decode func(any) error) (deliver.Destination, error) {
	c := Chat{Command: "orca", wait: recoverWait}
	if err := decode(&c); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(c.Session, "orca_session_id:") {
		return nil, errors.New(`needs chat = "orca_session_id:…"`)
	}
	return c, nil
}

func (c Chat) Check() error {
	_, err := exec.LookPath(c.Command)
	return err
}

// Deliver sends the message once. If the answer is lost but Orca gave a request
// identifier, it asks for the receipt of that request, which never sends again.
func (c Chat) Deliver(ctx context.Context, m deliver.Message) deliver.Result {
	result, request := c.send(ctx, m.Text, "")
	for i := 0; i < recoveries && result.Outcome == deliver.Uncertain && request != ""; i++ {
		select {
		case <-ctx.Done():
			return result
		case <-time.After(c.wait):
		}
		again, receipt := c.send(ctx, m.Text, request)
		if again.Outcome == deliver.Accepted && receipt == request {
			return again
		}
		// Any other answer, even a receipt with another identifier, is not about the
		// first send, which stays as uncertain as it was.
	}
	return result
}

// answer is what the CLI prints with --json.
type answer struct {
	OK     bool `json:"ok"`
	Result struct {
		Mutation struct {
			RequestID string `json:"requestId"`
		} `json:"mutation"`
	} `json:"result"`
	Error *struct {
		Code string `json:"code"`
		Data struct {
			EffectsApplied *bool  `json:"effectsApplied"`
			RequestSent    *bool  `json:"requestSent"`
			RequestID      string `json:"orchestrationRequestId"`
		} `json:"data"`
	} `json:"error"`
}

func (c Chat) send(ctx context.Context, text, retry string) (deliver.Result, string) {
	ctx, cancel := context.WithTimeout(ctx, sendLimit)
	defer cancel()
	// "--text=" because the text may begin with a dash.
	args := []string{"agent", "send", c.Session, "--text=" + text, "--json"}
	if retry != "" {
		args = append(args, "--retry-request", retry)
	}
	cmd := exec.CommandContext(ctx, c.Command, args...)
	var out capped
	cmd.Stdout = &out
	cmd.WaitDelay = 2 * time.Second
	// Out of time, stop the command and whatever it started: something left running
	// could still send.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	// Started from a terminal of Orca, its variables would make Hermod pass for the
	// agent of that terminal, or send to another server.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "ORCA_") })

	if err := cmd.Start(); err != nil {
		if errors.Is(err, syscall.E2BIG) {
			return deliver.Result{Outcome: deliver.Rejected, Detail: "the text is too long for a command; choose fewer fields", NotLaunched: true}, ""
		}
		return deliver.Result{Outcome: deliver.NotNow, Detail: "cannot run the Orca command: " + err.Error(), NotLaunched: true}, ""
	}
	waitErr := cmd.Wait()

	var a answer
	err := json.Unmarshal(out.kept.Bytes(), &a)
	if out.dropped {
		err = errors.New("too long")
	}
	if err != nil {
		detail := "unreadable answer from Orca"
		if waitErr != nil {
			detail += ": " + waitErr.Error()
		}
		return deliver.Result{Outcome: deliver.Uncertain, Detail: detail}, ""
	}
	result, request := a.read(waitErr == nil)
	if ctx.Err() != nil && waitErr != nil {
		result = deliver.Result{Outcome: deliver.Uncertain, Detail: "Orca did not end in time"}
	}
	return result, request
}

// read says what an answer proves, and gives the request identifier to ask with. The
// exit code, the "ok" and the rest must agree: an answer that contradicts itself proves
// nothing.
func (a answer) read(exitedWell bool) (deliver.Result, string) {
	request := a.Result.Mutation.RequestID
	if a.Error == nil {
		switch {
		case !a.OK || request == "":
			return deliver.Result{Outcome: deliver.Uncertain, Detail: "Orca answered without a receipt"}, request
		case !exitedWell:
			return deliver.Result{Outcome: deliver.Uncertain, Detail: "Orca gave a receipt, but failed; request " + request}, request
		}
		return deliver.Result{Outcome: deliver.Accepted, Detail: "Orca request " + request}, request
	}
	e := a.Error
	if e.Data.RequestID != "" {
		request = e.Data.RequestID
	}
	if a.OK || exitedWell || a.Result.Mutation.RequestID != "" {
		return deliver.Result{Outcome: deliver.Uncertain, Detail: "Orca answered with an error and a success at once: " + e.Code}, request
	}
	is := func(b *bool, want bool) bool { return b != nil && *b == want }
	nothing := is(e.Data.RequestSent, false) || is(e.Data.EffectsApplied, false)
	something := is(e.Data.RequestSent, true) || is(e.Data.EffectsApplied, true)
	outcome := deliver.Uncertain
	switch e.Code {
	// The list of codes is closed on purpose, and Orca must also say that nothing was
	// sent. Any other error may come after the chat took the message.
	case "runtime_unavailable", "runtime_timeout":
		// An answer without these data proves nothing, not even when Orca was never opened.
		if is(e.Data.RequestSent, false) && !something {
			outcome = deliver.NotNow
		}
	case "agent_unknown", "agent_unavailable", "agent_invalid_id", "agent_provider_id",
		"agent_terminal_handle", "agent_terminal_unsupported":
		if is(e.Data.EffectsApplied, false) && !something {
			outcome = deliver.NotNow
		}
	case "invalid_argument":
		if nothing && !something {
			outcome = deliver.Rejected
		}
	}
	detail := "Orca error " + e.Code
	if e.Data.RequestID != "" {
		detail += ", request " + e.Data.RequestID
	}
	// Any other outcome means here that Orca said it sent nothing, so no agent started.
	return deliver.Result{Outcome: outcome, Detail: detail, NotLaunched: outcome != deliver.Uncertain}, request
}

// capped keeps the first bytes written to it and lets go of the rest.
type capped struct {
	kept    bytes.Buffer
	dropped bool
}

func (c *capped) Write(p []byte) (int, error) {
	room := maxAnswer - c.kept.Len()
	if len(p) > room {
		c.dropped = true
		c.kept.Write(p[:room])
	} else {
		c.kept.Write(p)
	}
	return len(p), nil
}
