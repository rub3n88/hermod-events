package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rub3n88/hermod-events/internal/event"
	"github.com/rub3n88/hermod-events/internal/program"
	"github.com/rub3n88/hermod-events/internal/rules"
)

var kinds = map[string]Kind{"program": program.New}

const good = `
[source.shop]
verify = { kind = "hmac-sha256", header = "X-Signature" }
secret = "file:shop.secret"
[[rule]]
source = "shop"
where = { paid = true }
to = ["till"]
[target.till]
kind = "program"
command = ["cat"]
`

func load(t *testing.T, text string, mode os.FileMode) (*Config, error) {
	t.Helper()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"config.toml": text, "shop.secret": "invented\n", "long.secret": strings.Repeat("a1", 12),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	return Load(dir, kinds)
}

func TestDefaults(t *testing.T) {
	c, err := load(t, good, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	till := c.Targets[0]
	if c.Listen != "127.0.0.1:8787" || till.MaxPerHour != 10 || till.Timeout != 30*time.Minute || c.Rules[0].Expires != 168*time.Hour {
		t.Errorf("got %+v", c)
	}
	if till.Destination == nil {
		t.Error("no destination")
	}
	if till.OnlyIf != nil {
		t.Error("a filter nobody asked for")
	}
}

func TestLimits(t *testing.T) {
	for settings, want := range map[string]int{
		`input = "text"`:                        10,
		`input = "json"`:                        600,
		"input = \"json\"\nmax_per_hour = 3":    3,
		"input = \"json\"\nmax_per_hour = 5000": 5000,
		"input = \"text\"\nmax_per_hour = 5000": 5000,
	} {
		c, err := load(t, good+settings, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if got := c.Targets[0]; got.MaxPerHour != want || got.JSON != strings.Contains(settings, "json") {
			t.Errorf("%s: limit %d, JSON %v", settings, got.MaxPerHour, got.JSON)
		}
	}
}

func TestProblems(t *testing.T) {
	for name, c := range map[string]struct{ old, new, want string }{
		"open to the network":      {"[source.shop]", "listen = \"0.0.0.0:80\"\n[source.shop]", "loopback"},
		"mistyped setting":         {`command = ["cat"]`, "command = [\"cat\"]\nmax_per_huor = 1", "max_per_huor"},
		"unknown input":            {`command = ["cat"]`, "command = [\"cat\"]\ninput = \"JSON\"", "input must be"},
		"empty input":              {`command = ["cat"]`, "command = [\"cat\"]\ninput = \"\"", "input must be"},
		"instructions with JSON":   {`command = ["cat"]`, "command = [\"cat\"]\ninput = \"json\"\ninstructions = \"Do it\"", `use input = "text" for an agent`},
		"fields with JSON":         {`command = ["cat"]`, "command = [\"cat\"]\ninput = \"json\"\nfields = [\"id\"]", "fields does not work"},
		"empty filter":             {`command = ["cat"]`, "command = [\"cat\"]\nonly_if = []", "only_if: must be"},
		"filter without a name":    {`command = ["cat"]`, "command = [\"cat\"]\nonly_if = [\"\"]", "only_if: must be"},
		"unknown kind":             {`"program"`, `"pigeon"`, "kind must be"},
		"no command":               {`command = ["cat"]`, "", "command"},
		"unknown target":           {`["till"]`, `["tilt"]`, `no target "tilt"`},
		"unknown source":           {`source = "shop"`, `source = "shpo"`, `no source "shpo"`},
		"rule to nobody":           {`["till"]`, `[]`, "needs to"},
		"where with a list":        {`paid = true`, `paid = [1]`, "the value must be"},
		"decimal":                  {`paid = true`, `paid = 0.1`, "decimals"},
		"decimal, whole":           {`paid = true`, `paid = 100.0`, "decimals"},
		"decimal, long":            {`paid = true`, `paid = 0.10000000000000001`, "decimals"},
		"decimal, too small":       {`paid = true`, `paid = 1e-400`, "decimals"},
		"exponent":                 {`paid = true`, `paid = 1e2`, "exponent"},
		"not a number":             {`paid = true`, `paid = nan`, "decimals"},
		"beyond an integer":        {`paid = true`, `paid = 9223372036854775808`, "out of range"},
		"zero limit":               {`command = ["cat"]`, "command = [\"cat\"]\nmax_per_hour = 0", "at least 1"},
		"bad duration":             {`to = ["till"]`, "to = [\"till\"]\nexpires = \"7d\"", "duration"},
		"secret in the file":       {`"file:shop.secret"`, `"invented"`, "file:path"},
		"missing secret":           {`shop.secret`, `other.secret`, "no such file"},
		"no verification":          {`kind = "hmac-sha256", header = "X-Signature"`, "", "verify kind"},
		"unsigned with short word": {`kind = "hmac-sha256", header = "X-Signature"`, `kind = "none"`, "at least 24"},
		"bad reference":            {`secret =`, "id_from = \"X-Id\"\nsecret =", "id_from"},
		"bad name":                 {"[target.till]", "[target.\"a/b\"]", "letters"},
	} {
		text := strings.Replace(good, c.old, c.new, 1)
		if text == good {
			t.Fatalf("%s changes nothing", name)
		}
		if _, err := load(t, text, 0o600); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// From the text of the file to the target: no step may round a number.
func TestWholeNumbersAreExact(t *testing.T) {
	c, err := load(t, strings.Replace(good, "paid = true", "n = 9007199254740993", 1), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	for number, want := range map[string]bool{
		"9007199254740993":   true,
		"9007199254740993.0": true,
		"9007199254740992":   false,
		"9007199254740992.0": false,
		"9007199254740993.1": false,
	} {
		routes := rules.Match(c.Rules, event.Event{Source: "shop", Data: []byte(`{"n":` + number + `}`)})
		if got := len(routes) == 1; got != want {
			t.Errorf("%s: match = %v", number, got)
		}
	}
}

func TestUnsigned(t *testing.T) {
	text := strings.Replace(good, `kind = "hmac-sha256", header = "X-Signature"`, `kind = "none"`, 1)
	c, err := load(t, strings.Replace(text, "shop.secret", "long.secret", 1), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if s := c.Sources["shop"]; s.Scheme != nil || len(s.Token) != 24 {
		t.Errorf("got %+v", s)
	}
}

func TestSecretOthersCanRead(t *testing.T) {
	if _, err := load(t, good, 0o644); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Error(err)
	}
}
