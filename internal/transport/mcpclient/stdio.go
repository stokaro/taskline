// Package mcpclient connects to explicitly selected external MCP servers.
package mcpclient

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/platform/procexec"
)

// Stdio specifies a trusted, explicitly selected launcher. The environment
// is the complete child environment and is never inherited from Taskline.
type Stdio struct {
	Executable string
	Arguments  []string
	Directory  string
	Env        []string
}

type subprocess struct {
	transport *mcpsdk.IOTransport
	process   *procexec.Process
	input     *os.File
	output    *os.File
}

func startStdio(ctx context.Context, spec Stdio) (*subprocess, error) {
	if !filepath.IsAbs(spec.Executable) || !filepath.IsAbs(spec.Directory) {
		return nil, errors.New("the MCP launcher and its working directory need absolute paths")
	}
	childInput, clientInput, err := os.Pipe()
	if err != nil {
		return nil, errors.New("could not create the MCP input pipe")
	}
	clientOutput, childOutput, err := os.Pipe()
	if err != nil {
		return nil, errors.Join(errors.New("could not create the MCP output pipe"), closeFiles(childInput, clientInput))
	}
	child, startErr := procexec.Start(ctx, procexec.Spec{
		Path: spec.Executable, Args: spec.Arguments, Dir: spec.Directory, Env: spec.Env, Stdin: childInput, Stdout: childOutput,
	})
	parentErr := closeFiles(childInput, childOutput)
	if startErr != nil {
		return nil, errors.Join(errors.New("could not start the MCP launcher"), parentErr, closeFiles(clientInput, clientOutput))
	}
	out := &subprocess{
		transport: &mcpsdk.IOTransport{Reader: clientOutput, Writer: clientInput, MaxLineLength: 512 << 10},
		process:   child, input: clientInput, output: clientOutput,
	}
	if parentErr != nil {
		return nil, errors.Join(parentErr, out.stop())
	}
	return out, nil
}

func (s *subprocess) stop() error {
	closeErr := closeFiles(s.input, s.output)
	killErr := s.process.Kill()
	if killErr != nil {
		return errors.Join(closeErr, errors.New("could not stop the MCP launcher"))
	}
	var exit *procexec.ExitError
	if err := s.process.Wait(); err != nil && !errors.As(err, &exit) {
		return errors.Join(closeErr, errors.New("could not reap the MCP launcher"))
	}
	return closeErr
}

func closeFiles(files ...*os.File) error {
	var failed error
	for _, file := range files {
		if err := file.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			failed = errors.New("could not close an MCP pipe")
		}
	}
	return failed
}
