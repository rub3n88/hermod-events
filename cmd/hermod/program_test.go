package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The example in the README, and a program that asks for the original content with the
// command line, when the folder was given as a relative --dir and the program starts in
// another one.
func TestProgramWithoutModel(t *testing.T) {
	w := newWorld(t)
	parent := t.TempDir()
	w.dir = filepath.Join(parent, "my data")
	for _, dir := range []string{w.dir, filepath.Join(w.dir, "archive")} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	w.write("secret", string(w.key))
	w.write("config.toml", fmt.Sprintf(`listen = "127.0.0.1:0"
[source.shop]
verify = { kind = "hmac-sha256", header = "X-Signature" }
secret = "file:secret"
id_from = "header:X-Id"
[[rule]]
source = "shop"
to = ["archive", "original"]
[target.archive]
kind    = "program"
command = ["sh", "-c", "cat >> events.jsonl"]
dir     = "archive"
input   = "json"
[target.original]
kind    = "program"
command = ["sh", "-c", '"$0" show "$HERMOD_EVENT" --body > original', %q]
dir     = "archive"
`, binary))

	p := &process{cmd: exec.Command(binary, "up", "--dir", "my data"), done: make(chan struct{})}
	p.cmd.Dir = parent
	p.cmd.Stderr = &p.log
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = p.cmd.Wait(); close(p.done) }()
	t.Cleanup(p.kill)
	w.waitUp(p)
	if !w.send("one") || !w.send("two") {
		t.Fatal("not confirmed")
	}
	for _, r := range w.settled() {
		for _, d := range r.Deliveries {
			if d.State != "delivered" {
				t.Errorf("event %d to %s: %s\n%s", r.Number, d.Target, d.State, p.log.String())
			}
		}
	}
	saved, err := os.ReadFile(filepath.Join(w.dir, "archive", "events.jsonl"))
	lines := strings.Split(string(saved), "\n")
	if err != nil || len(lines) != 3 || !strings.HasPrefix(lines[0], `{"event":1,`) || !strings.HasSuffix(lines[1], `"content":{"id":"two"}}`) {
		t.Errorf("saved %q, %v", saved, err)
	}
	if original, err := os.ReadFile(filepath.Join(w.dir, "archive", "original")); err != nil || string(original) != `{"id":"two"}` {
		t.Errorf("original %q, %v", original, err)
	}
}
