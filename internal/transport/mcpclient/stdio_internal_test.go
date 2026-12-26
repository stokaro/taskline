package mcpclient

import (
	"testing"

	qt "github.com/frankban/quicktest"
)

// TestStopTakesAnyEndOfTheLauncher: a launcher that ended by itself and
// one that had to be killed are both stopped, which is no failure of the
// inspection.
func TestStopTakesAnyEndOfTheLauncher(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		script string
		ended  bool
	}{
		"ended": {"exit 0", true}, "failed": {"exit 3", true}, "running": {"while :; do sleep 60; done", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, err := startStdio(t.Context(), Stdio{
				Executable: "/bin/sh", Arguments: []string{"-c", tc.script}, Directory: t.TempDir(), Env: []string{"PATH=/usr/bin:/bin"},
			})
			qt.Assert(t, err, qt.IsNil)
			if tc.ended {
				qt.Check(t, s.process.Wait() == nil, qt.Equals, name == "ended")
			}
			qt.Assert(t, s.stop(), qt.IsNil)
		})
	}
}
