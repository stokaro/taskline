package flows

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
)

// Preview identifies the exact flow version, inspected evidence and route.
type Preview struct {
	Flow     string   `json:"flow_id"`
	Version  int64    `json:"version"`
	Hash     string   `json:"hash"`
	Event    string   `json:"event_id"`
	Evidence string   `json:"evidence_id"`
	Steps    []string `json:"steps"`
	Effect   Effect   `json:"effect"`
}

// Effect is the single terminal instruction. It is a preview only.
type Effect struct {
	Kind       Operation `json:"kind"`
	Key        string    `json:"key,omitzero"`
	Title      string    `json:"title,omitzero"`
	Excerpt    string    `json:"excerpt,omitzero"`
	Scope      string    `json:"scope,omitzero"`
	Connection string    `json:"connection_id,omitzero"`
	Group      string    `json:"group,omitzero"`
}

// Version reports the identity and digest of the validated definition.
func (r *Rule) Version() (string, int64, string) {
	return r.id, r.version, r.hash
}

// Replay evaluates the flow without modifying the event or calling a
// provider. A planned refresh can only name that event's own source scope.
func (r *Rule) Replay(e Event) (Preview, error) {
	if !e.valid() {
		return Preview{}, errors.New("invalid or oversized flow event")
	}
	out := Preview{Flow: r.id, Version: r.version, Hash: r.hash, Event: e.ID, Evidence: e.Evidence}
	next := r.start
	for range MaxSteps {
		step := r.steps[next]
		out.Steps = append(out.Steps, next)
		next = step.Next
		switch step.Operation {
		case Trim:
			if step.Field == Title {
				e.Title = strings.TrimSpace(e.Title)
			} else {
				e.Excerpt = strings.TrimSpace(e.Excerpt)
			}
		case Equals, Contain:
			if !step.matches(&e) {
				next = step.Else
			}
		case Propose, Refresh, Group, Ignore:
			if step.Operation == Propose && strings.TrimSpace(e.Title) == "" {
				return Preview{}, errors.New("a capture proposal needs a title")
			}
			out.Effect = r.effect(&step, &e)
			return out, nil
		default:
			return Preview{}, errors.New("the flow step is invalid")
		}
	}
	return Preview{}, errors.New("the flow exceeded its step limit")
}

func (e *Event) valid() bool {
	for _, f := range []struct {
		value    string
		limit    int
		required bool
	}{
		{e.ID, 256, true},
		{e.Evidence, 128, true},
		{e.Connection, 128, true},
		{e.Resource, 500, true},
		{e.Title, 800, false},
		{e.Excerpt, 4096, false},
		{e.Provider, 100, false},
		{e.Kind, 100, false},
		{e.Status, 64, false},
	} {
		if len(f.value) > f.limit || f.required && (f.value == "" || strings.ContainsRune(f.value, 0)) {
			return false
		}
	}
	return true
}

func (s *Step) matches(e *Event) bool {
	value := e.field(s.Field)
	if s.Operation == Equals {
		return value == s.Value
	}
	return strings.Contains(value, s.Value)
}

func (r *Rule) effect(s *Step, e *Event) Effect {
	out := Effect{Kind: s.Operation}
	if s.Operation == Ignore {
		return out
	}
	// A stable event and action keep their key when a new flow version
	// produces the same kind of effect for the same source scope.
	data := strings.Join([]string{r.id, string(s.Operation), e.ID, e.Evidence, e.Connection, e.Resource}, "\x00")
	sum := sha256.Sum256([]byte(data))
	out.Key = hex.EncodeToString(sum[:])
	switch s.Operation {
	case Propose:
		out.Title, out.Excerpt = e.Title, e.Excerpt
	case Refresh:
		out.Scope, out.Connection = e.Resource, e.Connection
	case Group:
		out.Group = s.Value
	case Trim, Equals, Contain, Ignore:
		// These operations carry no action payload.
	}
	return out
}
