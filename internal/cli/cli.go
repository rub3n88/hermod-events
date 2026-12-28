// Package cli is the command line. It is also where the pieces meet: it is the only
// place that knows every kind of target.
package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"unicode"

	"github.com/rub3n88/hermod-events/internal/config"
	"github.com/rub3n88/hermod-events/internal/orca"
	"github.com/rub3n88/hermod-events/internal/program"
	"github.com/rub3n88/hermod-events/internal/store"
)

// kinds are the destinations this build knows. A new one is added here and nowhere else.
var kinds = map[string]config.Kind{
	"program": program.New,
	"orca":    orca.New,
}

const usage = `Hermod receives events from any service and delivers them to your agents.

Usage: hermod <command> [options]

  init                 create the configuration, with an example that works
  up                   receive and deliver, until you press Ctrl-C
  test <source>        send a signed example event through the real entrance
      --dry-run        only show the exact text or JSON each target would receive
  events               list the latest events and where they are
  show <event>         everything known about one event
      --prompt         the text or JSON its targets receive
      --body           the original content, byte for byte
  replay <event>       deliver an event again, as a new one; an only_if may skip it
  doctor               look for problems
  version              show the version of Hermod, its commit and the version of Go

Every command takes --dir <folder> (default: $HERMOD_DIR, or ~/.hermod).
"hermod <command> --help" shows its options.
`

type app struct {
	in       io.Reader
	out, err io.Writer
}

// errReported ends a command with an error that has already been explained.
var errReported = errors.New("already reported")

// Run runs one command and returns the exit code: 0, 1 if something failed, or 2 if the
// command was not understood.
func Run(args []string, in io.Reader, out, errOut io.Writer) int {
	a := app{in, out, errOut}
	commands := map[string]func(app, []string) error{
		"init": app.init, "up": app.up, "test": app.test, "events": app.events,
		"show": app.show, "replay": app.replay, "doctor": app.doctor,
		"version": app.version,
	}
	if len(args) == 0 {
		fmt.Fprint(errOut, usage)
		return 2
	}
	if args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, usage)
		return 0
	}
	command, ok := commands[args[0]]
	if !ok {
		fmt.Fprintf(errOut, "hermod: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
	err := command(a, args[1:])
	var misuse usageError
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errReported):
		return 1
	case errors.As(err, &misuse):
		fmt.Fprintln(errOut, "hermod:", err)
		return 2
	}
	fmt.Fprintln(errOut, "hermod:", err)
	return 1
}

func (a app) version(args []string) error {
	if _, err := a.flags("version", "").parse(args, 0); err != nil {
		return err
	}
	info, _ := debug.ReadBuildInfo()
	fmt.Fprintln(a.out, "hermod", describe(info), runtime.Version())
	return nil
}

// goCommit finds the commit that Go puts at the end of the version of a copy without a tag.
var goCommit = regexp.MustCompile(`[-.]\d{14}-([0-9a-f]{12})$`)

// describe says the version and the commit of a build. Go notes the whole commit when it
// builds from a copy of the repository. "go install ...@version" downloads the code without
// it: there, either the version ends with part of the commit, or it is the name of a tag.
func describe(info *debug.BuildInfo) string {
	if info == nil || info.Main.Version == "" {
		return "(devel), unknown commit,"
	}
	version, revision, modified := info.Main.Version, "", ""
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			if setting.Value == "true" {
				modified = " (modified)"
			}
		}
	}
	if revision != "" {
		return version + " " + revision + modified
	}
	if found := goCommit.FindStringSubmatch(version); found != nil {
		return version + " " + found[1]
	}
	if version == "(devel)" {
		return version + ", unknown commit,"
	}
	return version + ", the commit of that tag,"
}

type usageError string

func (e usageError) Error() string { return string(e) }

// flags reads the options of a command. Options may come before or after the arguments.
type flags struct {
	*flag.FlagSet
	dir *string
}

func (a app) flags(name, args string) flags {
	set := flag.NewFlagSet(name, flag.ContinueOnError)
	set.SetOutput(a.err)
	set.Usage = func() {
		fmt.Fprintf(a.err, "Usage: hermod %s [options]\n\n", strings.TrimSpace(name+" "+args))
		set.PrintDefaults()
	}
	return flags{set, set.String("dir", defaultDir(), "`folder` with the configuration and the data")}
}

func defaultDir() string {
	if dir := os.Getenv("HERMOD_DIR"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".hermod"
	}
	return filepath.Join(home, ".hermod")
}

func (f flags) wasSet(name string) bool {
	set := false
	f.Visit(func(option *flag.Flag) {
		if option.Name == name {
			set = true
		}
	})
	return set
}

func (f flags) parse(args []string, want int) ([]string, error) {
	var positional []string
	for {
		if err := f.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, usageError(err.Error())
		}
		if f.NArg() == 0 {
			break
		}
		positional = append(positional, f.Arg(0))
		args = f.Args()[1:]
	}
	if len(positional) != want {
		return nil, usageError(fmt.Sprintf("%s takes %d argument(s), not %d; see \"hermod %s --help\"", f.Name(), want, len(positional), f.Name()))
	}
	return positional, nil
}

func eventNumber(s string) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 1 {
		return 0, usageError(fmt.Sprintf("%q is not an event number; see \"hermod events\"", s))
	}
	return n, nil
}

func openStore(dir string) (*store.Store, error) {
	if _, err := os.Stat(config.File(dir)); err != nil {
		return nil, fmt.Errorf("there is no configuration in %s: run \"hermod init\"", dir)
	}
	return store.Open(filepath.Join(dir, "hermod.db"))
}

// clean makes text from outside safe to print: a terminal obeys control characters.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '·'
	}, s)
}
