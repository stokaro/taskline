// Command taskline-agent is the outbound collection host.
package main

import (
	"os"

	"github.com/stokaro/taskline/cmd/taskline/agent/agentcmd"
)

func main() { os.Exit(agentcmd.Main(os.Args[1:], os.Stdin, os.Stderr)) }
