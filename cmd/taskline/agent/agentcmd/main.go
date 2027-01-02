// Package agentcmd implements the worker commands.
package agentcmd

import (
	"context"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/stokaro/taskline/internal/agentjobs"
	"github.com/stokaro/taskline/internal/agents"
	"github.com/stokaro/taskline/internal/connectors/collector"
	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/privfile"
	"github.com/stokaro/taskline/internal/platform/runtime"
	"github.com/stokaro/taskline/internal/transport/agentstream"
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
	if len(args) > 0 && args[0] == "serve" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return serve(ctx, args[1:])
	}
	if len(args) == 0 || args[0] != "enroll" {
		return errors.New("usage: taskline-agent enroll -data DIR -address HOST:PORT [-replace] < issuance.json, " +
			"or serve -data DIR [-ca FILE] [-profiles FILE]")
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

func serve(ctx context.Context, args []string) (err error) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	data := fs.String("data", "", "private enrollment directory")
	profiles := fs.String("profiles", "", "absolute private file of permitted source profiles")
	ca := fs.String("ca", "", "custom trusted CA bundle in PEM format")
	if parseErr := fs.Parse(args); parseErr != nil {
		return parseErr
	}
	if fs.NArg() != 0 || !filepath.IsAbs(*data) {
		return errors.New("pass an absolute -data directory")
	}
	if prepareErr := privfile.PrepareDirectory(*data); prepareErr != nil {
		return prepareErr
	}
	lock, err := runtime.TryLock(filepath.Join(*data, runtime.LockName))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Release()) }()
	host, err := agents.LoadHost(*data)
	if err != nil {
		return err
	}
	c := agentstream.Client{Host: host, Clock: clock.Real{}}
	if *profiles != "" {
		reader, loadErr := collector.LoadProfiles(*profiles)
		if loadErr != nil {
			return errors.New("invalid or unavailable private worker profiles")
		}
		c.Worker = agentjobs.Worker{Directory: *data, Host: host, Reader: reader}
		c.Capabilities = reader.Capabilities()
	}
	if *ca != "" {
		cert, readErr := os.ReadFile(*ca)
		c.Roots = x509.NewCertPool()
		if readErr != nil || !c.Roots.AppendCertsFromPEM(cert) {
			return errors.New("cannot load trusted CA")
		}
	}
	if runErr := c.Run(ctx); runErr != nil && !errors.Is(runErr, context.Canceled) {
		return errors.New("agent stream stopped, verify server compatibility and enrollment")
	}
	return nil
}
