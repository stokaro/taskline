package installedcli_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	qt "github.com/frankban/quicktest"

	"github.com/stokaro/taskline/internal/platform/clock"
	"github.com/stokaro/taskline/internal/platform/installedcli"
	"github.com/stokaro/taskline/internal/testlimit"
)

func selectionProfile(t *testing.T, engine, body string) installedcli.Profile {
	t.Helper()
	home := filepath.Join(t.TempDir(), "vendor profile")
	qt.Assert(t, os.Mkdir(home, 0o700), qt.IsNil)
	version := "codex-cli 1.2.3"
	if engine == "claude" {
		version = "1.2.3 (Claude Code)"
	}
	probe := `if [ "$1" = --version ]; then echo '` + version + `'; exit; fi
`
	return installedcli.Profile{Home: home, Engine: engine, Version: "1.2.3", Executable: executable(t, probe+body)}
}

// Both selectors must reach the barrier before either can finish. Each
// fixture records the temporary working directory inside its own home.
const isolatedSelection = `set -eu
test -z "${TASKLINE_SELECTION_PARENT-}"
test . -ef "$HOME"
case "$1" in
    --print)
        test -z "${CODEX_HOME-}"
        profile="$CLAUDE_CONFIG_DIR"
        grep -F 'claude candidate' >/dev/null
        sleep 30 &
        echo "$!" > "$profile/child"
        ;;
    exec)
        test -z "${CLAUDE_CONFIG_DIR-}"
        profile="$CODEX_HOME"
        grep -F 'codex candidate' >/dev/null
        ;;
    *) exit 4 ;;
esac
echo "$HOME" > "$profile/started.tmp"
mv "$profile/started.tmp" "$profile/started"
if [ "$1" = --print ]; then wait; exit 5; fi
# Bound the fixture even if a mutation bypasses the launcher cleanup.
ticks=0
while [ ! -f "$profile/release" ]; do
    test -d "$profile" && test -d "$HOME" && test "$ticks" -lt 1000 || exit 6
    ticks=$((ticks+1))
    sleep 0.02
done
echo '{"version":1,"indexes":[0]}'
`

type selectionResult struct {
	indexes []int
	started bool
	err     error
}

func startSelection(ctx context.Context, p installedcli.Profile) <-chan selectionResult {
	done := make(chan selectionResult, 1)
	go func() {
		items := []installedcli.Candidate{{Title: p.Engine + " candidate"}}
		indexes, started, err := p.Select(ctx, items)
		done <- selectionResult{indexes, started, err}
	}()
	return done
}

func waitForSelection(ctx context.Context, t *testing.T, p installedcli.Profile, done <-chan selectionResult) string {
	t.Helper()
	for {
		data, err := os.ReadFile(filepath.Join(p.Home, "started"))
		if err == nil {
			return strings.TrimSpace(string(data))
		}
		qt.Assert(t, err, qt.ErrorIs, os.ErrNotExist)
		select {
		case r := <-done:
			t.Fatalf("%s finished before the barrier: %v", p.Engine, r.err)
		default:
			qt.Assert(t, clock.Sleep(ctx, clock.Real{}, 10*time.Millisecond), qt.IsNil)
		}
	}
}

func finishSelection(ctx context.Context, t *testing.T, done <-chan selectionResult) selectionResult {
	t.Helper()
	select {
	case result := <-done:
		return result
	case <-ctx.Done():
		t.Fatal("selector did not finish in time")
	}
	return selectionResult{}
}

func TestConcurrentSelectionsUseSeparateHomesAndCancelOnlyTheirOwnGroup(t *testing.T) {
	t.Setenv("TASKLINE_SELECTION_PARENT", "never passed to either selector")
	ctx, cancel := context.WithTimeout(t.Context(), min(5*time.Second*testlimit.Scale, 15*time.Second))
	defer cancel()
	claude := selectionProfile(t, "claude", isolatedSelection)
	codex := selectionProfile(t, "codex", isolatedSelection)
	first, stop := context.WithCancel(ctx)
	defer stop()
	stopped := startSelection(first, claude)
	other := startSelection(ctx, codex)
	one := waitForSelection(ctx, t, claude, stopped)
	two := waitForSelection(ctx, t, codex, other)
	qt.Assert(t, one, qt.Not(qt.Equals), two)
	child, err := os.ReadFile(filepath.Join(claude.Home, "child"))
	qt.Assert(t, err, qt.IsNil)
	pid, err := strconv.Atoi(strings.TrimSpace(string(child)))
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, syscall.Kill(pid, 0), qt.IsNil)
	stop()
	result := finishSelection(ctx, t, stopped)
	qt.Assert(t, result.err, qt.ErrorIs, context.Canceled)
	qt.Assert(t, result.started, qt.IsTrue)
	qt.Assert(t, result.indexes, qt.IsNil)
	for !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		qt.Assert(t, clock.Sleep(ctx, clock.Real{}, 20*time.Millisecond), qt.IsNil)
	}
	_, err = os.Stat(one)
	qt.Assert(t, err, qt.ErrorIs, os.ErrNotExist)
	_, err = os.Stat(two)
	qt.Assert(t, err, qt.IsNil)
	qt.Assert(t, os.WriteFile(filepath.Join(codex.Home, "release"), nil, 0o600), qt.IsNil)
	remaining := finishSelection(ctx, t, other)
	qt.Assert(t, remaining.err, qt.IsNil)
	qt.Assert(t, remaining.started, qt.IsTrue)
	qt.Assert(t, remaining.indexes, qt.DeepEquals, []int{0})
	_, err = os.Stat(two)
	qt.Assert(t, err, qt.ErrorIs, os.ErrNotExist)
}

