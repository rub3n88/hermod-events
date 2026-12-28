package cli

import (
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/rub3n88/hermod-events/internal/config"
)

//go:embed config.example.toml
var exampleConfig []byte

func (a app) init(args []string) error {
	f := a.flags("init", "")
	if _, err := f.parse(args, 0); err != nil {
		return err
	}
	dir := *f.dir
	if _, err := os.Stat(config.File(dir)); err == nil {
		return fmt.Errorf("%s already exists; nothing was changed", config.File(dir))
	}
	if err := os.MkdirAll(filepath.Join(dir, "secrets"), 0o700); err != nil {
		return err
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key) // never fails
	secret := "whsec_" + base64.StdEncoding.EncodeToString(key) + "\n"
	// The configuration goes last: if it is there, everything is.
	if err := create(filepath.Join(dir, "secrets", "hello.secret"), []byte(secret)); err != nil {
		return err
	}
	if err := create(config.File(dir), exampleConfig); err != nil {
		return err
	}
	fmt.Fprintf(a.out, `Created %[1]s

Now start Hermod, and leave it running:
  %[2]s up
In another terminal, send it an example event:
  %[2]s test hello
`, config.File(dir), invoked())
	return nil
}

// invoked is how to run Hermod again from the same folder. Whoever has just downloaded or
// built it writes ./hermod, because it is not in the PATH.
func invoked() string {
	if os.Args[0] == "./hermod" {
		return "./hermod"
	}
	return "hermod"
}

// create writes a new private file, and leaves an existing one as it is.
func create(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Close())
}
