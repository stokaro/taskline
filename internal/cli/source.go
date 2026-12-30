package cli

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func sourceCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{Use: "source", Short: "Manage source connections and collection"}
	cmd.AddCommand(sourceAddCmd(env), sourceSetTokenCmd(env), sourceListCmd(env),
		sourceRunsCmd(env), sourceScheduleCmd(env), sourceRefreshCmd(env),
		sourceCLIProbeCmd(env), sourceMCPManageCmd(env), sourceMCPProbeCmd(env), sourceMCPHTTPProbeCmd(env))
	return cmd
}

func sourceListCmd(env Env) *cobra.Command {
	var task string
	var asJSON, metrics bool
	cmd := &cobra.Command{
		Use: listUse, Short: "List registered sources and schedules", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			var out ipc.ListSourcesResult
			in := ipc.ListSourcesParams{WorkspaceID: s.ws, GatherTaskID: task, IncludeMetrics: metrics}
			if callErr := s.cl.Call(cmd.Context(), ipc.MethodSourcesList, in, &out); callErr != nil {
				return s.close(callErr)
			}
			return s.close(printer{env.Stdout, asJSON || metrics}.sourceSchedules(out))
		},
	}
	cmd.Flags().BoolVar(&metrics, "metrics", false, "include retained workspace review and model budget counters as JSON")
	cmd.Flags().StringVar(&task, "gather-task", "", "list only enabled scopes eligible for this saved task")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the sources and schedules as JSON")
	return cmd
}

func progressStamp(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return stamp(t)
}

func (p printer) sourceSchedules(out ipc.ListSourcesResult) error {
	if p.json {
		return writeJSON(p.w, out)
	}
	var rows strings.Builder
	if len(out.Connections) > 0 {
		rows.WriteString("SOURCE\tPROVIDER\tACCOUNT\tRESOURCES\n")
		for i := range out.Connections {
			c := &out.Connections[i]
			rows.WriteString(c.ID + "\t" + c.Provider + "\t" + strconv.Quote(c.Account) + "\t" +
				strconv.Quote(strings.Join(c.Resources, ", ")) + "\n")
		}
		rows.WriteByte('\n')
	}
	rows.WriteString("CONNECTION\tRESOURCE\tREVISION\tNEXT\tREASON\n")
	for i := range out.Schedules {
		s := &out.Schedules[i]
		reason := string(s.Reason)
		if s.AdaptiveReason != "" {
			reason += " (" + string(s.AdaptiveReason) + ")"
		}
		if w := s.Progress; w != nil {
			reason += " • last check " + progressStamp(s.LastCompleteAt) + " • interpreted " + progressStamp(w.InterpretedAt) +
				" • reconciled " + progressStamp(w.ReconciledAt) +
				" • awaiting interpretation " + strconv.Itoa(w.PendingInterpretation) +
				" • awaiting reconciliation " + strconv.Itoa(w.PendingReconciliation) +
				" • blocked " + strconv.Itoa(w.Blocked) + " • deferred " + strconv.Itoa(w.Deferred)
		}
		rows.WriteString(s.ConnectionID + "\t" + strconv.Quote(s.Resource) + "\t" + strconv.FormatInt(s.Revision, 10) +
			"\t" + stamp(s.NextAt) + "\t" + reason + "\n")
	}
	return p.table(rows.String())
}

func sourceRunsCmd(env Env) *cobra.Command {
	var limit int
	var asJSON bool
	cmd := &cobra.Command{
		Use: "runs CONNECTION_ID RESOURCE", Short: "Show recent runs and collection coverage", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			params := ipc.SourceRunsParams{WorkspaceID: s.ws, ConnectionID: args[0], Resource: args[1], Limit: limit}
			var out ipc.SourceRunsResult
			if callErr := s.cl.Call(cmd.Context(), ipc.MethodSourcesRuns, params, &out); callErr != nil {
				return s.close(callErr)
			}
			return s.close(printer{env.Stdout, asJSON}.sourceRuns(out))
		},
	}
	cmd.Flags().IntVar(&limit, "limit", ipc.MaxSourceRuns, "the maximum number of runs to show")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the runs as JSON")
	return cmd
}

func (p printer) sourceRuns(out ipc.SourceRunsResult) error {
	if p.json {
		return writeJSON(p.w, out)
	}
	var rows strings.Builder
	rows.WriteString("STARTED\tTRIGGER\tSTATE\tCOVERAGE\tCHANGES\tFAILURE\n")
	for i := range out.Runs {
		r := &out.Runs[i]
		rows.WriteString(stamp(r.StartedAt) + "\t" + string(r.Trigger) + "\t" + string(r.State) + "\t" + string(r.Coverage) +
			"\t" + strconv.Itoa(r.Changes) + "\t" + r.Failure + "\n")
	}
	return p.table(rows.String())
}

type sourceScheduleFlags struct {
	every, jitter            time.Duration
	adaptiveMin, adaptiveMax time.Duration
	cron, zone               string
	capability               string
	revision                 int64
	paused                   bool
	mutationFlags
}

