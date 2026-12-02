// Command oneshort is the single binary of OneShort Server. Subcommands decide the role
// (docs/framework/02 §2). Keep this file to one call: all logic lives in internal/app.
package main

import (
	"os"

	"github.com/tian841224/oneshort-backend/internal/app"
)

func main() {
	os.Exit(app.Main(os.Args[1:], os.Stdout, os.Stderr))
}
