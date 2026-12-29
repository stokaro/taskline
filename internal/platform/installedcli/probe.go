// Package installedcli checks explicitly selected installed model CLI binaries.
package installedcli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/stokaro/taskline/internal/platform/procexec"
)

const (
	claudeEngine     = "claude"
	probeTimeout     = 5 * time.Second
	probeOutputBytes = 1024
)

var versionToken = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)([-+][A-Za-z0-9.-]+)?$`)

// Version reports the installed identity and its verified version pin.
type Version struct {
	Engine  string `json:"engine"`
	Version string `json:"version"`
}

// Probe invokes only --version using a clean environment and temporary
// working directory. It never authenticates or submits a model request.
func Probe(ctx context.Context, engine, executable, pin string) (Version, error) {
	if err := checkPin(engine, executable, pin); err != nil {
		return Version{}, err
	}
	return probePinned(ctx, engine, executable, pin)
}

func probePinned(ctx context.Context, engine, executable, pin string) (Version, error) {
	version, err := probeVersion(ctx, engine, executable)
	if err != nil {
		return Version{}, err
	}
	if version != pin {
		return Version{}, fmt.Errorf("installed %s version %s differs from pinned version %s", engine, version, pin)
	}
	return Version{Engine: engine, Version: version}, nil
}

func checkPin(engine, executable, pin string) error {
	if engine != claudeEngine && engine != "codex" {
		return errors.New("the installed CLI must be claude or codex")
	}
	if !filepath.IsAbs(executable) {
		return errors.New("the installed CLI executable needs an absolute path")
	}
	if len(pin) > 80 || !versionToken.MatchString(pin) {
		return errors.New("the installed CLI needs an exact version pin")
	}
	return nil
}

func probeVersion(ctx context.Context, engine, executable string) (version string, err error) {
	work, err := os.MkdirTemp("", "taskline-cli-probe-")
	if err != nil {
		return "", errors.New("could not create the CLI probe working directory")
	}
	defer func() {
		version, err = afterCleanup(version, err, os.RemoveAll(work), "could not remove the CLI probe working directory")
	}()
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	out := procexec.NewBuffer(probeOutputBytes)
	proc, err := procexec.Start(ctx, procexec.Spec{
		Path: executable, Dir: work, Args: []string{"--version"}, Env: []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}, Stdout: out,
	})
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("could not start the installed CLI")
	}
	if err := proc.Wait(); ctx.Err() != nil || err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("the installed CLI version probe failed")
	}
	if out.Dropped() > 0 {
		return "", errors.New("the installed CLI version response exceeded its limit")
	}
	return versionFromOutput(engine, out.String())
}

func versionFromOutput(engine, output string) (string, error) {
	line := strings.TrimSpace(output)
	var token string
	var matched bool
	if engine == claudeEngine {
		token, matched = strings.CutSuffix(line, " (Claude Code)")
	} else {
		token, matched = strings.CutPrefix(line, "codex-cli ")
	}
	if !matched || len(token) > 80 || !versionToken.MatchString(token) {
		return "", errors.New("the installed CLI returned an unrecognized version response")
	}
	return token, nil
}

// Both probes and selections must discard an otherwise successful answer
// if cleanup fails. Preserve an earlier failure, including cancellation.
func afterCleanup[T any](result T, err, cleanupErr error, message string) (T, error) {
	if cleanupErr == nil || err != nil {
		return result, err
	}
	var zero T
	return zero, errors.New(message)
}
