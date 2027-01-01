// Command taskline-server serves a single owner's workspace over HTTPS.
package main

import (
	"os"
	_ "time/tzdata"

	"github.com/stokaro/taskline/cmd/taskline/server/servercmd"
)

func main() { os.Exit(servercmd.Main(os.Args[1:], os.Stdout, os.Stderr)) }
