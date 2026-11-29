package application

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/stokaro/taskline/internal/domain"
)

// Effect limits, which the outbox table also enforces.
const (
	maxEffectKind      = 64
	maxEffectDedupeKey = 200
)

// Effect is a durable side-effect intent: work outside the store, such as
// a notification, that a command needs once it commits. A command queues
// it through [Tx.EnqueueEffect] in its own transaction, so the effect
// exists exactly when the change does, and a dispatcher runs it after the
// commit (docs/architecture.md §4). A queued effect is pending, with no
// attempts and no lease.
type Effect struct {
	ID        domain.EffectID
	Workspace domain.WorkspaceID
	// Kind names the work, in lowercase letters, digits, '_' and '.',
	// such as "notify.task_due".
	Kind string
	// DedupeKey identifies the intent within the workspace: a second
	// effect with the key is not queued ([Tx.EnqueueEffect]), so a
	// producer that runs twice does not do the work twice.
	DedupeKey string
	// Payload is a JSON object with what the work needs. It names
	// entities by ID; a secret never belongs in it.
	Payload []byte
	// NotBefore is the earliest time to run the effect; zero means at
	// once.
	NotBefore time.Time
	// CreatedAt is the time of the command.
	CreatedAt time.Time
}

// Validate reports whether e can be queued. A failure is a bug in the
// producer, not a mistake of the caller of the command.
func (e Effect) Validate() error {
	switch {
	case e.ID.IsZero():
		return errInvalidEffect("the ID is missing")
	case e.Workspace.IsZero():
		return errInvalidEffect("the workspace ID is missing")
	case e.CreatedAt.IsZero():
		return errInvalidEffect("the creation time is missing")
	}
	if err := checkEffectKind(e.Kind); err != nil {
		return err
	}
	if n := utf8.RuneCountInString(e.DedupeKey); n < 1 || n > maxEffectDedupeKey || !utf8.ValidString(e.DedupeKey) {
		return errInvalidEffect("the dedupe key must be valid UTF-8 of 1 to " + strconv.Itoa(maxEffectDedupeKey) + " characters")
	}
	var payload map[string]jsontext.Value
	if err := json.Unmarshal(e.Payload, &payload); err != nil || payload == nil {
		return errInvalidEffect("the payload must be a JSON object")
	}
	return nil
}

// commandTx is the transaction a command's apply step writes through. It
// queues only effects of the command's workspace: a producer that names
// another workspace has a bug, and its effect must not run there.
type commandTx struct {
	Tx
	workspace domain.WorkspaceID
}

func (t commandTx) EnqueueEffect(ctx context.Context, e Effect) (bool, error) {
	if e.Workspace != t.workspace {
		return false, errInvalidEffect("the effect is for workspace " + e.Workspace.String() +
			", not the command's workspace " + t.workspace.String())
	}
	return t.Tx.EnqueueEffect(ctx, e)
}

func checkEffectKind(kind string) error {
	if kind == "" || len(kind) > maxEffectKind ||
		strings.TrimLeft(kind, "abcdefghijklmnopqrstuvwxyz0123456789_.") != "" {
		return errInvalidEffect("the kind " + strconv.Quote(kind) + " must be 1 to " + strconv.Itoa(maxEffectKind) +
			" lowercase letters, digits, '_' or '.'")
	}
	return nil
}

func errInvalidEffect(msg string) error { return errors.New("invalid effect: " + msg) }
