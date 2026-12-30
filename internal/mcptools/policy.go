package mcptools

import (
	"errors"
	"maps"
	"slices"
)

const (
	// Read allows automatic use after checking the current context.
	Read = "read"
	// Write requires approval of this exact call.
	Write = "write"
	// Off hides the tool and refuses all invocations.
	Off = "off"

	catalog    = "catalog"
	annotation = "annotation"
	user       = "user"
)

// Definition is session-local. Do not copy schemas, descriptions or
// arguments to the status UI, diagnostic logs or notification records.
type Definition struct {
	Name        string
	Digest      string
	Schema      string
	Description string
	Hints
}

// Hints distinguishes a new explicit false from an omitted readOnlyHint.
type Hints struct {
	ReadOnly      bool `json:"read_only,omitzero"`
	ExplicitWrite bool `json:"explicit_write,omitzero"`
	Destructive   bool `json:"destructive,omitzero"`
}

func (h Hints) narrowed(old Hints) bool {
	return old.ReadOnly && !h.ReadOnly || h.Destructive && !old.Destructive || h.ExplicitWrite && !old.ExplicitWrite
}

// Permission is the effective classification for an exact name.
type Permission struct {
	Name    string `json:"name"`
	Digest  string `json:"definition_sha256"`
	Class   string `json:"classification"`
	Source  string `json:"source"`
	Reason  string `json:"reason,omitzero"`
	Missing bool   `json:"missing,omitzero"`
	Hints   Hints  `json:"hints"`
}

// Event explains a change without including server text or arguments.
type Event struct {
	Name   string `json:"name"`
	Change string `json:"change"`
	Class  string `json:"classification"`
	Reason string `json:"reason,omitzero"`
}

// Policy belongs to one configuration of one local connection. An empty
// first inventory still counts as registration.
type Policy struct {
	Version int          `json:"version"`
	Tools   []Permission `json:"tools"`
}

// Inspect narrows permissions for new metadata and keeps tombstones
// across disappearance. A new name never inherits a permission.
func (p Policy) Inspect(e Endpoint, tools []Definition) (Policy, []Event) {
	return p.refresh(e.catalog(), tools, catalogVersion)
}

func (p Policy) refresh(entry Entry, tools []Definition, version int) (Policy, []Event) {
	next := Policy{Version: version}
	var events []Event
	seen := map[string]bool{}
	for _, d := range tools {
		old, _ := p.Lookup(d.Name)
		v := p.decide(entry, d, old, version)
		next.Tools = append(next.Tools, v)
		seen[d.Name] = true
		if change := difference(old, v); change != "" && p.Version != 0 {
			events = append(events, Event{v.Name, change, v.Class, v.Reason})
		}
	}
	for _, v := range p.Tools {
		if seen[v.Name] {
			continue
		}
		if !v.Missing {
			events = append(events, Event{v.Name, "removed", v.Class, v.Reason})
		}
		v.Missing = true
		next.Tools = append(next.Tools, v)
	}
	return next, events
}

func difference(old, v Permission) string {
	if old.Name == "" {
		return "added"
	}
	if old.Missing {
		return "returned"
	}
	if v.Digest != old.Digest {
		return "changed"
	}
	if v.Class != old.Class || v.Source != old.Source {
		return "reclassified"
	}
	return ""
}

func (p Policy) decide(entry Entry, d Definition, old Permission, version int) Permission {
	v := old
	v.Name, v.Digest, v.Hints, v.Missing = d.Name, d.Digest, d.Hints, false
	if old.Name == "" {
		v.Class, v.Source = Write, annotation
		if p.Version == 0 && d.ReadOnly && !d.Destructive {
			v.Class = Read
		}
	}
	if v.Source != user {
		v = applyCatalog(entry, d, v, old.Name == "" || p.Version != version)
	}
	if old.Name != "" && v.Class == Read && d.narrowed(old.Hints) {
		v.Class, v.Reason = Write, "annotations_narrowed"
	}
	return v
}

func applyCatalog(entry Entry, d Definition, v Permission, mayGrant bool) Permission {
	if d.Name != entry.Name {
		if v.Source == catalog {
			v.Class, v.Reason = Write, "catalog_removed"
		}
		return v
	}
	v.Source = catalog
	switch {
	case !Compatible(entry.Schema, d.Schema):
		v.Class, v.Reason = Write, "incompatible_schema"
	case d.Destructive || d.ExplicitWrite:
		v.Class, v.Reason = Write, "annotations_narrowed"
	case mayGrant:
		v.Class, v.Reason = Read, ""
	}
	return v
}

// Lookup returns a snapshot, including missing tools for change reporting.
func (p Policy) Lookup(name string) (Permission, bool) {
	for _, v := range p.Tools {
		if v.Name == name {
			return v, true
		}
	}
	return Permission{}, false
}

// Set can also mark all currently present tools read in one explicit
// action with name "*". No wildcard is stored. The owner can revise any later decision.
func (p Policy) Set(name, class string) (Policy, error) {
	all := name == "*"
	if !slices.Contains([]string{Read, Write, Off}, class) || all && class != Read {
		return p, errors.New("invalid MCP tool setting")
	}
	next := Policy{Version: p.Version, Tools: slices.Clone(p.Tools)}
	found := false
	for i, v := range next.Tools {
		if v.Missing || !all && v.Name != name {
			continue
		}
		v.Class, v.Source, v.Reason = class, user, ""
		next.Tools[i] = v
		found = true
	}
	if !found {
		return p, errors.New("no matching MCP tool")
	}
	return next, nil
}

func (v Permission) schema(e Endpoint, d Definition) (schema, fixed object) {
	if v.Missing || v.Digest != d.Digest || v.Name != d.Name || v.Class != Read && v.Class != Write {
		return nil, nil
	}
	if v.Source == catalog && v.Class == Read {
		entry := e.catalog()
		if v.Name != entry.Name || !Compatible(entry.Schema, d.Schema) {
			return nil, nil
		}
		return entry.offered(), entry.Fixed
	}
	return decode(d.Schema), nil
}

// Offered returns a fresh schema suitable for a model request.
func (v Permission) Offered(e Endpoint, d Definition) map[string]any {
	schema, _ := v.schema(e, d)
	return schema
}

// Prepare checks inputs before either proposing or dispatching a call.
// The caller must enforce v.Class in the same session.
func (v Permission) Prepare(e Endpoint, d Definition, args map[string]any) (map[string]any, error) {
	schema, fixed := v.schema(e, d)
	if err := validate(schema, args); err != nil {
		return nil, err
	}
	out := maps.Clone(args)
	maps.Copy(out, fixed)
	return out, nil
}
