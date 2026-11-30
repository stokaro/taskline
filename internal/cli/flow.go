package cli

import (
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/stokaro/taskline/internal/flows"
	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func flowCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{Use: "flow", Short: "Validate, preview and manage deterministic source rules"}
	cmd.AddCommand(flowValidateCmd(env), flowReplayCmd(env), flowGetCmd(env), flowRunsCmd(env), flowDraftCmd(env),
		flowSelectionCmd(env, ipc.MethodFlowsActivate), flowSelectionCmd(env, ipc.MethodFlowsShadow))
	return cmd
}

func flowValidateCmd(env Env) *cobra.Command {
	return &cobra.Command{
		Use: "validate FLOW.json", Short: "Validate one flow version", Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			rule, err := readRule(args[0])
			if err != nil {
				return err
			}
			id, version, hash := rule.Version()
			return write(env.Stdout, id+" version "+strconv.FormatInt(version, 10)+" "+hash+"\n")
		},
	}
}

func flowReplayCmd(env Env) *cobra.Command {
	return &cobra.Command{
		Use: "replay FLOW.json EVENT.json", Short: "Preview the effect of a flow on one fixture event", Args: cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			rule, err := readRule(args[0])
			if err != nil {
				return err
			}
			event, err := readFlowEvent(args[1])
			if err != nil {
				return err
			}
			result, err := rule.Replay(event)
			if err != nil {
				return err
			}
			return writeJSON(env.Stdout, result)
		},
	}
}

func readFlowEvent(path string) (flows.Event, error) {
	raw, err := readFlowInput(path)
	if err != nil {
		return flows.Event{}, err
	}
	var event flows.Event
	if err := json.Unmarshal(raw, &event, json.RejectUnknownMembers(true)); err != nil {
		return flows.Event{}, errors.New("the flow event is not valid JSON for this schema")
	}
	return event, nil
}

func readRule(path string) (*flows.Rule, error) {
	raw, err := readFlowInput(path)
	if err != nil {
		return nil, err
	}
	return flows.Decode(raw)
}

func readFlowInput(path string) ([]byte, error) {
	file, err := os.Open(path) // #nosec G304 -- The user names this fixture on the command line.
	if err != nil {
		return nil, errors.New("could not open the flow input")
	}
	raw, readErr := io.ReadAll(io.LimitReader(file, flows.MaxFileBytes+1))
	closeErr := file.Close()
	if readErr != nil || closeErr != nil {
		return nil, errors.New("could not read the flow input")
	}
	if len(raw) > flows.MaxFileBytes {
		return nil, errors.New("the flow input is too large")
	}
	return raw, nil
}
