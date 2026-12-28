package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/rub3n88/hermod-events/internal/alert"
	"github.com/rub3n88/hermod-events/internal/config"
	"github.com/rub3n88/hermod-events/internal/crash"
	"github.com/rub3n88/hermod-events/internal/deliver"
	"github.com/rub3n88/hermod-events/internal/receive"
	"github.com/rub3n88/hermod-events/internal/store"
)

func (a app) up(args []string) error {
	f := a.flags("up", "")
	if _, err := f.parse(args, 0); err != nil {
		return err
	}
	c, err := config.Load(*f.dir, kinds)
	if err != nil {
		return err
	}
	unlock, err := lock(filepath.Join(c.Dir, "hermod.lock"))
	if err != nil {
		return err
	}
	defer unlock()
	defer noteStart(c)()
	listener, err := net.Listen("tcp", c.Listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	db, err := openStore(c.Dir)
	if err != nil {
		return err
	}
	defer db.Close()

	db.Alerts = c.Alert != nil // before anything can fail
	log := slog.New(slog.NewTextHandler(a.err, nil))
	if !db.Alerts {
		err := db.CancelAlerts(context.Background(), func(deliveries int) {
			log.Warn("there is no alert in the configuration any more; what it had not told is cancelled; see \"hermod events\"",
				"deliveries", deliveries)
			crash.At("before-cancel")
		})
		if err != nil {
			return err
		}
	}
	// Nobody else can be delivering: this process has the lock.
	lost, err := db.Recover(context.Background(), time.Now())
	if err != nil {
		return err
	}
	for _, l := range lost {
		log.Error("UNCERTAIN: Hermod stopped while delivering; it may have arrived, and it will not be repeated by itself",
			"event", l.Event, "target", l.Target, "to_repeat", fmt.Sprintf("hermod replay %d", l.Event))
	}
	sweep(db, log)
	groups, err := db.Summary(context.Background())
	if err != nil {
		return err
	}
	for _, g := range groups {
		if g.State == store.Waiting && !hasTarget(c, g.Target) {
			log.Error("events wait for a target that is not in the configuration", "target", g.Target, "events", g.Count)
		}
	}

	engine := &deliver.Engine{Mailbox: db, Journal: db, Targets: c.Targets, Log: log}
	handler := &receive.Handler{Sources: c.Sources, Rules: c.Rules, Inbox: db, Stored: engine.Wake, Log: log}
	server := &http.Server{
		Handler:           handler.Routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       20 * time.Second,
		WriteTimeout:      40 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}

	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	stop, cancelStop := context.WithCancel(context.Background())
	defer cancelStop()
	kill, cancelKill := context.WithCancel(context.Background())
	defer cancelKill()

	var wg sync.WaitGroup
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	wg.Go(func() { engine.Run(stop, kill) })
	if c.Alert != nil {
		alerter := &alert.Alerter{Box: db, Run: c.Alert.Run, Log: log}
		wg.Go(func() { alerter.Serve(stop, kill) })
	}
	wg.Go(func() {
		for {
			select {
			case <-stop.Done():
				return
			case <-time.After(time.Minute):
				sweep(db, log)
			}
		}
	})
	for _, name := range slices.Sorted(maps.Keys(c.Sources)) {
		address := "http://" + listener.Addr().String() + "/in/" + name
		if c.Sources[name].Token != "" {
			address += "/<its secret>"
		}
		log.Info("receiving", "source", name, "address", address)
	}
	log.Info("ready; press Ctrl-C to stop")

	var failure error
	select {
	case <-signals:
	case failure = <-served:
	}
	log.Info("stopping; deliveries under way may finish (Ctrl-C again to interrupt them)")
	cancelStop()
	go func() {
		<-signals
		log.Warn("interrupting the deliveries under way")
		cancelKill()
	}()
	quick, cancelQuick := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelQuick()
	failure = errors.Join(failure, server.Shutdown(quick))
	wg.Wait()
	log.Info("stopped")
	return failure
}

func sweep(db *store.Store, log *slog.Logger) {
	expired, err := db.Sweep(context.Background(), time.Now())
	if err != nil {
		log.Error("cannot clean up; will try again", "error", err)
	}
	for _, l := range expired {
		log.Error("EXPIRED: the event waited too long and was not delivered",
			"event", l.Event, "target", l.Target, "to_repeat", fmt.Sprintf("hermod replay %d", l.Event))
	}
}

func hasTarget(c *config.Config, name string) bool {
	return slices.ContainsFunc(c.Targets, func(t deliver.Target) bool { return t.Name == name })
}

// lock makes sure that only one process delivers. The system releases it when the
// process ends, however it ends.
func lock(path string) (func(), error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("another \"hermod up\" is already running with this folder")
		}
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}

func startedFile(c *config.Config) string { return filepath.Join(c.Dir, "hermod.started") }

// noteStart writes which configuration this process uses, for outdated. The lock says that
// the process is alive. It is of another kind than the one of lock, and in another file,
// because this kind can be looked at without taking it: "hermod doctor" must never stop
// "hermod up" from starting. Only advice depends on it, so a failure is no reason not to
// receive. Closing any other opening of the file in this process would release it.
func noteStart(c *config.Config) func() {
	file, err := os.OpenFile(startedFile(c), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return func() {}
	}
	if syscall.FcntlFlock(file.Fd(), syscall.F_SETLK, &syscall.Flock_t{Type: syscall.F_WRLCK}) == nil {
		_, _ = file.WriteString(c.Fingerprint)
	}
	return func() { _ = file.Close() }
}

// restartIt is what the owner has to know when outdated says yes.
const restartIt = "the configuration has changed since \"hermod up\" started, and it still uses the earlier one: restart it"

// outdated says if a "hermod up" is running with this folder and started with another
// configuration than c. If it cannot know, it says no.
func outdated(c *config.Config) bool {
	file, err := os.Open(startedFile(c))
	if err != nil {
		return false
	}
	defer file.Close()
	held := syscall.Flock_t{Type: syscall.F_RDLCK}
	if syscall.FcntlFlock(file.Fd(), syscall.F_GETLK, &held) != nil || held.Type == syscall.F_UNLCK {
		return false // what is written is from a process that has ended
	}
	started, err := io.ReadAll(file)
	return err == nil && len(started) > 0 && string(started) != c.Fingerprint
}
