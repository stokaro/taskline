// Package config resolves Taskline's configuration from the environment. It
// is the only package allowed to read environment variables and per-user
// directories (the [env] rule in .golangci.yml); everything else receives the
// resolved values, so tests can give any process an explicit environment.
package config

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-extras/errx"
)

// Environment variables that override the default locations. Tests and
// development builds use them to keep a store apart from the real one.
const (
	// EnvDataDir names the directory that holds the store.
	EnvDataDir = "TASKLINE_DATA_DIR"
	// EnvRuntimeDir names the base directory under which the private runtime
	// directory with the socket is created. The single-instance lock stays
	// in the data directory whatever the base.
	EnvRuntimeDir = "TASKLINE_RUNTIME_DIR"
	// EnvHandoffLockFD names the descriptor of the single-instance lock that
	// a core passes to its new image when it replaces itself with the
	// binary at its launch path (docs/architecture.md §5). Only
	// `core serve-local` reads it, and it adopts the descriptor only after
	// checking that it is the lock file.
	EnvHandoffLockFD = "TASKLINE_HANDOFF_LOCK_FD"
)

const darwin = "darwin"

// ErrInvalid classifies a configuration value that cannot be used.
var ErrInvalid = errx.NewSentinel("invalid configuration")

// Env looks up environment variables.
type Env interface {
	// Lookup returns the value of the variable name and whether it is set.
	Lookup(name string) (string, bool)
}

// OS returns the process environment.
func OS() Env { return osEnv{} }

type osEnv struct{}

func (osEnv) Lookup(name string) (string, bool) { return os.LookupEnv(name) }

// Map is an [Env] backed by a map, for tests and for explicit child
// environments.
type Map map[string]string

// Lookup returns m[name].
func (m Map) Lookup(name string) (string, bool) {
	v, ok := m[name]
	return v, ok
}

// Paths are the file-system locations Taskline uses.
type Paths struct {
	// DataDir holds the store. It is created on first use.
	DataDir string
	// RuntimeBase is the directory under which the private per-user runtime
	// directory is created (internal/platform/runtime).
	RuntimeBase string
}

// MCPClientsDir is the directory with the token file of each registered MCP
// client, mcp-clients/<name>.token in the data directory (docs/api-and-mcp.md).
func (p Paths) MCPClientsDir() string { return filepath.Join(p.DataDir, "mcp-clients") }

// MCPTokenFile is the token file of the MCP client name. The caller checks
// the name first: it must be a valid client name, which cannot leave the
// directory.
func (p Paths) MCPTokenFile(name string) string {
	return filepath.Join(p.MCPClientsDir(), name+".token")
}

// ResolvePaths returns the locations for an operating system goos (the value
// of runtime.GOOS) from env.
//
// The data directory is TASKLINE_DATA_DIR when set; otherwise
// ~/Library/Application Support/Taskline on darwin and
// $XDG_DATA_HOME/taskline (default ~/.local/share/taskline) elsewhere.
//
// The runtime base is TASKLINE_RUNTIME_DIR when set; otherwise
// $XDG_RUNTIME_DIR on systems other than darwin when it is set, and /tmp.
// TMPDIR is deliberately not used: it differs between processes of the same
// user (sandboxed agents set their own), and every client of one store must
// derive the same socket path.
func ResolvePaths(env Env, goos string) (Paths, error) {
	data, err := dataDir(env, goos)
	if err != nil {
		return Paths{}, err
	}
	base, err := runtimeBase(env, goos)
	if err != nil {
		return Paths{}, err
	}
	return Paths{DataDir: data, RuntimeBase: base}, nil
}

func dataDir(env Env, goos string) (string, error) {
	if v, ok := env.Lookup(EnvDataDir); ok {
		return absolute(EnvDataDir, v)
	}
	if goos != darwin {
		if v, ok := env.Lookup("XDG_DATA_HOME"); ok && filepath.IsAbs(v) {
			return filepath.Join(filepath.Clean(v), "taskline"), nil
		}
	}
	home, ok := env.Lookup("HOME")
	if !ok || home == "" {
		return "", errx.Classify(errors.New("HOME is not set, so the data directory is unknown; set "+EnvDataDir), ErrInvalid)
	}
	home, err := absolute("HOME", home)
	if err != nil {
		return "", err
	}
	if goos == darwin {
		return filepath.Join(home, "Library", "Application Support", "Taskline"), nil
	}
	return filepath.Join(home, ".local", "share", "taskline"), nil
}

func runtimeBase(env Env, goos string) (string, error) {
	if v, ok := env.Lookup(EnvRuntimeDir); ok {
		return absolute(EnvRuntimeDir, v)
	}
	// The XDG specification says to ignore a relative value.
	if v, ok := env.Lookup("XDG_RUNTIME_DIR"); ok && goos != darwin && filepath.IsAbs(v) {
		return filepath.Clean(v), nil
	}
	return "/tmp", nil
}

// HandoffLockFD returns the descriptor named by [EnvHandoffLockFD] in env,
// and whether the variable is set. A value that is not a decimal number
// from 0 up is refused.
func HandoffLockFD(env Env) (fd int, ok bool, err error) {
	v, ok := env.Lookup(EnvHandoffLockFD)
	if !ok {
		return 0, false, nil
	}
	fd, err = strconv.Atoi(v)
	if err != nil || fd < 0 {
		return 0, true, errx.Classify(errors.New(EnvHandoffLockFD+" must be a descriptor number, got "+strconv.Quote(v)), ErrInvalid)
	}
	return fd, true, nil
}

// HandoffEnviron returns the environment of this process for the new image
// of a core that hands off: every variable, with [EnvHandoffLockFD] set to
// fd ([WithHandoffLockFD]).
func HandoffEnviron(fd int) []string { return WithHandoffLockFD(os.Environ(), fd) }

// WithHandoffLockFD returns a copy of the environment env with
// [EnvHandoffLockFD] set to fd in place of any earlier value.
func WithHandoffLockFD(env []string, fd int) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if name, _, _ := strings.Cut(kv, "="); name != EnvHandoffLockFD {
			out = append(out, kv)
		}
	}
	return append(out, EnvHandoffLockFD+"="+strconv.Itoa(fd))
}

func absolute(name, v string) (string, error) {
	if !filepath.IsAbs(v) {
		return "", errx.Classify(errors.New(name+" must be an absolute path, got "+strconv.Quote(v)), ErrInvalid)
	}
	return filepath.Clean(v), nil
}
