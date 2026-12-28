// Package program delivers to any program: the text, or the event as JSON, goes in
// through standard input and the exit code says what happened. It also runs the filter of
// any target, only_if, and the alert of the owner, which are programs too.
package program

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rub3n88/hermod-events/internal/deliver"
)

// TryLater is the exit code for "not now" (EX_TEMPFAIL in sysexits.h). A program that
// uses it promises that it did nothing and left nothing running.
const TryLater = 75

// Skip is the exit code of a filter for "do not deliver this one". It is not a code that
// a failure usually gives: not 1 or 2, nor those of the shell, sysexits.h or a signal.
const Skip = 10

// Program is a destination that runs a command, without a shell.
type Program struct {
	Command []string `toml:"command"`
	Dir     string   `toml:"dir"`   // where it starts; empty means where Hermod did
	Input   string   `toml:"input"` // "text" or "json"

	config string // folder of the configuration, for HERMOD_DIR
}

// New reads the settings of a target of kind "program". The folder of the configuration
// must be an absolute path.
func New(config string, decode func(any) error) (deliver.Destination, error) {
	p := Program{Input: "text", config: config}
	if err := decode(&p); err != nil {
		return nil, err
	}
	if len(p.Command) == 0 || p.Command[0] == "" {
		return nil, errors.New(`needs command = ["program", "argument", …]`)
	}
	if p.Input != "text" && p.Input != "json" {
		return nil, errors.New(`input must be "text" or "json"`)
	}
	if p.Dir != "" && !filepath.IsAbs(p.Dir) {
		p.Dir = filepath.Join(config, p.Dir)
	}
	return p, nil
}

// ReadsJSON says that the program wants the event as data.
func (p Program) ReadsJSON() bool { return p.Input == "json" }

func (p Program) Check() error {
	if err := p.checkDir(); err != nil {
		return err
	}
	command := p.Command[0]
	if p.Dir != "" && strings.Contains(command, "/") && !filepath.IsAbs(command) {
		command = filepath.Join(p.Dir, command) // as the system will look for it
	}
	_, err := exec.LookPath(command)
	return err
}

func (p Program) checkDir() error {
	if p.Dir == "" {
		return nil
	}
	info, err := os.Stat(p.Dir)
	if err != nil {
		return fmt.Errorf("dir: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("dir: %s is not a folder", p.Dir)
	}
	const enter = 1 // X_OK
	if err := syscall.Access(p.Dir, enter); err != nil {
		return fmt.Errorf("dir: cannot enter %s: %w", p.Dir, err)
	}
	return nil
}

// run starts the command and waits for it. Without a state, it never started, and the
// error says why.
func (p Program) run(ctx context.Context, m deliver.Message) (*os.ProcessState, error) {
	// Starting would fail too, but with an error that seems to be about the program.
	if err := p.checkDir(); err != nil {
		return nil, fmt.Errorf("cannot start the program: %w", err)
	}
	cmd := exec.CommandContext(ctx, p.Command[0], p.Command[1:]...)
	cmd.Stdin = strings.NewReader(m.Text)
	// What the program prints is its own business: it goes where Hermod prints.
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.Dir = p.Dir
	cmd.Env = append(cmd.Environ(), // with PWD, if there is a dir
		"HERMOD_DIR="+p.config)
	if m.Event != 0 { // an alert is not about one event
		cmd.Env = append(cmd.Env,
			"HERMOD_EVENT="+strconv.FormatInt(m.Event, 10),
			"HERMOD_DELIVERY="+strconv.FormatInt(m.Delivery, 10))
	}
	// A group of its own: Ctrl-C reaches Hermod alone, and a stop reaches every child.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("cannot start the program: %w", err)
	}
	err := cmd.Wait()
	return cmd.ProcessState, err
}

func (p Program) Deliver(ctx context.Context, m deliver.Message) deliver.Result {
	state, err := p.run(ctx, m)
	if state == nil {
		return deliver.Result{Outcome: deliver.NotNow, Detail: err.Error(), NotLaunched: true}
	}
	switch code := state.ExitCode(); {
	case code == 0:
		return deliver.Result{Outcome: deliver.Accepted, Detail: "exit code 0"}
	case ctx.Err() != nil:
		return deliver.Result{Outcome: deliver.Uncertain, Detail: "stopped before it ended: " + context.Cause(ctx).Error()}
	case code == TryLater:
		return deliver.Result{Outcome: deliver.NotNow, Detail: fmt.Sprintf("exit code %d", code)}
	case code > 0:
		return deliver.Result{Outcome: deliver.Rejected, Detail: fmt.Sprintf("exit code %d", code)}
	default:
		// Killed by a signal: nobody knows how far it got.
		return deliver.Result{Outcome: deliver.Uncertain, Detail: "ended abnormally: " + err.Error()}
	}
}

// Filter is the only_if of a target.
type Filter struct{ program Program }

// NewFilter makes the filter of a target of any kind. It starts in the folder where the
// target would. A target that is not a program has none, so it is where Hermod started.
func NewFilter(config string, command []string, target deliver.Destination) (Filter, error) {
	if len(command) == 0 || command[0] == "" {
		return Filter{}, errors.New(`must be ["program", "argument", …]`)
	}
	p, _ := target.(Program)
	return Filter{Program{Command: command, Dir: p.Dir, config: config}}, nil
}

func (f Filter) Check() error { return f.program.Check() }

// Decide runs the filter. Only two exit codes are an answer, and only in time.
func (f Filter) Decide(ctx context.Context, m deliver.Message) deliver.Result {
	state, err := f.program.run(ctx, m)
	r := deliver.Result{Outcome: deliver.NotNow}
	switch {
	case state == nil:
		r.Detail = err.Error()
	case ctx.Err() != nil:
		r.Detail = "stopped before it ended: " + context.Cause(ctx).Error()
	case state.ExitCode() < 0:
		r.Detail = "ended abnormally: " + err.Error()
	default:
		r.Detail = fmt.Sprintf("exit code %d", state.ExitCode())
		if state.ExitCode() == 0 {
			r.Outcome = deliver.Accepted
		} else if state.ExitCode() == Skip {
			r.Outcome = deliver.Skipped
		}
	}
	r.Detail = "only_if: " + r.Detail
	return r
}

// Alert is the program that tells the owner that something needs a person.
type Alert struct{ program Program }

// NewAlert makes the alert. It belongs to no target, so it starts in the folder of the
// configuration.
func NewAlert(config string, command []string) (*Alert, error) {
	if len(command) == 0 || command[0] == "" {
		return nil, errors.New(`must be ["program", "argument", …]`)
	}
	return &Alert{Program{Command: command, Dir: config, config: config}}, nil
}

func (a *Alert) Check() error { return a.program.Check() }

// Run gives it the text. Only exit code 0 says that the owner has been told.
func (a *Alert) Run(ctx context.Context, text string) error {
	state, err := a.program.run(ctx, deliver.Message{Text: text})
	switch {
	case state == nil:
		return err
	case state.ExitCode() == 0:
		return nil
	case ctx.Err() != nil:
		return fmt.Errorf("stopped before it ended: %w", context.Cause(ctx))
	case state.ExitCode() < 0:
		return fmt.Errorf("ended abnormally: %w", err)
	}
	return fmt.Errorf("exit code %d", state.ExitCode())
}
