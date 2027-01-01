// Package agentcmd implements the worker commands.
package agentcmd

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/stokaro/taskline/internal/agents"
)

// Main runs the worker command and returns its exit status.
func Main(args []string, in io.Reader, stderr io.Writer) int {
	if err := run(args, in); err != nil {
		if _, printErr := fmt.Fprintln(stderr, "taskline-agent:", err); printErr != nil {
			return 2
		}
		return 1
	}
	return 0
}

func run(args []string, in io.Reader) error {
	if len(args) == 0 || args[0] != "enroll" {
		return errors.New("usage: taskline-agent enroll -data DIR -address HOST:PORT [-replace] < issuance.json")
	}
	fs := flag.NewFlagSet("enroll", flag.ContinueOnError)
	dir := fs.String("data", "", "absolute private directory")
	address := fs.String("address", "", "trusted server DNS name and port")
	replace := fs.Bool("replace", false, "replace a previously enrolled token after reset")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("pass the enrollment receipt on standard input")
	}
	mode := agents.First
	if *replace {
		mode = agents.Replacement
	}
	return agents.Enroll(*dir, *address, in, mode)
}
