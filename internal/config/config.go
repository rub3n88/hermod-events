// Package config reads the owner's configuration: one folder with config.toml, the
// secrets and the data.
//
// The file has two halves. Sources and rules belong to the receiving side; targets, with
// their instructions and limits, belong to the machine where the agents run. Neither
// needs anything from the other but the names of the targets.
package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/rub3n88/hermod-events/internal/deliver"
	"github.com/rub3n88/hermod-events/internal/program"
	"github.com/rub3n88/hermod-events/internal/receive"
	"github.com/rub3n88/hermod-events/internal/rules"
	"github.com/rub3n88/hermod-events/internal/signature"
)

const (
	defaultListen     = "127.0.0.1:8787"
	defaultMaxPerHour = 10
	// For a program that reads JSON, which rarely costs money for each launch. It still
	// stops a loop.
	defaultMaxPerHourJSON = 600
	defaultTimeout        = 30 * time.Minute

	// DefaultExpires is how long an event waits when its rule does not say.
	DefaultExpires = 7 * 24 * time.Hour
)

// Config is a configuration that has been checked.
type Config struct {
	Dir     string // absolute
	Listen  string
	Sources map[string]receive.Source
	Rules   []rules.Rule
	Targets []deliver.Target // sorted by name
	Alert   *program.Alert   // nil if the owner has none

	// Fingerprint changes with any change in config.toml or in the secrets it names. It
	// comes from them, so it stays in the same private folder and is never shown.
	Fingerprint string
}

// Kind builds a destination from the settings of its target. It also gets the folder of
// the configuration, as an absolute path.
type Kind func(dir string, decode func(any) error) (deliver.Destination, error)

type file struct {
	Listen string                    `toml:"listen"`
	Alert  []string                  `toml:"alert"`
	Source map[string]source         `toml:"source"`
	Rule   []rule                    `toml:"rule"`
	Target map[string]toml.Primitive `toml:"target"`
}

type source struct {
	Verify struct {
		Kind     string `toml:"kind"`
		Header   string `toml:"header"`
		Prefix   string `toml:"prefix"`
		Encoding string `toml:"encoding"`
	} `toml:"verify"`
	Secret   string `toml:"secret"`
	IDFrom   string `toml:"id_from"`
	TypeFrom string `toml:"type_from"`
}

type rule struct {
	Source  string         `toml:"source"`
	Types   []string       `toml:"types"`
	Where   map[string]any `toml:"where"`
	To      []string       `toml:"to"`
	Expires string         `toml:"expires"`
}

type target struct {
	Kind         string   `toml:"kind"`
	Instructions string   `toml:"instructions"`
	Fields       []string `toml:"fields"`
	MaxPerHour   *int     `toml:"max_per_hour"`
	Timeout      string   `toml:"timeout"`
	OnlyIf       []string `toml:"only_if"`
}

// File is the path of the configuration inside its folder.
func File(dir string) string { return filepath.Join(dir, "config.toml") }

