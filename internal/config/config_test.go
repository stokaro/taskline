package config_test

import (
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/config"
)

func TestResolvePaths(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		goos string
		env  config.Map
		want config.Paths
	}{{
		name: "darwin defaults",
		goos: "darwin",
		env:  config.Map{"HOME": "/Users/synthetic", "TMPDIR": "/var/folders/xy/T/", "XDG_RUNTIME_DIR": "/run/user/501"},
		want: config.Paths{DataDir: "/Users/synthetic/Library/Application Support/Taskline", RuntimeBase: "/tmp"},
	}, {
		name: "darwin ignores XDG data home",
		goos: "darwin",
		env:  config.Map{"HOME": "/Users/synthetic", "XDG_DATA_HOME": "/elsewhere"},
		want: config.Paths{DataDir: "/Users/synthetic/Library/Application Support/Taskline", RuntimeBase: "/tmp"},
	}, {
		name: "linux defaults",
		goos: "linux",
		env:  config.Map{"HOME": "/home/synthetic"},
		want: config.Paths{DataDir: "/home/synthetic/.local/share/taskline", RuntimeBase: "/tmp"},
	}, {
		name: "linux XDG directories",
		goos: "linux",
		env:  config.Map{"HOME": "/home/synthetic", "XDG_DATA_HOME": "/data/", "XDG_RUNTIME_DIR": "/run/user/1000/"},
		want: config.Paths{DataDir: "/data/taskline", RuntimeBase: "/run/user/1000"},
	}, {
		name: "linux ignores relative XDG directories",
		goos: "linux",
		env:  config.Map{"HOME": "/home/synthetic", "XDG_DATA_HOME": "data", "XDG_RUNTIME_DIR": "run"},
		want: config.Paths{DataDir: "/home/synthetic/.local/share/taskline", RuntimeBase: "/tmp"},
	}, {
		name: "overrides win and are cleaned",
		goos: "darwin",
		env:  config.Map{config.EnvDataDir: "/tmp/x/../data/", config.EnvRuntimeDir: "/tmp/rt/"},
		want: config.Paths{DataDir: "/tmp/data", RuntimeBase: "/tmp/rt"},
	}, {
		name: "overrides need no HOME",
		goos: "linux",
		env:  config.Map{config.EnvDataDir: "/srv/taskline"},
		want: config.Paths{DataDir: "/srv/taskline", RuntimeBase: "/tmp"},
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			got, err := config.ResolvePaths(tc.env, tc.goos)
			c.Assert(err, qt.IsNil)
			c.Assert(got, qt.Equals, tc.want)
		})
	}
}

func TestResolvePathsRejects(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		env  config.Map
		msg  string
	}{{
		name: "no HOME",
		env:  config.Map{},
		msg:  "HOME is not set, so the data directory is unknown; set TASKLINE_DATA_DIR",
	}, {
		name: "empty HOME",
		env:  config.Map{"HOME": ""},
		msg:  "HOME is not set, so the data directory is unknown; set TASKLINE_DATA_DIR",
	}, {
		name: "relative HOME",
		env:  config.Map{"HOME": "home"},
		msg:  `HOME must be an absolute path, got "home"`,
	}, {
		name: "relative data override",
		env:  config.Map{config.EnvDataDir: "data"},
		msg:  `TASKLINE_DATA_DIR must be an absolute path, got "data"`,
	}, {
		name: "relative runtime override",
		env:  config.Map{"HOME": "/Users/synthetic", config.EnvRuntimeDir: "rt"},
		msg:  `TASKLINE_RUNTIME_DIR must be an absolute path, got "rt"`,
	}, {
		name: "empty data override",
		env:  config.Map{config.EnvDataDir: ""},
		msg:  `TASKLINE_DATA_DIR must be an absolute path, got ""`,
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			_, err := config.ResolvePaths(tc.env, "darwin")
			c.Assert(err, qt.ErrorMatches, tc.msg)
			c.Assert(err, qt.ErrorIs, config.ErrInvalid)
		})
	}
}

func TestOSEnvReadsTheProcessEnvironment(t *testing.T) {
	c := qt.New(t)
	t.Setenv("TASKLINE_CONFIG_PROBE", "synthetic")

	v, ok := config.OS().Lookup("TASKLINE_CONFIG_PROBE")
	c.Assert(ok, qt.IsTrue)
	c.Assert(v, qt.Equals, "synthetic")

	_, ok = config.OS().Lookup("TASKLINE_CONFIG_PROBE_UNSET")
	c.Assert(ok, qt.IsFalse)
}

func TestMCPTokenFile(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	p, err := config.ResolvePaths(config.Map{"HOME": "/Users/synthetic"}, "darwin")
	c.Assert(err, qt.IsNil)
	c.Assert(p.MCPClientsDir(), qt.Equals, "/Users/synthetic/Library/Application Support/Taskline/mcp-clients")
	c.Assert(p.MCPTokenFile("claude-personal"), qt.Equals,
		"/Users/synthetic/Library/Application Support/Taskline/mcp-clients/claude-personal.token")
}
