package cli

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"strconv"

	"github.com/go-extras/errx"
	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func changesCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{Use: "changes", Short: "Follow the workspace's change feed through the running core"}
	cmd.AddCommand(changesWatchCmd(env))
	return cmd
}

func changesWatchCmd(env Env) *cobra.Command {
	var (
		epoch string
		after int64
	)
	cmd := &cobra.Command{
		Use:   "watch",
		Short: "Print the workspace's commits as JSON lines while they happen",
		Long: "Print the workspace's commits as JSON lines until interrupted. The first line is the epoch and the last " +
			`commit when the watch started, {"epoch":...,"seq":...}. Each later line is a notification as the core sends it: ` +
			"changes.committed names the kind, ID and revision of each entity one commit changed, and changes.resync " +
			"says that the commits up to its seq are not listed, so a reader reads them from the change feed. " +
			"--epoch and --after continue from a position an earlier watch printed, with the commits after it first; " +
			"a position the core cannot continue starts with changes.resync. When the core ends the session, as it " +
			"does when it stops or hands off to a new build, the command fails and names the flags that continue it.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// An empty epoch would send the position without one: the core
			// cannot continue it and answers with a resync through the head,
			// or, after 0, starts at the head.
			if cmd.Flags().Changed("epoch") && epoch == "" {
				return errors.New("--epoch: the epoch must not be empty")
			}
			s, err := open(cmd.Context(), env)
			if err != nil {
				return err
			}
			return s.close(s.watch(cmd.Context(), env.Stdout, ipc.SubscribeChangesParams{Epoch: epoch, AfterSeq: after}))
		},
	}
	cmd.Flags().StringVar(&epoch, "epoch", "", "the epoch of the position to continue from")
	cmd.Flags().Int64Var(&after, "after", 0, "continue after this commit of the epoch")
	// A sequence means nothing without its epoch: the core would answer
	// it with a resync.
	cmd.MarkFlagsRequiredTogether("epoch", "after")
	return cmd
}

// watch subscribes to the workspace's notifications and writes them to w
// until ctx ends, which ends the watch without an error, or the core ends
// the session.
func (s *session) watch(parent context.Context, w io.Writer, q ipc.SubscribeChangesParams) error {
	q.WorkspaceID = s.ws
	var start ipc.SubscribeChangesResult
	if err := s.cl.Call(parent, ipc.MethodChangesSubscribe, q, &start); err != nil {
		return err
	}
	if err := writeLine(w, start); err != nil {
		return err
	}
	ctx, stop := context.WithCancelCause(parent)
	defer stop(nil)
	// The position is the client's own until a notification moves it:
	// the commits up to start.Seq may still be on their way.
	epoch, pos := q.Epoch, q.AfterSeq
	if epoch == "" {
		epoch, pos = start.Epoch, start.Seq
	}
	s.cl.OnNotification(func(n ipc.Notification) {
		if err := writeLine(w, n); err != nil {
			stop(err)
			return
		}
		if n.Method != ipc.NotifyChangesCommitted && n.Method != ipc.NotifyChangesResync {
			return
		}
		var p struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(n.Params, &p); err != nil {
			stop(errx.Wrap("decode the notification", err))
			return
		}
		epoch, pos = start.Epoch, p.Seq
	})
	err := s.cl.Wait(ctx)
	if parent.Err() != nil {
		return nil
	}
	if ctx.Err() != nil {
		return err
	}
	return errx.Wrap("the core ended the watch; continue it with --epoch "+epoch+" --after "+strconv.FormatInt(pos, 10), err)
}

// writeLine writes v as one line of JSON.
func writeLine(w io.Writer, v any) error {
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return errx.Wrap("encode the output", err)
	}
	_, err = w.Write(append(b, '\n'))
	return err
}
