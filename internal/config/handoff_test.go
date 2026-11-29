package config_test

import (
	"slices"
	"strings"
	"testing"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/config"
)

func TestHandoffLockFD(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		env    config.Map
		fd     int
		set    bool
		errMsg string
	}{{
		name: "unset",
		env:  config.Map{},
	}, {
		name: "descriptor",
		env:  config.Map{config.EnvHandoffLockFD: "7"},
		fd:   7,
		set:  true,
	}, {
		name: "zero is a descriptor",
		env:  config.Map{config.EnvHandoffLockFD: "0"},
		set:  true,
	}, {
		name:   "not a number",
		env:    config.Map{config.EnvHandoffLockFD: "three"},
		set:    true,
		errMsg: `TASKLINE_HANDOFF_LOCK_FD must be a descriptor number, got "three"`,
	}, {
		name:   "negative",
		env:    config.Map{config.EnvHandoffLockFD: "-1"},
		set:    true,
		errMsg: `TASKLINE_HANDOFF_LOCK_FD must be a descriptor number, got "-1"`,
	}, {
		name:   "empty",
		env:    config.Map{config.EnvHandoffLockFD: ""},
		set:    true,
		errMsg: `TASKLINE_HANDOFF_LOCK_FD must be a descriptor number, got ""`,
	}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := qt.New(t)

			fd, set, err := config.HandoffLockFD(tc.env)
			c.Assert(set, qt.Equals, tc.set)
			if tc.errMsg != "" {
				c.Assert(err, qt.ErrorIs, config.ErrInvalid)
				c.Assert(err, qt.ErrorMatches, tc.errMsg)
				c.Assert(fd, qt.Equals, 0)
				return
			}
			c.Assert(err, qt.IsNil)
			c.Assert(fd, qt.Equals, tc.fd)
		})
	}
}

func TestWithHandoffLockFD(t *testing.T) {
	t.Parallel()
	c := qt.New(t)

	env := []string{"HOME=/home/synthetic", config.EnvHandoffLockFD + "=3", "TASKLINE_HANDOFF_LOCK_FDX=1", "PATH=/bin"}
	got := config.WithHandoffLockFD(env, 12)
	c.Assert(got, qt.DeepEquals, []string{
		"HOME=/home/synthetic", "TASKLINE_HANDOFF_LOCK_FDX=1", "PATH=/bin", config.EnvHandoffLockFD + "=12",
	}, qt.Commentf("an earlier value is replaced, a longer name is kept"))
	c.Assert(env[1], qt.Equals, config.EnvHandoffLockFD+"=3", qt.Commentf("the input is not changed"))

	c.Assert(config.WithHandoffLockFD(nil, 0), qt.DeepEquals, []string{config.EnvHandoffLockFD + "=0"})
}

func TestHandoffEnvironKeepsTheProcessEnvironment(t *testing.T) {
	t.Setenv("TASKLINE_TEST_HANDOFF", "kept")
	t.Setenv(config.EnvHandoffLockFD, "99")
	c := qt.New(t)

	env := config.HandoffEnviron(5)
	c.Assert(slices.Contains(env, "TASKLINE_TEST_HANDOFF=kept"), qt.IsTrue)
	c.Assert(env[len(env)-1], qt.Equals, config.EnvHandoffLockFD+"=5")
	n := 0
	for _, kv := range env {
		if strings.HasPrefix(kv, config.EnvHandoffLockFD+"=") {
			n++
		}
	}
	c.Assert(n, qt.Equals, 1)
}
