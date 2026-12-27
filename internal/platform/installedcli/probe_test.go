package installedcli_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/installedcli"
)

func TestProbeMatchesPinnedVersionWithoutInheritingEnvironment(t *testing.T) {
	t.Setenv("TASKLINE_PROBE_TEST_HEADER", "parent-only")
	const preamble = `test "$#" -eq 1 && test "$1" = --version || exit 3
test -z "${TASKLINE_PROBE_TEST_HEADER-}" || exit 4
case "$PWD" in */taskline-cli-probe-*) ;; *) exit 5;; esac
`
	for _, test := range []struct{ engine, output, pin string }{
		{"claude", "2.1.82 (Claude Code)", "2.1.82"},
		{"codex", "codex-cli 0.114.2", "0.114.2"},
	} {
		t.Run(test.engine, func(t *testing.T) {
			bin := executable(t, preamble+"printf '%s\\n' '"+test.output+"'\n")
			got, err := installedcli.Probe(t.Context(), test.engine, bin, test.pin)
			qt.Assert(t, err, qt.IsNil)
			qt.Assert(t, got, qt.Equals, installedcli.Version{Engine: test.engine, Version: test.pin})
		})
	}
}

func TestProbeRejectsMismatchedAndUnboundedResponses(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ body, failure string }{
		"updated": {`printf '%s\n' 'codex-cli 0.114.3'`, `installed codex version 0\.114\.3 differs from pinned version 0\.114\.2`},
		"alien":   {`printf '%s\n' '2.1.82 (Claude Code)'`, `the installed CLI returned an unrecognized version response`},
		"exits":   {`printf '%s\n' 'private fixture diagnostic' >&2; exit 2`, `the installed CLI version probe failed`},
		"large":   {"printf '%s' '" + strings.Repeat("a", 2048) + "'", `the installed CLI version response exceeded its limit`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := installedcli.Probe(t.Context(), "codex", executable(t, test.body), "0.114.2")
			qt.Assert(t, err, qt.ErrorMatches, test.failure)
			qt.Assert(t, got, qt.Equals, installedcli.Version{})
		})
	}
}

// TestVersionsAreBounded: a pin and an answer of 80 bytes are the longest.
func TestVersionsAreBounded(t *testing.T) {
	t.Parallel()
	version := func(size int) string { return "1.2.3-" + strings.Repeat("a", size-len("1.2.3-")) }
	bin := executable(t, "printf '%s\\n' 'codex-cli "+version(80)+"'\n")
	got, err := installedcli.Probe(t.Context(), "codex", bin, version(80))
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, got.Version, qt.Equals, version(80))
	_, err = installedcli.Probe(t.Context(), "codex", bin, version(81))
	qt.Assert(t, err, qt.ErrorMatches, "the installed CLI needs an exact version pin")
	longer := executable(t, "printf '%s\\n' 'codex-cli "+version(81)+"'\n")
	_, err = installedcli.Probe(t.Context(), "codex", longer, version(80))
	qt.Assert(t, err, qt.ErrorMatches, "the installed CLI returned an unrecognized version response")
}

func TestProbeFollowsCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	wall := clock.Real{}
	start := wall.Now()
	_, err := installedcli.Probe(ctx, "codex", executable(t, "sleep 5 & wait\n"), "0.114.2")
	qt.Assert(t, err, qt.ErrorIs, context.DeadlineExceeded)
	qt.Assert(t, wall.Now().Sub(start) < 3*time.Second, qt.IsTrue)
}

func executable(t *testing.T, body string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "installed binary")
	// A process that a parallel subtest forks while the file is open for
	// writing inherits the descriptor until it execs, and starting the file
	// then fails with ETXTBSY. No fork begins while the lock is held.
	syscall.ForkLock.RLock()
	err := os.WriteFile(file, []byte("#!/bin/sh\n"+body+"\n"), 0o700) // #nosec G306 -- owner-only executable test fixture
	syscall.ForkLock.RUnlock()
	qt.Assert(t, err, qt.IsNil)
	return file
}

