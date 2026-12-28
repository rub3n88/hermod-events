// Command hermod receives events from any service and delivers them to your agents.
package main

import (
	"os"

	"github.com/rub3n88/hermod-events/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
