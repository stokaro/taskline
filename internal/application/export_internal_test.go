package application

// This file is white-box only to export test hooks to the black-box tests
// of the package; it holds no test.

import (
	"context"
	"maps"
	"slices"
	"time"
)

// CreateTaskThen creates a task as [Service.CreateTask] does and then runs
// then in the transaction the command writes through, as a producer of
// effects in a command does. No command of this build queues an effect
// yet, so the black-box tests reach the command's transaction this way.
func (s *Service) CreateTaskThen(ctx context.Context, actor Actor, cmd CreateTask,
	then func(ctx context.Context, tx Tx) error,
) (MutationResult, error) {
	hash, err := requestHash(CommandCreateTask, cmd.Workspace, cmd.Title)
	if err != nil {
		return MutationResult{}, err
	}
	return s.mutate(ctx, actor, mutation{
		command: CommandCreateTask, workspace: cmd.Workspace, key: cmd.Key, hash: hash,
		apply: func(ctx context.Context, tx Tx, now time.Time) (applied, error) {
			a, err := s.createTask(ctx, tx, actor, cmd, now)
			if err != nil {
				return applied{}, err
			}
			return a, then(ctx, tx)
		},
	})
}

// Subscribers returns how many subscriptions h holds, over all
// workspaces.
func (h *Hub) Subscribers() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	n := 0
	for _, subs := range h.subs {
		n += len(subs)
	}
	return n
}

// DecodeResult decodes a stored result by its command type, as a replay
// does.
func DecodeResult(command string, b []byte) (Entity, error) { return decodeResult(command, b) }

// ResultCommandTypes lists the command types whose stored results this
// build decodes, in order.
func ResultCommandTypes() []string { return slices.Sorted(maps.Keys(receiptResults())) }
