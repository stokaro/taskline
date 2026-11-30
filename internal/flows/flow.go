// Package flows validates and previews bounded declarative source rules.
package flows

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
)

const (
	// Schema is the supported rule definition format.
	Schema = 1
	// MaxSteps bounds the graph and the evaluation path.
	MaxSteps = 32
	// MaxFileBytes bounds each definition or replay document.
	MaxFileBytes = 1 << 20
)

// Operation is a closed instruction. A terminal operation returns one
// proposed effect for the existing scheduler or command layer to consider.
type Operation string

// The operations available in schema 1.
const (
	Trim    Operation = "trim"
	Equals  Operation = "equals"
	Contain Operation = "contains"
	Propose Operation = "propose"
	Refresh Operation = "refresh"
	Group   Operation = "group"
	Ignore  Operation = "ignore"
)

// Definition is one immutable version of a draft rule.
type Definition struct {
	Schema      int         `json:"schema"`
	ID          string      `json:"id"`
	Version     int64       `json:"version"`
	Start       string      `json:"start"`
	Permissions []Operation `json:"permissions"`
	Steps       []Step      `json:"steps"`
}

// Step declares an operation, its operands and its outgoing edges.
type Step struct {
	ID        string    `json:"id"`
	Operation Operation `json:"op"`
	Field     Field     `json:"field,omitzero"`
	Value     string    `json:"value,omitzero"`
	Next      string    `json:"next,omitzero"`
	Else      string    `json:"else,omitzero"`
}

// Field is one input member that a rule can read.
type Field string

// The fields available to comparisons.
const (
	Title    Field = "title"
	Excerpt  Field = "excerpt"
	Status   Field = "status"
	Provider Field = "provider"
	Kind     Field = "kind"
)

// Event is a snapshot of an already authorized source object.
type Event struct {
	ID         string `json:"id"`
	Evidence   string `json:"evidence_id"`
	Connection string `json:"connection_id"`
	Resource   string `json:"resource"`
	Title      string `json:"title"`
	Excerpt    string `json:"excerpt"`
	Status     string `json:"status"`
	Provider   string `json:"provider"`
	Kind       string `json:"kind"`
}

func (e *Event) field(f Field) string {
	switch f {
	case Title:
		return e.Title
	case Excerpt:
		return e.Excerpt
	case Status:
		return e.Status
	case Provider:
		return e.Provider
	case Kind:
		return e.Kind
	default:
		return ""
	}
}

// Rule is a validated immutable program. Evaluation uses a fresh event
// value and produces an inspection result without running any effect.
type Rule struct {
	definition string
	id         string
	version    int64
	hash       string
	start      string
	steps      map[string]Step
}

// Decode reads one strict definition and validates the full graph.
func Decode(raw []byte) (*Rule, error) {
	if len(raw) > MaxFileBytes {
		return nil, errors.New("the flow definition is too large")
	}
	var d Definition
	if err := json.Unmarshal(raw, &d, json.RejectUnknownMembers(true)); err != nil {
		return nil, errors.New("the flow definition is not valid JSON for this schema")
	}
	return compile(d)
}

func compile(d Definition) (*Rule, error) {
	if d.Schema != Schema || !name(d.ID) || d.Version < 1 ||
		len(d.Steps) < 1 || len(d.Steps) > MaxSteps {
		return nil, errors.New("invalid flow schema, identity, version or step count")
	}
	permissions, err := checkPermissions(d.Permissions)
	if err != nil {
		return nil, err
	}
	steps := make(map[string]Step, len(d.Steps))
	for i := range d.Steps {
		s := &d.Steps[i]
		if _, exists := steps[s.ID]; exists || !name(s.ID) {
			return nil, errors.New("invalid or duplicate flow step ID")
		}
		if stepErr := s.check(permissions); stepErr != nil {
			return nil, fmt.Errorf("step %s: %w", s.ID, stepErr)
		}
		steps[s.ID] = *s
	}
	if graphErr := graph(d.Start, steps); graphErr != nil {
		return nil, graphErr
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	return &Rule{
		definition: string(raw), id: d.ID, version: d.Version, hash: hex.EncodeToString(sum[:]), start: d.Start, steps: steps,
	}, nil
}

// DefinitionJSON returns the canonical encoding of the checked definition.
func (r *Rule) DefinitionJSON() string { return r.definition }

func name(s string) bool {
	return s != "" && len(s) <= 64 && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_'
	})
}

func checkPermissions(list []Operation) (map[Operation]bool, error) {
	permissions := make(map[Operation]bool, len(list))
	for _, op := range list {
		if op != Propose && op != Refresh && op != Group || permissions[op] {
			return nil, errors.New("the flow names an invalid or duplicate permission")
		}
		permissions[op] = true
	}
	return permissions, nil
}

func (s *Step) check(permissions map[Operation]bool) error {
	var valid bool
	switch s.Operation {
	case Equals, Contain:
		valid = readable(s.Field) && s.Value != "" && len(s.Value) <= 512 && s.Next != "" && s.Else != ""
	case Trim:
		valid = (s.Field == Title || s.Field == Excerpt) && s.Value == "" && s.Next != "" && s.Else == ""
	case Propose, Refresh, Group, Ignore:
		return s.checkTerminal(permissions)
	default:
		return errors.New("the operation is not supported")
	}
	if !valid {
		return errors.New("the operation has invalid operands or edges")
	}
	return nil
}

func (s *Step) checkTerminal(permissions map[Operation]bool) error {
	if s.Operation != Ignore && !permissions[s.Operation] {
		return errors.New("the flow lacks the permission for this effect")
	}
	if s.Field != "" || s.Next != "" || s.Else != "" || s.Operation != Group && s.Value != "" ||
		s.Operation == Group && !name(s.Value) {
		return errors.New("the operation has invalid operands or edges")
	}
	return nil
}

func readable(f Field) bool {
	switch f {
	case Title, Excerpt, Status, Provider, Kind:
		return true
	default:
		return false
	}
}

func graph(start string, steps map[string]Step) error {
	// Reachability is bounded by MaxSteps, checked before this traversal.
	const active, complete = 1, 2
	state := make(map[string]int, len(steps))
	var visit func(string) error
	visit = func(id string) error {
		switch state[id] {
		case active:
			return errors.New("the flow graph contains a cycle")
		case complete:
			return nil
		}
		step, ok := steps[id]
		if !ok {
			return errors.New("the flow graph references an unknown step")
		}
		state[id] = active
		for _, edge := range []string{step.Next, step.Else} {
			if edge != "" {
				if err := visit(edge); err != nil {
					return err
				}
			}
		}
		state[id] = complete
		return nil
	}
	if err := visit(start); err != nil {
		return err
	}
	if len(state) != len(steps) {
		return errors.New("the flow graph has an unreachable step")
	}
	return nil
}