// Load reads and checks the configuration. It reports every problem it finds, not just
// the first.
func Load(dir string, kinds map[string]Kind) (*Config, error) {
	// Absolute, because programs get it and may start in another folder.
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	var f file
	text, err := os.ReadFile(File(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("there is no configuration in %s: run \"hermod init\"", dir)
	}
	if err != nil {
		return nil, err
	}
	md, err := toml.Decode(string(text), &f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", File(dir), err)
	}
	sum := sha256.New() // of what was really read, not of what the files say later
	_, _ = sum.Write(text)
	c := &Config{Dir: dir, Listen: f.Listen, Sources: map[string]receive.Source{}}
	var problems []error
	report := func(where string, err error) { problems = append(problems, fmt.Errorf("%s: %w", where, err)) }

	if c.Listen == "" {
		c.Listen = defaultListen
	}
	if err := checkLoopback(c.Listen); err != nil {
		report("listen", err)
	}
	// An empty one is a mistake: ignoring it would leave the owner waiting for alerts.
	if f.Alert != nil {
		if c.Alert, err = program.NewAlert(dir, f.Alert); err != nil {
			report("alert", err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(f.Source)) {
		s, err := f.Source[name].build(dir, name, sum)
		if err != nil {
			report("source."+name, err)
		}
		c.Sources[name] = s
	}
	for _, name := range slices.Sorted(maps.Keys(f.Target)) {
		t, err := buildTarget(dir, md, f.Target[name], name, kinds)
		if err != nil {
			report("target."+name, err)
		}
		c.Targets = append(c.Targets, t)
	}
	for i, r := range f.Rule {
		built, err := r.build(f)
		if err != nil {
			report(fmt.Sprintf("rule %d", i+1), err)
		}
		c.Rules = append(c.Rules, built)
	}
	// A mistyped key must not be ignored: it could be a limit.
	for _, key := range md.Undecoded() {
		report(key.String(), errors.New("unknown setting"))
	}
	if err := errors.Join(problems...); err != nil {
		return nil, fmt.Errorf("%s has problems:\n%w", File(dir), err)
	}
	c.Fingerprint = hex.EncodeToString(sum.Sum(nil))
	return c, nil
}

func checkLoopback(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%q is not a loopback address, such as 127.0.0.1; put a tunnel in front to receive from outside", host)
	}
	return nil
}

var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

func checkName(name string) error {
	if !validName.MatchString(name) {
		return errors.New("a name may only have letters, digits, \"-\" and \"_\"")
	}
	return nil
}

// build also adds the secret to sum.
func (s source) build(dir, name string, sum io.Writer) (receive.Source, error) {
	var out receive.Source
	if err := checkName(name); err != nil {
		return out, err
	}
	secret, err := readSecret(dir, s.Secret)
	if err != nil {
		return out, err
	}
	fmt.Fprintf(sum, "%q", secret)
	v := s.Verify
	if v.Kind != "hmac-sha256" && (v.Header != "" || v.Prefix != "" || v.Encoding != "") {
		return out, fmt.Errorf("header, prefix and encoding only apply to verify kind \"hmac-sha256\"")
	}
	idFrom, typeFrom := s.IDFrom, s.TypeFrom
	switch v.Kind {
	case "standard-webhooks":
		scheme, err := signature.NewStandard(secret)
		if err != nil {
			return out, err
		}
		out.Scheme = scheme
		if idFrom == "" {
			idFrom = "header:" + signature.HeaderID
		}
		if typeFrom == "" {
			typeFrom = "body:type"
		}
	case "hmac-sha256":
		if v.Header == "" {
			return out, errors.New("verify needs the header that carries the signature")
		}
		if v.Encoding != "" && v.Encoding != "hex" && v.Encoding != "base64" {
			return out, errors.New(`verify encoding must be "hex" or "base64"`)
		}
		out.Scheme = signature.HMAC{Header: v.Header, Prefix: v.Prefix, Base64: v.Encoding == "base64", Key: []byte(secret)}
	case "none":
		// With no signature, a long secret in the address is the only barrier.
		if len(secret) < 24 || strings.ContainsAny(secret, "/?#% ") {
			return out, errors.New("without a signature, the secret is part of the address: use at least 24 letters and digits")
		}
		out.Token = secret
	default:
		return out, errors.New(`verify kind must be "standard-webhooks", "hmac-sha256" or "none"`)
	}
	if out.ID, err = parseRef(idFrom); err != nil {
		return out, fmt.Errorf("id_from: %w", err)
	}
	if out.Type, err = parseRef(typeFrom); err != nil {
		return out, fmt.Errorf("type_from: %w", err)
	}
	return out, nil
}

func parseRef(s string) (receive.Ref, error) {
	if s == "" {
		return receive.Ref{}, nil
	}
	where, name, _ := strings.Cut(s, ":")
	if name != "" && where == "header" {
		return receive.Ref{Header: name}, nil
	}
	if name != "" && where == "body" {
		return receive.Ref{Path: name}, nil
	}
	return receive.Ref{}, errors.New(`must be "header:Name" or "body:path.to.field"`)
}

// readSecret reads "file:path", relative to the configuration folder. Secrets are never
// written in the configuration itself, which people copy and share.
func readSecret(dir, ref string) (string, error) {
	path, ok := strings.CutPrefix(ref, "file:")
	if !ok || path == "" {
		return "", errors.New(`secret must be "file:path"`)
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("secret: %w", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("secret: other users can read %s: run chmod 600 on it", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("secret: %w", err)
	}
	secret := strings.TrimRight(string(data), "\r\n")
	if secret == "" {
		return "", fmt.Errorf("secret: %s is empty", path)
	}
	return secret, nil
}

func (r rule) build(f file) (rules.Rule, error) {
	out := rules.Rule{Source: r.Source, Types: r.Types, Where: r.Where, To: r.To, Expires: DefaultExpires}
	if _, ok := f.Source[r.Source]; !ok {
		return out, fmt.Errorf("there is no source %q", r.Source)
	}
	if len(r.To) == 0 {
		return out, errors.New(`needs to = ["target", …]`)
	}
	for _, name := range r.To {
		if _, ok := f.Target[name]; !ok {
			return out, fmt.Errorf("there is no target %q", name)
		}
	}
	for path, value := range r.Where {
		switch value.(type) {
		case string, bool, int64:
		case float64:
			// Reading the file has already rounded it: the comparison could be with
			// another number than the one written.
			return out, fmt.Errorf("where %q: numbers with decimals or an exponent cannot be compared exactly; use a whole number, text, true or false", path)
		default:
			return out, fmt.Errorf("where %q: the value must be text, a whole number, true or false", path)
		}
	}
	if r.Expires != "" {
		d, err := parseDuration(r.Expires)
		if err != nil {
			return out, fmt.Errorf("expires: %w", err)
		}
		out.Expires = d
	}
	return out, nil
}

func buildTarget(dir string, md toml.MetaData, p toml.Primitive, name string, kinds map[string]Kind) (deliver.Target, error) {
	out := deliver.Target{Name: name, MaxPerHour: defaultMaxPerHour, Timeout: defaultTimeout}
	if err := checkName(name); err != nil {
		return out, err
	}
	var t target
	if err := md.PrimitiveDecode(p, &t); err != nil {
		return out, err
	}
	kind, ok := kinds[t.Kind]
	if !ok {
		return out, fmt.Errorf("kind must be one of %q", slices.Sorted(maps.Keys(kinds)))
	}
	var err error
	if out.Destination, err = kind(dir, func(v any) error { return md.PrimitiveDecode(p, v) }); err != nil {
		return out, err
	}
	if d, ok := out.Destination.(deliver.JSONReader); ok && d.ReadsJSON() {
		out.JSON, out.MaxPerHour = true, defaultMaxPerHourJSON
		// Next to content from outside, they would look like a task for an agent, without
		// the marks that protect it.
		if t.Instructions != "" {
			return out, errors.New(`instructions does not work with input = "json", which is data for a program without a model: remove it, or use input = "text" for an agent`)
		}
		// Ignoring it would hand over what the owner meant to leave out.
		if t.Fields != nil {
			return out, errors.New(`fields does not work with input = "json", which has the whole content: remove one of them`)
		}
	}
	// An empty one is a mistake: ignoring it would deliver everything.
	if t.OnlyIf != nil {
		if out.OnlyIf, err = program.NewFilter(dir, t.OnlyIf, out.Destination); err != nil {
			return out, fmt.Errorf("only_if: %w", err)
		}
	}
	if strings.ContainsRune(t.Instructions, 0) {
		return out, errors.New("instructions: contains a null character")
	}
	out.Instructions, out.Fields = t.Instructions, t.Fields
	if t.MaxPerHour != nil {
		if *t.MaxPerHour < 1 {
			return out, errors.New("max_per_hour must be at least 1")
		}
		out.MaxPerHour = *t.MaxPerHour
	}
	if t.Timeout != "" {
		if out.Timeout, err = parseDuration(t.Timeout); err != nil {
			return out, fmt.Errorf("timeout: %w", err)
		}
	}
	return out, nil
}

func parseDuration(s string) (time.Duration, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("%q is not a duration such as \"90s\", \"30m\" or \"168h\"", s)
	}
	if d <= 0 {
		return 0, errors.New("must be more than zero")
	}
	return d, nil
}