func TestSelectionSandboxAndReferences(t *testing.T) {
	t.Parallel()
	for _, engine := range []string{"claude", "codex"} {
		t.Run(engine, func(t *testing.T) {
			t.Parallel()
			home := filepath.Join(t.TempDir(), "profile")
			qt.Assert(t, os.Mkdir(home, 0o700), qt.IsNil)
			output := "1.2.3 (Claude Code)"
			checks := `test "$CLAUDE_CONFIG_DIR" = '` + home + `' && test "$1" = --print || exit 6`
			if engine == "codex" {
				output = "codex-cli 1.2.3"
				checks = `test "$CODEX_HOME" = '` + home + `' && test "$1" = exec && test "$6" = read-only || exit 7`
			}
			script := `if [ "$1" = --version ]; then echo '` + output + `'; exit; fi
` + checks + `
# On macOS TMPDIR can start at /var, a symlink to /private/var.
test . -ef "$HOME" || exit 9
case "$HOME" in */taskline-select-*) ;; *) exit 10;; esac
grep -q 'not an argument' || exit 8
echo '`
			items := []installedcli.Candidate{{Title: "not an argument"}}
			for _, answer := range []string{
				`{"version":1,"indexes":[0]}`, `{"version":1,"indexes":[0,0]}`, `{"version":1,"indexes":[null]}`,
				`{"version":1,"indexes":[1]}`, `{"version":2,"indexes":[]}`, `{"version":1,"indexes":[],"title":"forged"}`,
			} {
				p := installedcli.Profile{Home: home, Engine: engine, Version: "1.2.3", Executable: executable(t, script+answer+"'")}
				indexes, started, err := p.Select(t.Context(), items)
				qt.Assert(t, started, qt.IsTrue)
				if strings.HasSuffix(answer, "[0]}") {
					qt.Assert(t, err, qt.IsNil)
					qt.Assert(t, indexes, qt.DeepEquals, []int{0})
				} else {
					qt.Assert(t, err, qt.IsNotNil)
					qt.Assert(t, indexes, qt.IsNil)
				}
			}
		})
	}
}

func TestLocalSelectionFailuresNeverStartTheModel(t *testing.T) {
	t.Parallel()
	p := installedcli.Profile{
		Home: filepath.Join(t.TempDir(), "private"), Engine: "claude", Version: "1.2.3",
		Executable: executable(t, "echo '9.9.9 (Claude Code)'"),
	}
	qt.Assert(t, os.Mkdir(p.Home, 0o700), qt.IsNil)
	for _, items := range [][]installedcli.Candidate{
		nil, {{Title: "valid input, wrong version"}}, {{Body: strings.Repeat("x", 48<<10)}},
	} {
		_, started, err := p.Select(t.Context(), items)
		qt.Assert(t, err, qt.IsNotNil)
		qt.Assert(t, started, qt.IsFalse)
	}
	p.Home = "."
	_, started, err := p.Select(t.Context(), []installedcli.Candidate{{Title: "invalid home"}})
	qt.Assert(t, err, qt.IsNotNil)
	qt.Assert(t, started, qt.IsFalse)
}

func TestSelectionAcceptsTheExactItemAndByteLimits(t *testing.T) {
	t.Parallel()
	p := installedcli.Profile{
		Home: filepath.Join(t.TempDir(), "private"), Engine: "claude", Version: "1.2.3",
		Executable: executable(t, `if [ "$1" = --version ]; then echo "1.2.3 (Claude Code)"; exit; fi
cat >/dev/null
echo '{"version":1,"indexes":[]}'`),
	}
	qt.Assert(t, os.Mkdir(p.Home, 0o700), qt.IsNil)
	const shell = `[{"title":"","body":""}]`
	items := []installedcli.Candidate{{Body: strings.Repeat("x", (48<<10)-len(shell))}}
	for _, batch := range [][]installedcli.Candidate{items, make([]installedcli.Candidate, 25)} {
		indexes, started, err := p.Select(t.Context(), batch)
		qt.Assert(t, err, qt.IsNil)
		qt.Assert(t, started, qt.IsTrue)
		qt.Assert(t, indexes, qt.HasLen, 0)
	}
	_, started, err := p.Select(t.Context(), make([]installedcli.Candidate, 26))
	qt.Assert(t, err, qt.IsNotNil)
	qt.Assert(t, started, qt.IsFalse)
}
