// Command taskline-agent is the outbound collection host.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/stokaro/taskline/internal/agents"
)

func main() {
	if err := run(os.Args[1:], os.Stdin); err != nil {
		fmt.Fprintln(os.Stderr, "taskline-agent:", err)
		os.Exit(1)
	}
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
