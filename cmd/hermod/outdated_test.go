package main

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// "hermod up" only reads the configuration when it starts. An owner who forgets to restart
// it has to hear so, and not a code 404, or nothing.
func TestChangedConfiguration(t *testing.T) {
	t.Parallel()
	w := &world{t: t, dir: filepath.Join(t.TempDir(), "data")}
	run := func(args ...string) (string, bool) {
		out, err := exec.Command(binary, append(args, "--dir", w.dir)...).CombinedOutput()
		return string(out), err == nil
	}
	if out, ok := run("init"); !ok {
		t.Fatal(out)
	}
	path := filepath.Join(w.dir, "config.toml")
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	free := func() string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().String()
	}
	address := free()
	config := strings.Replace(string(text), "127.0.0.1:8787", address, 1)
	w.write("config.toml", config)
	start := func() *process {
		p := w.up("")
		w.until("receiving", func() bool { return strings.Contains(p.log.String(), "ready") })
		return p
	}
	// says checks a command, and if its answer asks for a restart.
	says := func(when string, restart, ok bool, part string, args ...string) {
		t.Helper()
		out, good := run(args...)
		if strings.Contains(out, "restart") != restart || good != ok || !strings.Contains(out, part) {
			t.Errorf("%s, %v: succeeds %v, says:\n%s", when, args, good, out)
		}
	}

	p := start()
	says("nothing changed", false, true, "is receiving", "doctor")
	says("nothing changed", false, true, "To: printer", "test", "hello")

	more := config + `
[[rule]]
source = "hello"
to     = ["second"]
[target.second]
kind    = "program"
command = ["cat"]
[source.other]
verify = { kind = "standard-webhooks" }
secret = "file:secrets/hello.secret"
`
	w.write("config.toml", more)
	says("changed", true, false, "configuration has changed", "doctor")
	says("changed", true, true, "To: printer.", "test", "hello")
	says("changed", true, false, "404", "test", "other")
	if out, err := exec.Command(binary, "up", "--dir", w.dir).CombinedOutput(); err == nil {
		t.Fatalf("a second one starts: %s", out)
	}
	says("a second one refused to start", true, false, "configuration has changed", "doctor")

	// Another address: the one that runs is not where the new configuration says.
	w.write("config.toml", strings.Replace(more, address, free(), 1))
	says("another address", true, false, "nothing is receiving", "doctor")
	says("another address", true, false, "no answer", "test", "hello")
	w.write("config.toml", more)

	// Killed, so what it wrote is still there, but nothing is running.
	p.kill()
	w.write("config.toml", more+"# another change\n")
	says("killed", false, false, "nothing is receiving", "doctor")
	says("killed", false, false, "no answer", "test", "hello")

	// Then another folder takes the address. Nobody knows here what that one has.
	other := &world{t: t, dir: t.TempDir()}
	other.write("secret", "another-secret-of-enough-length")
	other.write("config.toml", "listen = \""+address+"\"\n[source.token]\nverify = { kind = \"none\" }\nsecret = \"file:secret\"\n")
	q := other.up("")
	other.until("receiving", func() bool { return strings.Contains(q.log.String(), "ready") })
	says("another folder", false, true, "is receiving", "doctor")
	says("another folder, no such source", false, false, "does not have this source, or has another secret", "test", "hello")
	w.write("secrets/token.secret", "one-secret-of-enough-length")
	w.write("config.toml", more+"[source.token]\nverify = { kind = \"none\" }\nsecret = \"file:secrets/token.secret\"\n")
	says("another folder, another address", false, false, "does not have this source, or has another secret", "test", "token")
	q.kill()
	w.write("config.toml", more)

	// The next one writes its own.
	p = start()
	says("restarted", false, true, "is receiving", "doctor")
	says("restarted", false, true, "To: printer, second", "test", "hello")
	says("restarted", false, true, "Stored", "test", "other")

	w.write(filepath.Join("secrets", "hello.secret"), "whsec_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	says("another secret", true, false, "configuration has changed", "doctor")
	says("another secret", true, false, "401", "test", "hello")

	// After a normal stop, there is nothing to restart.
	_ = p.cmd.Process.Signal(os.Interrupt)
	<-p.done
	says("stopped", false, false, "nothing is receiving", "doctor")
	says("stopped", false, false, "no answer", "test", "hello")
}

// Just downloaded or built, hermod is not in the PATH.
func TestCommandsToCopy(t *testing.T) {
	t.Parallel()
	folder := t.TempDir()
	if err := os.Symlink(binary, filepath.Join(folder, "hermod")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, want string }{{"./hermod", "\n  ./hermod up\n"}, {filepath.Join(folder, "hermod"), "\n  hermod up\n"}} {
		cmd := exec.Command(c.name, "init", "--dir", filepath.Join(t.TempDir(), "data"))
		cmd.Dir = folder
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), c.want) {
			t.Errorf("%s: %v\n%s", c.name, err, out)
		}
	}
}