func TestSelectionRejectsInterruptedOrExcessiveRepliesAfterLaunch(t *testing.T) {
	t.Parallel()
	const reply = `cat >/dev/null
printf '%s' '{"version":1,"indexes":[0]}'
`
	for name, body := range map[string]string{
		"crash":     reply + `echo 'fixture diagnostic' >&2; exit 2`,
		"oversized": reply + `printf '%32768s' ' '`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := selectionProfile(t, "codex", body)
			indexes, started, err := p.Select(t.Context(), []installedcli.Candidate{{Title: "review"}})
			qt.Assert(t, started, qt.IsTrue)
			qt.Assert(t, indexes, qt.IsNil)
			qt.Assert(t, err, qt.ErrorMatches, "the installed CLI selection failed or exceeded its output bound")
		})
	}
}

func TestProfileCheckDoesNotLaunchOrRequireInstalledFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	p := installedcli.Profile{
		Home: filepath.Join(root, "unconfigured"), Engine: "claude", Executable: filepath.Join(root, "missing"), Version: "1.2.3",
	}
	qt.Assert(t, p.Check(), qt.IsNil)
	for _, home := range []string{"", "relative", "/", root + "/../other", root + "/"} {
		p.Home = home
		qt.Check(t, p.Check(), qt.ErrorMatches, "invalid CLI home")
	}
	p.Home = root
	p.Engine = "other"
	_, started, err := p.Select(t.Context(), []installedcli.Candidate{{Title: "title"}})
	qt.Assert(t, err, qt.ErrorMatches, "the installed CLI must be claude or codex")
	qt.Assert(t, started, qt.IsFalse)
}

func TestCancelledProbeDoesNotReportAnInstallationProblem(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	bin := filepath.Join(t.TempDir(), "missing")
	_, err := installedcli.Probe(ctx, "codex", bin, "1.2.3")
	qt.Assert(t, err, qt.ErrorIs, context.Canceled)
	_, err = installedcli.Probe(t.Context(), "codex", bin, "1.2.3")
	qt.Assert(t, err, qt.ErrorMatches, "could not start the installed CLI")
}

func TestAnalysisUsesTheRegisteredModelAndRechecksAuthorization(t *testing.T) {
	t.Parallel()
	for _, engine := range []string{"claude", "codex"} {
		t.Run(engine, func(t *testing.T) {
			t.Parallel()
			p := selectionProfile(t, engine, `
case " $* " in
*" --model test-1.0 "*) ;;
*) exit 7;;
esac
case "$1" in
--print) test "$#" = 15 && test "${15}" = test-1.0 && test -n "$CLAUDE_CONFIG_DIR" || exit 8;;
exec) test "$#" = 13 && test "${13}" = - && test -n "$CODEX_HOME" || exit 9;;
*) exit 10;;
esac
cat
`)
			c := qt.New(t)
			authorize := func(context.Context) error { return nil }
			exact := strings.Repeat("x", 48<<10)
			out, started, err := p.Analyze(t.Context(), "test-1.0", "approved", authorize)
			c.Assert(err, qt.IsNil)
			c.Assert(started, qt.IsTrue)
			c.Assert(string(out), qt.Equals, "approved")
			deny := func(context.Context) error { return context.Canceled }
			_, started, err = p.Analyze(t.Context(), "test-1.0", exact, deny)
			c.Assert(err, qt.ErrorIs, context.Canceled)
			c.Assert(started, qt.IsFalse)
			for _, model := range []string{"--help", "", "model\nnext", "model --tools"} {
				_, started, err = p.Analyze(t.Context(), model, "private", authorize)
				c.Assert(err, qt.IsNotNil)
				c.Assert(started, qt.IsFalse)
			}
			_, started, err = p.Analyze(t.Context(), "test-1.0", exact+"x", authorize)
			c.Assert(err, qt.IsNotNil)
			c.Assert(started, qt.IsFalse)
			_, started, err = p.Analyze(t.Context(), "test-1.0", "private", nil)
			c.Assert(err, qt.IsNotNil)
			c.Assert(started, qt.IsFalse)
		})
	}
}
