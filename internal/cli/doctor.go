package cli

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"syscall"
	"time"

	"github.com/rub3n88/hermod-events/internal/config"
	"github.com/rub3n88/hermod-events/internal/deliver"
	"github.com/rub3n88/hermod-events/internal/receive"
	"github.com/rub3n88/hermod-events/internal/signature"
	"github.com/rub3n88/hermod-events/internal/store"
)

const lowDisk = 500 << 20

func (a app) doctor(args []string) error {
	f := a.flags("doctor", "")
	if _, err := f.parse(args, 0); err != nil {
		return err
	}
	problems := 0
	good := func(format string, v ...any) { fmt.Fprintf(a.out, "ok       "+format+"\n", v...) }
	look := func(format string, v ...any) { fmt.Fprintf(a.out, "look     "+format+"\n", v...) }
	bad := func(format string, v ...any) {
		problems++
		fmt.Fprintf(a.out, "PROBLEM  "+format+"\n", v...)
	}

	// Loading checks the file, the names, the secrets and their permissions.
	c, err := config.Load(*f.dir, kinds)
	if err != nil {
		bad("%v", err)
		return errReported
	}
	good("configuration: %d source(s), %d rule(s), %d target(s)", len(c.Sources), len(c.Rules), len(c.Targets))
	if info, err := os.Stat(c.Dir); err != nil {
		bad("%v", err)
	} else if info.Mode().Perm()&0o077 != 0 {
		bad("other users can look into %s: run chmod 700 on it", c.Dir)
	}
	for _, name := range slices.Sorted(maps.Keys(c.Sources)) {
		switch scheme := c.Sources[name].Scheme.(type) {
		case nil:
			look("source %s: not signed; anyone who learns its address can send events", name)
		case signature.HMAC:
			if len(scheme.Key) < 24 {
				look("source %s: short HMAC secret; use at least 24 random bytes if the service allows it", name)
			}
		}
		if c.Sources[name].ID == (receive.Ref{}) {
			look("source %s: no id_from, so duplicates cannot be recognised", name)
		}
	}
	for _, t := range c.Targets {
		err := t.Destination.Check()
		if err != nil {
			bad("target %s: %v", t.Name, err)
		}
		if t.OnlyIf != nil {
			if filterErr := t.OnlyIf.Check(); filterErr != nil {
				bad("target %s: only_if: %v", t.Name, filterErr)
				continue
			}
		}
		if err == nil {
			good("target %s", t.Name)
		}
	}
	if c.Alert != nil {
		if err := c.Alert.Check(); err != nil {
			bad("alert: %v", err)
		} else {
			good("alert")
		}
	}
	if listening(c.Listen) {
		good("\"hermod up\" is receiving at %s", c.Listen)
		if outdated(c) {
			bad("%s", restartIt)
		}
	} else if outdated(c) { // it receives at an earlier address
		bad("nothing is receiving at %s: %s", c.Listen, restartIt)
	} else {
		bad("nothing is receiving at %s: start \"hermod up\"", c.Listen)
	}
	var disk syscall.Statfs_t
	if err := syscall.Statfs(c.Dir, &disk); err != nil {
		bad("cannot look at the disk: %v", err)
	} else if free := uint64(disk.Bavail) * uint64(disk.Bsize); free < lowDisk {
		bad("only %d MB free on the disk", free>>20)
	}

	db, err := openStore(c.Dir)
	if err != nil {
		bad("database: %v", err)
		return errReported
	}
	defer db.Close()
	if err := db.Check(context.Background()); err != nil {
		bad("database: %v", err)
	} else {
		good("database")
	}
	groups, err := db.Summary(context.Background())
	if err != nil {
		bad("database: %v", err)
	}
	for _, g := range groups {
		where := fmt.Sprintf("; see \"hermod events --state %s\"", g.State)
		switch {
		case g.State == string(deliver.Accepted), g.State == string(deliver.Skipped), g.State == store.Sending:
		case g.State == store.Unrouted:
			look("%d event(s) matched no rule%s", g.Count, where)
		case g.State == store.Waiting && !hasTarget(c, g.Target):
			bad("%d event(s) waiting for %s, which is not in the configuration%s", g.Count, g.Target, where)
		default:
			look("%d event(s) %s for %s%s", g.Count, g.State, g.Target, where)
		}
	}
	if problems > 0 {
		return errReported
	}
	return nil
}

func listening(address string) bool {
	client := http.Client{Timeout: 2 * time.Second}
	response, err := client.Get("http://" + address + "/healthz")
	if err != nil {
		return false
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 200))
	return response.StatusCode == http.StatusOK && string(body) == "{\"status\":\"hermod\"}\n"
}
