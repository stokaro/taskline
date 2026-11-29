package cli

import (
	"errors"
	"time"

	"github.com/go-extras/errx"
	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/domain"
	"github.com/stokaro/taskline/internal/platform/tz"
	"github.com/stokaro/taskline/internal/transport/local"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

// A snooze changes the caller's reminders, not the task, so neither
// command takes --revision: the core snoozes whatever reminders the task
// has when the request arrives.

func taskSnoozeCmd(env Env) *cobra.Command {
	var (
		flags         mutationFlags
		until, forDur string
	)
	cmd := &cobra.Command{
		Use:   "snooze ID",
		Short: "Silence your reminders of a task until a time",
		Long: "Silence your reminders of an active task until a time, so none of them alerts before then. The task does " +
			"not change: its deadline, status and revision stay. --until names the end, --for how long from now; with " +
			"neither, the snooze ends at 09:00 tomorrow in the system time zone, which a line on standard error names. " +
			"When no reminder would alert before the end, the snooze adds one that alerts at the end. A retry with " +
			"--idempotency-key must also pass the --until that the first attempt sent, which an unknown outcome names.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			end, computed, err := snoozeEnd(cmd, env, until, forDur)
			if err != nil {
				return err
			}
			k, err := key(env, flags.key)
			if err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			// A --for or the default names a later end at each run, so the
			// repeat names the end this run sent.
			retry := retryFlags(k) + " --until " + end
			err = s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, expectation{}, ipc.MethodTasksSnooze, retry,
				ipc.SnoozeTaskParams{WorkspaceID: s.ws, IdempotencyKey: k, ID: args[0], Until: end})
			if ce, ok := errors.AsType[*local.CallError](err); ok && computed && ce.Code() == ipc.CodeIdempotencyConflict {
				err = errx.Wrap("to repeat an earlier attempt with this key, pass the --until it sent", err)
			}
			return s.close(err)
		},
	}
	flags.register(cmd)
	cmd.Flags().StringVar(&until, "until", "", "when the snooze ends, RFC 3339 with an offset, such as 2026-12-04T09:00:00+01:00")
	cmd.Flags().StringVar(&forDur, "for", "",
		"how long the snooze lasts from now: a whole number from 1 to 9999 and m, h or d (days of 24 hours), such as 30m, 2h or 3d")
	cmd.MarkFlagsMutuallyExclusive("until", "for")
	return cmd
}

// snoozeEnd resolves the end of a snooze from --until and --for with the
// rule the MCP bridge shares ([ipc.SnoozeUntil]). The flag computed is set
// for an end that --for or the default named, which differs at each run. The default
// end is in the system time zone, which the user did not name, so a line on
// standard error names it and the end on its clock.
func snoozeEnd(cmd *cobra.Command, env Env, until, forDur string) (end string, computed bool, err error) {
	f := cmd.Flags()
	var given, duration *string
	if f.Changed("until") {
		given = &until
	}
	if f.Changed("for") {
		duration = &forDur
	}
	var (
		zone string
		loc  *time.Location
	)
	if given == nil && duration == nil {
		if zone, loc, err = snoozeZone(env); err != nil {
			return "", false, err
		}
	}
	now := env.Clock.Now()
	end, err = ipc.SnoozeUntil(given, duration, now, func() (*time.Location, error) { return loc, nil })
	if fe, ok := errors.AsType[*domain.FieldError](err); ok {
		return "", false, errors.New("--" + fe.Field + ": " + fe.Message)
	}
	if err != nil || loc == nil {
		return end, given == nil, err
	}
	note := "taskline: the snooze ends at 09:00 tomorrow in " + zone + ", the system time zone, " +
		domain.FormatInstant(ipc.SnoozePreset(now, loc)) + "; pass --until or --for to choose another end\n"
	return end, true, write(env.Stderr, note)
}

// snoozeZone loads the system time zone, the one of the default end.
func snoozeZone(env Env) (string, *time.Location, error) {
	fail := func(err error) (string, *time.Location, error) {
		return "", nil, errors.New("the system time zone is unknown, so the snooze has no default end of 09:00 tomorrow (" +
			err.Error() + "); pass --until or --for")
	}
	if env.Zone == nil {
		return fail(errors.New("no zone source"))
	}
	zone, err := env.Zone()
	if err != nil {
		return fail(err)
	}
	loc, err := tz.Database{}.Load(zone)
	if err != nil {
		return fail(err)
	}
	return zone, loc, nil
}

func taskEndSnoozeCmd(env Env) *cobra.Command {
	var flags mutationFlags
	cmd := &cobra.Command{
		Use:   "end-snooze ID",
		Short: "End the snooze of your reminders of a task",
		Long: "End the snooze of your reminders of a task. A reminder that a snooze added is canceled; any other " +
			"snoozed reminder alerts again at its planned time, or counts as seen when that time has passed. A task " +
			"with nothing snoozed is unchanged.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			k, err := key(env, flags.key)
			if err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, expectation{}, ipc.MethodTasksEndSnooze,
				retryFlags(k), ipc.EndSnoozeParams{WorkspaceID: s.ws, IdempotencyKey: k, ID: args[0]}))
		},
	}
	flags.register(cmd)
	return cmd
}