func sourceScheduleCmd(env Env) *cobra.Command {
	var flags sourceScheduleFlags
	cmd := &cobra.Command{
		Use:   "schedule CONNECTION_ID RESOURCE (--every DURATION | --cron EXPRESSION) --revision N",
		Short: "Set the schedule for one source resource",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			schedule, err := flags.schedule(cmd)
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
			params := ipc.SetSourceScheduleParams{
				WorkspaceID: s.ws, IdempotencyKey: k, ConnectionID: args[0], Resource: args[1],
				ExpectedRevision: flags.revision, Schedule: schedule, Capability: ipc.AcquisitionCapability(flags.capability),
				JitterSeconds: int64(flags.jitter / time.Second), Enabled: !flags.paused,
			}
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, expectation{revision: flags.revision},
				ipc.MethodSourcesSetSchedule, retryFlags(k), params))
		},
	}
	flags.register(cmd)
	return cmd
}

func (f *sourceScheduleFlags) register(cmd *cobra.Command) {
	f.mutationFlags.register(cmd)
	flags := cmd.Flags()
	flags.DurationVar(&f.every, "every", 0, "the collection interval")
	flags.DurationVar(&f.adaptiveMin, "adaptive-min", 0, "the fastest adaptive collection interval")
	flags.DurationVar(&f.adaptiveMax, "adaptive-max", 0, "the slowest adaptive collection interval")
	flags.StringVar(&f.cron, "cron", "", "a five-field cron expression")
	flags.StringVar(&f.zone, "zone", "", "the IANA time zone, required for cron")
	flags.StringVar(&f.capability, "capability", "delta", "the acquisition capability")
	flags.DurationVar(&f.jitter, "jitter", 0, "the maximum delay added to a scheduled slot")
	flags.Int64Var(&f.revision, "revision", -1, "the last schedule revision, or 0 when creating it")
	flags.BoolVar(&f.paused, "paused", false, "store the schedule without enabling it")
	cmd.MarkFlagsOneRequired("every", "cron")
	cmd.MarkFlagsMutuallyExclusive("every", "cron")
	cmd.MarkFlagsRequiredTogether("adaptive-min", "adaptive-max")
	cmd.MarkFlagsMutuallyExclusive("cron", "adaptive-min")
}

func (f *sourceScheduleFlags) schedule(cmd *cobra.Command) (ipc.Schedule, error) {
	if f.revision < 0 {
		return ipc.Schedule{}, errors.New("--revision must be the last schedule revision or 0 when creating it")
	}
	if f.jitter < 0 || f.jitter%time.Second != 0 {
		return ipc.Schedule{}, errors.New("--jitter must be a nonnegative whole number of seconds")
	}
	if cmd.Flags().Changed("cron") {
		if strings.TrimSpace(f.cron) == "" || strings.TrimSpace(f.zone) == "" {
			return ipc.Schedule{}, errors.New("--cron requires a five-field expression and --zone")
		}
		return ipc.Schedule{Kind: "cron", Cron: f.cron, Zone: f.zone}, nil
	}
	if !wholeSeconds(f.every) {
		return ipc.Schedule{}, errors.New("--every must be a positive whole number of seconds")
	}
	if cmd.Flags().Changed("adaptive-min") && (!wholeSeconds(f.adaptiveMin) || !wholeSeconds(f.adaptiveMax)) {
		return ipc.Schedule{}, errors.New("--adaptive-min and --adaptive-max must be positive whole numbers of seconds")
	}
	return ipc.Schedule{
		Kind: "interval", EverySeconds: int64(f.every / time.Second), Zone: f.zone,
		AdaptiveMinSeconds: int64(f.adaptiveMin / time.Second), AdaptiveMaxSeconds: int64(f.adaptiveMax / time.Second),
	}, nil
}

// wholeSeconds reports whether d is a positive whole number of seconds.
func wholeSeconds(d time.Duration) bool { return d > 0 && d%time.Second == 0 }

func sourceRefreshCmd(env Env) *cobra.Command {
	var task, reevaluate string
	var flags mutationFlags
	cmd := &cobra.Command{
		Use: "refresh CONNECTION_ID RESOURCE", Short: "Request a refresh of one source resource", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			k, err := key(env, flags.key)
			if err != nil {
				return err
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			params := ipc.RefreshSourceParams{
				Reevaluate:   reevaluate,
				GatherTaskID: task,
				WorkspaceID:  s.ws, IdempotencyKey: k, ConnectionID: args[0], Resource: args[1],
			}
			return s.close(s.mutate(cmd.Context(), printer{env.Stdout, flags.asJSON}, expectation{}, ipc.MethodSourcesRefresh,
				retryFlags(k), params))
		},
	}
	cmd.Flags().StringVar(&task, "gather-task", "", "recheck this saved task against the source policy")
	cmd.Flags().StringVar(&reevaluate, "reevaluate", "", "review or rule_changed: reconsider up to 32 retained records without fetching")
	cmd.MarkFlagsMutuallyExclusive("gather-task", "reevaluate")
	flags.register(cmd)
	return cmd
}
